import assert from 'node:assert/strict'
import { once } from 'node:events'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { createServer } from 'node:net'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { exec, host, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'

async function buildPlugin(dir) {
  await exec('go', ['build', '-o', join(dir, 'link-websocket'), './cmd/link-websocket'], {
    cwd: fileURLToPath(new URL('../', import.meta.url)),
  })
}

test('rutis-host check validates WSS credentials before apply', async (t) => {
  const dir = await mkdtemp(join(tmpdir(), 'wss-check-'))
  t.after(() => rm(dir, { recursive: true, force: true }))
  await buildPlugin(dir)
  const path = join(dir, 'rutis.json')
  async function check(role, options, valid) {
    const name = 'go:link-websocket-' + role
    const address = options.anonymous ? 'ws://localhost/rutis' : 'wss://localhost/rutis'
    const rows = [row('link', name, { address, ...options })]
    await writeFile(path, JSON.stringify({ id: 'preflight', runtimes: { go: { dir } }, rows }))
    const result = exec(process.execPath, [host, 'check', path], { timeout: 10000 })
    if (valid) {
      await result.catch((error) => {
        // The offline checker can report the runtime-provided sessions service after validating config.
        const missingSessions = `link (${name}): cannot run: nothing provides rutis/sessions`
        if (error.code !== 1 || !error.stdout?.split('\n').includes(missingSessions)) throw error
      })
    } else {
      await assert.rejects(
        result,
        (error) => error.code === 1 && error.stdout.includes(`link (${name}): cannot run: config`),
        `expected a config error for ${name} with ${Object.keys(options).join(', ')}`,
      )
    }
  }

  const tokenFile = 'peer.token'
  const tlsService = 'identity'
  const ca = 'roots.pem'
  const cert = 'server.pem'
  const key = 'server.key'
  await t.test('dial accepts system, file or host roots and rejects mixed sources', async () => {
    await check('dial', { tokenFile }, true)
    await check('dial', { tokenFile, ca }, true)
    await check('dial', { tokenFile, tlsService }, true)
    await check('dial', { tokenFile, ca, tlsService }, false)
    await check('dial', { anonymous: true }, true)
    await check('dial', { anonymous: true, tlsService }, false)
    await check('dial', { tokenFile, credentialService: 'tokens' }, false)
  })
  await t.test('listen accepts a file pair or host identity and rejects mixed sources', async () => {
    await check('listen', { tokenFile, cert, key }, true)
    await check('listen', { credentialService: 'tokens', tlsService }, true)
    await check('listen', { tokenFile, tlsService, cert, key }, false)
    await check('listen', { tokenFile, tlsService, cert }, false)
    await check('listen', { tokenFile, tlsService, key }, false)
    await check('listen', { tokenFile }, false)
    await check('listen', { tokenFile, cert }, false)
    await check('listen', { tokenFile, key }, false)
  })
})

test(
  'two independent WSS plugin rows carry RPCs in both directions and reconnect',
  { timeout: 90000 },
  async (t) => {
    const pluginDir = await mkdtemp(join(tmpdir(), 'wss-plugin-'))
    t.after(() => rm(pluginDir, { recursive: true, force: true }))
    const env = await setup(t, { pluginDir })
    await buildPlugin(env.goDir)
    const cert = join(env.dir, 'server.pem')
    const key = join(env.dir, 'server.key')
    const csr = join(env.dir, 'server.csr')
    const ext = join(env.dir, 'server.ext')
    await writeFile(
      ext,
      'basicConstraints=critical,CA:FALSE\nsubjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n',
    )
    await exec('openssl', [
      'req',
      '-new',
      '-newkey',
      'rsa:2048',
      '-nodes',
      '-subj',
      '/CN=wss-test',
      '-keyout',
      key,
      '-out',
      csr,
    ])
    await exec('openssl', [
      'x509',
      '-req',
      '-in',
      csr,
      '-CA',
      env.identity.ca,
      '-CAkey',
      env.identity.key,
      '-set_serial',
      '2',
      '-days',
      '1',
      '-extfile',
      ext,
      '-out',
      cert,
    ])
    const tokenFile = join(env.dir, 'peer.token')
    await writeFile(tokenFile, 'wss-test-pair-secret\n', { mode: 0o600 })
    const reservation = createServer()
    reservation.listen(0, '127.0.0.1')
    await once(reservation, 'listening')
    const address = 'wss://127.0.0.1:' + reservation.address().port + '/rutis'
    await new Promise((resolve) => reservation.close(resolve))
    const listener = {
      id: 'from-a',
      name: 'go:link-websocket-listen',
      config: { address, tokenFile, cert, key },
    }
    const dialer = {
      id: 'to-b',
      name: 'go:link-websocket-dial',
      config: { address, tokenFile, ca: env.identity.ca },
    }
    const witness = (host) => row('witness', 'test/fixtures/witness.mjs', { proof: host })
    const b = await startHost(env, 'b', [listener, witness('b')])
    const a = await startHost(env, 'a', [dialer])
    t.after(() => {
      if (!t.passed) t.diagnostic(a.output() + '\n' + b.output())
    })
    await a.call('b')
    await b.rootCall('rutis/loader.remove', ['witness'])
    await a.rootCall('rutis/loader.create', [witness('a')])
    await b.call('a')
    await b.rootCall('rutis/loader.remove', ['from-a'])
    await assert.rejects(b.rootCall('witness.echo', ['offline']))
    await writeFile(tokenFile, 'second-test-token\n', { mode: 0o600 })
    await b.rootCall('rutis/loader.create', [listener])
    await b.call('a')
    // The reference Rust dialer uses the same wire protocol as the Go listener.
    await a.rootCall('rutis/loader.remove', ['to-b'])
    await writeFile(tokenFile, 'reference-test-token\n', { mode: 0o600 })
    const reference = await startHost(
      env,
      'reference',
      [{ id: 'peer', name: 'rutis-host/dial', config: { address } }, witness('reference')],
      { env: { ...process.env, RUTIS_TOKEN_PEER: 'reference-test-token', RUTIS_CA: env.identity.ca } },
    )
    t.after(() => {
      if (!t.passed) t.diagnostic(reference.output())
    })
    await b.call('reference')
    await reference.rootCall('rutis/loader.remove', ['peer'])
    await exec('go', ['build', '-o', join(env.goDir, 'test-wss-credentials'), './testdata/bearer'], {
      cwd: fileURLToPath(new URL('../', import.meta.url)),
    })
    const isolate = { tokens: 'local-provider' }
    function provided(transport) {
      const { tokenFile, ca, cert, key, ...config } = transport.config
      return {
        ...transport,
        config: { ...config, credentialService: 'tokens', tlsService: 'tokens' },
        isolate,
        inject: ['tokens'],
      }
    }
    const provider = (role, pem) => ({ ...row('tokens', 'go:test-wss-' + role, { address, pem }), isolate })
    const pem = async (path) => (await readFile(path)).toString('base64')
    await b.reload([provided(listener), provider('issuer', { cert: await pem(cert), key: await pem(key) })])
    await a.reload([provided(dialer), provider('client', { ca: await pem(env.identity.ca) }), witness('a')])
    await b.call('a')
  },
)
