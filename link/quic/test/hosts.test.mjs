import assert from 'node:assert/strict'
import { copyFile, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { exec, processFor, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'
import { checkRevocation } from './revoke.mjs'

const installed = process.env.RUTIS_QUIC_PLUGIN_DIR

async function quicHosts(t) {
  if (installed) return setup(t, { pluginDir: resolve(installed) })
  const pluginDir = await mkdtemp(join(tmpdir(), 'quic-plugin-'))
  t.after(() => rm(pluginDir, { recursive: true, force: true }))
  await exec('go', ['build', '-o', join(pluginDir, 'link-quic'), './cmd/link-quic'], {
    cwd: fileURLToPath(new URL('../', import.meta.url)),
  })
  return setup(t, { pluginDir })
}

async function waitForService(host, name, present) {
  const deadline = Date.now() + 10000
  while (Date.now() < deadline) {
    const { services } = JSON.parse((await host.rootCall('rutis/loader.status')).stdout)
    if (services.some((s) => s.name === name) === present) return
    await delay(50)
  }
  assert.fail(`expected ${name} present=${present}\n${host.output()}`)
}

test(
  'two rutis hosts exchange QUIC RPCs after late credentials and listener restart',
  { timeout: 90000 },
  async (t) => {
    const env = await quicHosts(t)

    const isolate = { 'listener-identity': 'local' }
    const b = await startHost(env, 'b', [
      { ...row('identity', 'test/fixtures/tls-credentials.mjs', env.identity), isolate },
      {
        ...row('in', 'go:link-quic-listen', {
          address: '127.0.0.1:0',
          credentialService: 'listener-identity',
        }),
        inject: ['listener-identity'],
        isolate,
      },
      row('proof', 'test/fixtures/witness.mjs', { proof: 'b' }),
    ])
    const [, address] = await b.waitFor(/link-quic-listen listening (127\.0\.0\.1:\d+)/)
    const key = join(env.dir, 'late.key')
    const a = await startHost(env, 'a', [
      row('bad', 'go:link-quic-dial', { address, serverName: 'wrong.example', ...env.identity }),
      row('marker', 'test/fixtures/remote-marker.mjs'),
    ])
    t.after(() => {
      if (!t.passed) t.diagnostic(a.output() + '\n' + b.output())
    })

    // A wrong server name must never let either side see a remote service.
    await Promise.all([
      a.waitFor(/bad: running/),
      a.waitFor(/marker: running/),
      a.waitFor(/link-quic-dial .* certificate-rejected/),
    ])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
    await a.rootCall('rutis/loader.remove', ['bad'])
    await a.rootCall('rutis/loader.create', [
      row('out', 'go:link-quic-dial', { address, serverName: 'localhost', ...env.identity, key }),
    ])
    await a.waitFor(/link-quic-dial .* invalid-credentials/)
    await waitForService(b, 'routed-marker', false)
    await copyFile(env.identity.key, key)
    const marker = async (host) => JSON.parse((await host.rootCall('routed-marker.pid')).stdout)
    async function bothWays(value) {
      await a.call('b', value)
      await waitForService(b, 'routed-marker', true)
      assert.equal(await marker(b), await marker(a))
    }
    await bothWays(37)
    await b.rootCall('rutis/loader.remove', ['in'])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
    await b.rootCall('rutis/loader.create', [row('in', 'go:link-quic-listen', { address, ...env.identity })])
    await bothWays(38)
    await a.rootCall('rutis/loader.remove', ['out'])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
  },
)

// A packaged smoke test needs only the installed plugin and the stock hosts.
if (!installed) {
  test(
    'one revoked QUIC key stays denied while the other session survives rotation',
    { timeout: 60000 },
    async (t) => {
      await checkRevocation(t, await quicHosts(t), waitForService)
    },
  )
  for (const role of ['listen', 'dial']) {
    test(`native plugin can ${role} and mount a separate quic-go runtime`, { timeout: 60000 }, async (t) => {
      const env = await quicHosts(t)
      const binary = join(env.dir, 'peer')
      const cwd = fileURLToPath(new URL('../', import.meta.url))
      const deps = await exec('go', ['list', '-deps', './example/peer'], { cwd })
      assert.doesNotMatch(
        deps.stdout,
        /^github\.com\/(?:arcships\/rutis-network\/(?!link\/quic\/example\/peer$)|libp2p\/)/m,
      )
      await exec('go', ['build', '-o', binary, './example/peer'], { cwd })
      const startPeer = (address, ...options) =>
        processFor(env, binary, [
          '-address',
          address,
          '-ca',
          env.identity.ca,
          '-cert',
          env.identity.cert,
          '-key',
          env.identity.key,
          ...options,
        ])
      let peer,
        address = '127.0.0.1:0'
      if (role === 'dial') {
        peer = startPeer(address, '-listen')
        address = (await peer.waitFor(/peer listening (127\.0\.0\.1:\d+)/))[1]
      }
      const host = await startHost(env, 'host', [
        row('wire', 'go:link-quic-' + role, { address, ...env.identity }),
        { id: 'remote', name: 'wire:quic-echo' },
      ])
      if (role === 'listen') {
        address = (await host.waitFor(/link-quic-listen listening (127\.0\.0\.1:\d+)/))[1]
        peer = startPeer(address)
      }
      t.after(() => {
        if (!t.passed) t.diagnostic(host.output() + '\n' + peer.output())
      })
      await host.waitFor(/remote: running/)
      await waitForService(host, 'echo', true)
      for (const message of ['first\n消息', 'x'.repeat(32768)]) {
        const result = await host.rootCall('echo.reply', [message])
        assert.deepEqual(JSON.parse(result.stdout), { pid: peer.child.pid, message })
      }
      await host.rootCall('rutis/loader.remove', ['remote'])
      await host.rootCall('rutis/loader.remove', ['wire'])
    })
  }
}
