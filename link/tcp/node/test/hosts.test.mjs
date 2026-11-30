import test from 'node:test'
import assert from 'node:assert/strict'
import { createHash, randomBytes, randomUUID, X509Certificate } from 'node:crypto'
import { once } from 'node:events'
import { readFile, writeFile } from 'node:fs/promises'
import { createConnection, createServer } from 'node:net'
import { setTimeout as delay } from 'node:timers/promises'
import { join } from 'node:path'
import { rootCertificates } from 'node:tls'
import dial from '../../dial.ts'
import { manager } from './fixtures/manager.mjs'
import { exec, row, setup, startHost } from './fixtures/hosts.mjs'

test('Go and TypeScript clients, mTLS admission, chunked echo, row unload and reconnection', async (t) => {
  const env = await setup(t)
  const proof = randomUUID()
  const witness = row('beacon', 'test/fixtures/witness.mjs', { proof })
  const listen = (port) => row('accept', 'go:link-tcp-listen', { ...env.identity, port })
  const receiver = await startHost(env, 'harbor', [listen(0), witness])
  const listening = /link\/tcp listening 127\.0\.0\.1:(\d+)/
  const port = Number((await receiver.waitFor(listening))[1])
  const config = { ...env.identity, port }
  const wrongCa = join(env.dir, 'other-ca.pem')
  await writeFile(wrongCa, rootCertificates[0])
  let opened = 0
  const ctx = {
    signal: new AbortController().signal,
    effect() {},
    use() {
      return {
        open() {
          opened++
        },
      }
    },
  }
  await assert.rejects(dial.apply(ctx, { ...config, ca: wrongCa }), (error) =>
    ['DEPTH_ZERO_SELF_SIGNED_CERT', 'SELF_SIGNED_CERT_IN_CHAIN'].includes(error.code),
  )
  assert.equal(opened, 0)
  const denied = await startHost(env, 'denied', [row('dial', 'go:link-tcp-dial', { ...config, ca: wrongCa })])
  await denied.waitFor(/certificate-rejected/)
  const coast = await startHost(env, 'coast', [
    row('dial', 'go:link-tcp-dial', { ...config, reconnect: true }),
  ])
  const island = await startHost(env, 'island', [
    row('dial', 'go:link-tcp-dial', config),
    row('probe', 'test/fixtures/large.mjs', {}),
  ])
  const reference = await startHost(env, 'reference', [row('dial', '../dial.ts', config)])
  await Promise.all([coast.call(proof), island.call(proof), reference.call(proof)])

  // The witness is reachable. Run the large transfer once, including under
  // the Go race detector, which instruments every byte crossing the SDK.
  const bytes = 17 * 1024 * 1024
  const transfer = await island.rootCall('probe.roundTripChunks', [bytes], 180000)
  assert.deepEqual(JSON.parse(transfer.stdout), [proof, bytes])
  // This row dials once. A subsequent call must travel over the same connection.
  await island.call(proof, 73)
  await coast.call(proof)
  await reference.call(proof)

  const stalled = createConnection(port, '127.0.0.1')
  t.after(() => stalled.destroy())
  await once(stalled, 'connect')
  const closed = once(stalled, 'close')
  await receiver.reload([witness])
  await closed
  await coast.waitFor(/retry in 500ms/)
  const offset = receiver.output().length
  const replacement = randomUUID()
  await receiver.reload([listen(port), row('next', 'test/fixtures/witness.mjs', { proof: replacement })])
  await receiver.waitFor(listening, offset)
  await coast.call(replacement, 73)

  // Unload the reconnecting row before another disconnect; no new dial should occur.
  const beforeUnload = coast.output().length
  await coast.reload([])
  await coast.waitFor(/dial: (?:removed|unloaded|stopped)/, beforeUnload)
})

test('explicit plain Go and Node clients call a plain Go listener', async (t) => {
  const env = await setup(t)
  const proof = randomUUID()
  const security = { mode: 'plain' }
  const receiver = await startHost(env, 'plain-listen', [
    row('accept', 'go:link-tcp-listen', { bindHost: '127.0.0.1', port: 0, security }),
    row('beacon', 'test/fixtures/witness.mjs', { proof }),
  ])
  const port = Number((await receiver.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
  for (const [id, plugin] of [
    ['plain-go', 'go:link-tcp-dial'],
    ['plain-node', '../dial.ts'],
  ]) {
    const client = await startHost(env, id, [row('dial', plugin, { port, security })])
    await client.call(proof)
  }
})

test('pinned Go and Node clients on first contact without client credentials', async (t) => {
  const env = await setup(t)
  const proof = randomUUID()
  const cert = join(env.dir, 'pinned.pem'),
    key = join(env.dir, 'pinned.key')
  await exec('openssl', [
    'req',
    '-new',
    '-x509',
    '-newkey',
    'ed25519',
    '-nodes',
    '-days',
    '1',
    '-subj',
    '/CN=pinned',
    '-addext',
    'extendedKeyUsage=serverAuth',
    '-keyout',
    key,
    '-out',
    cert,
  ])
  const server = await startHost(env, 'pin-server', [
    row('accept', 'go:link-tcp-listen', {
      port: 0,
      security: { mode: 'tls', clientAuth: 'none', cert, key },
    }),
    row('beacon', 'test/fixtures/witness.mjs', { proof }),
  ])
  const port = Number((await server.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
  const pub = new X509Certificate(await readFile(cert)).publicKey
  const pins = [
    {
      algorithm: 'sha256-spki',
      hex: createHash('sha256')
        .update(pub.export({ format: 'der', type: 'spki' }))
        .digest('hex'),
    },
    {
      algorithm: 'dim-ed25519-sha256-160',
      hex: createHash('sha256')
        .update(Buffer.from(pub.export({ format: 'jwk' }).x, 'base64url'))
        .digest('hex')
        .slice(0, 40),
    },
  ]
  for (const [id, plugin] of [
    ['go', 'go:link-tcp-dial'],
    ['node', '../dial.ts'],
  ]) {
    const encrypted = await startHost(env, id + '-encryption-only', [
      row('dial', plugin, { port, security: { mode: 'tls', verifyServer: 'none' } }),
    ])
    await encrypted.call(proof)
    for (const pin of pins) {
      const client = await startHost(env, id + '-' + pin.algorithm, [
        row('dial', plugin, { port, security: { mode: 'tls', pin } }),
      ])
      await client.call(proof)
    }
    const wrong = { algorithm: 'sha256-spki', hex: '00'.repeat(32) }
    const rejected = await startHost(env, id + '-reject', [
      row('dial', plugin, { port, security: { mode: 'tls', pin: wrong } }),
    ])
    await rejected.waitFor(/pin-mismatch/)
  }
})

test('unloading during initial backoff cancels the next TCP connection', { timeout: 30000 }, async (t) => {
  const env = await setup(t)
  let attempts = 0
  const server = createServer((socket) => {
    attempts++
    if (attempts > 1) socket.destroy()
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => server.close())
  const first = once(server, 'connection')
  const host = await startHost(env, 'coast', [
    row('dial', 'go:link-tcp-dial', { ...env.identity, port: server.address().port, reconnect: true }),
  ])
  // Hold the first TLS handshake until the host has finished mounting the row.
  const [peer] = await first
  t.after(() => peer.destroy())
  await host.waitFor(/dial: running/)
  peer.destroy()
  await host.waitFor(/retry in 500ms/)
  await host.rootCall('rutis/loader.remove', ['dial'], 10000)
  await delay(1100)
  assert.equal(attempts, 1)
})

test('Go and Node redeem separate invitations and enroll keys before acknowledged mTLS RPC', async (t) => {
  const env = await setup(t),
    marker = randomUUID(),
    { cert, key } = env.identity
  const pin = {
    algorithm: 'sha256-spki',
    hex: createHash('sha256')
      .update(new X509Certificate(await readFile(cert)).publicKey.export({ format: 'der', type: 'spki' }))
      .digest('hex'),
  }
  const ca = join(env.dir, 'issuer.pem'),
    caKey = join(env.dir, 'issuer.key')
  await exec('openssl', [
    'req',
    '-x509',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-days',
    '1',
    '-subj',
    '/CN=issuer',
    '-addext',
    'basicConstraints=critical,CA:TRUE',
    '-addext',
    'keyUsage=critical,keyCertSign',
    '-keyout',
    caKey,
    '-out',
    ca,
  ])
  async function listen(id, config) {
    const host = await startHost(env, id, [
      row('accept', 'go:link-tcp-listen', { port: 0, ...config }),
      row('beacon', 'test/fixtures/witness.mjs', { proof: marker }),
    ])
    return Number((await host.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
  }
  const service = { mode: 'tls', clientAuth: 'none', cert, key }
  const ports = {}
  for (const mode of ['invite', 'enroll']) {
    ports[mode] = await listen('srv-' + mode, {
      security: service,
      admission: {
        mode,
        audience: 'office',
        grantDir: env.dir,
        ...(mode === 'enroll' ? { issuerCert: ca, issuerKey: caKey } : {}),
      },
    })
  }
  const mtls = await listen('srv-mtls', {
    ca,
    cert,
    key,
    admission: { mode: 'open', grantDir: env.dir, audience: 'office' },
  })
  for (const [id, plugin] of [
    ['go', 'go:link-tcp-dial'],
    ['node', '../dial.ts'],
  ]) {
    const enrollmentKey = join(env.dir, id + '-new.key'),
      certificateOut = join(env.dir, id + '-new.pem')
    await exec('openssl', ['genpkey', '-algorithm', 'ED25519', '-out', enrollmentKey])
    for (const mode of ['invite', 'enroll']) {
      const proof = randomBytes(32),
        proofFile = join(env.dir, id + mode + '.proof'),
        stem = createHash('sha256').update(proof).digest('hex')
      await writeFile(proofFile, proof, { mode: 0o600 })
      await writeFile(
        join(env.dir, stem + '.json'),
        JSON.stringify({
          id,
          audience: 'office',
          operation: mode,
          expiresAt: new Date(Date.now() + 3600000),
        }),
      )
      const config = {
        port: ports[mode],
        security: { mode: 'tls', pin },
        admission: {
          mode,
          proofFile,
          ...(mode === 'enroll' ? { issuerCert: ca, enrollmentKey, certificateOut } : {}),
        },
      }
      const client = await startHost(env, id + '-' + mode, [row('dial', plugin, config)])
      if (mode === 'invite') await client.call(marker)
      else {
        await client.waitFor(/dial: running/)
        assert.ok(
          new X509Certificate(await readFile(certificateOut)).subject.split('\n').includes('CN=' + id),
        )
      }
      const replay = await startHost(env, id + '-replay-' + mode, [row('dial', plugin, config)])
      await replay.waitFor(/admission-denied/)
    }
    const admitted = await startHost(env, id + '-mtls', [
      row('dial', plugin, {
        port: mtls,
        ca: cert,
        cert: certificateOut,
        key: enrollmentKey,
        admission: { mode: 'open' },
      }),
    ])
    await admitted.call(marker)
  }
})

test('isolated control closes one anonymous client and preserves the other', async (t) => {
  const env = await setup(t),
    service = 'private-life',
    isolate = { [service]: 'local' },
    marker = randomUUID()
  const ui = manager(env, 'life', service, isolate),
    security = { mode: 'plain' }
  const server = await startHost(env, 'server', [
    { ...row('accept', 'go:link-tcp-listen', { port: 0, security, lifecycleService: service }), isolate },
    ui.ui,
    row('beacon', 'test/fixtures/witness.mjs', { proof: marker }),
  ])
  const port = Number((await server.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
  await server.waitFor(/management socket ready/)
  const first = await startHost(env, 'first', [row('dial', 'go:link-tcp-dial', { port, security })])
  await first.call(marker)
  const before = await ui.invoke('waitEvents', {}),
    id = before.active[0].connection
  const second = await startHost(env, 'second', [row('dial', '../dial.ts', { port, security })])
  await second.call(marker)
  await ui.invoke('close', before.cursor.instance, id)
  const after = await ui.invoke('waitEvents', before.cursor)
  assert.equal(
    after.events.filter((e) => e.stage === 'ended' && e.connection === id && e.reason === 'closed').length,
    1,
  )
  await second.call(marker)
  assert.equal(after.active.length, 1)
  const third = await startHost(env, 'third', [row('dial', 'go:link-tcp-dial', { port, security })])
  await third.call(marker)
  await assert.rejects(second.rootCall(service + '.waitEvents', [{}]), /no row provides/)
})
