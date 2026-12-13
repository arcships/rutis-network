import assert from 'node:assert/strict'
import { randomUUID, X509Certificate } from 'node:crypto'
import { once } from 'node:events'
import { readFile, rename, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import test from 'node:test'
import { connect, createServer } from 'node:tls'
import { alpn } from '../src/admission.ts'
import { grantFiles, issuer } from './fixtures/admission.mjs'
import { exec, row, setup, startHost } from './fixtures/hosts.mjs'
import { manager } from './fixtures/manager.mjs'

async function observed(env, id, plugin, config, extra = []) {
  const service = 'private-life'
  const isolate = { [service]: 'local', 'rutis/sessions': 'counted' }
  const ui = manager(env, id, service, { [service]: 'local' })
  const node = plugin === '../dial.ts'
  const dial = plugin === 'go:link-tcp-dial'
  const file = join(env.dir, id + '.opens')
  await writeFile(file, '')
  const counter = 'test/fixtures/session-counter.mjs'
  const host = await startHost(env, id, [
    { ...row('base', counter, {}), inject: ['rutis/sessions'], isolate: { 'real-sessions': 'local' } },
    {
      ...row('counter', counter, { file, receiver: node ? service : undefined }),
      inject: ['real-sessions'],
      isolate: { ...isolate, 'real-sessions': 'local' },
    },
    {
      ...row('wire', plugin, {
        ...config,
        ...(node ? { lifecycleReceiver: service } : { lifecycleService: service }),
        // A managed Go row retains its lifecycle after a failed dial.
        ...(dial ? { controlService: 'private-dial', reconnect: false } : {}),
      }),
      ...(node ? { inject: [service] } : {}),
      isolate: { ...isolate, 'private-dial': 'local' },
    },
    ui.ui,
    ...extra,
  ])
  await host.waitFor(/management socket ready/)
  const {
    cursor: { instance },
  } = await ui.invoke('waitEvents', {})
  let cursor = { instance, sequence: 0 }
  let opens = 0
  async function check(stage, count, reason) {
    const events = []
    let batch
    do {
      batch = await ui.invoke('waitEvents', cursor)
      assert.equal(batch.gap, false)
      assert.equal(batch.cursor.instance, instance)
      cursor = batch.cursor
      events.push(...batch.events.filter((e) => e.stage !== 'unload'))
    } while (!batch.ended && !events.some((e) => e.stage === stage || e.stage === 'ended'))
    assert.equal(new Set(events.map((e) => e.connection)).size, 1)
    const stages = events.map((e) => e.stage)
    assert.equal(stages.filter((s) => s === 'attempt').length, 1)
    assert.equal(stages.filter((s) => s === 'attached').length, count)
    assert.equal(stages.filter((s) => s === 'ended').length, Number(stage === 'ended'))
    assert.equal(stages.at(-1), stage)
    if (reason) assert.equal(events.at(-1).reason, reason)
    assert.equal(batch.active?.length ?? 0, Number(stage === 'attached'))
    opens += count
    assert.equal((await readFile(file)).length, opens)
    return events.at(-1)
  }
  return { ...host, check, instance }
}

// Both TLS legs use the temporary fixture identity. Forward only the request,
// then read a whole response record, withholding every byte from the dialer.
async function loseReply(env, port, spent) {
  const cert = await readFile(env.identity.cert)
  const tls = { ALPNProtocols: [alpn], minVersion: 'TLSv1.3' }
  const relay = createServer({ ...tls, cert, key: await readFile(env.identity.key) })
  relay.listen(0, '127.0.0.1')
  await once(relay, 'listening')
  env.stops.push(() => relay.close())
  const accepted = once(relay, 'secureConnection', { signal: AbortSignal.timeout(10000) })
  async function drop() {
    const [dialer] = await accepted
    const server = connect({ ...tls, host: '127.0.0.1', port, ca: cert })
    try {
      dialer.pipe(server)
      let data = Buffer.alloc(0)
      for await (const chunk of server) {
        data = Buffer.concat([data, chunk])
        if (data.length < 4) continue
        const n = data.readUInt32BE()
        assert.ok(n >= 1 && n <= 65536)
        if (data.length >= 4 + n) {
          // The receipt must already be durable when the response arrives.
          const receipt = JSON.parse(await readFile(spent))
          return { reply: data.subarray(4, 4 + n), receipt }
        }
      }
      assert.fail('listener closed before sending a full reply')
    } finally {
      dialer.end()
      server.destroy()
    }
  }
  return { port: relay.address().port, drop }
}

for (const [runtime, plugin] of [
  ['go', 'go:link-tcp-dial'],
  ['node', '../dial.ts'],
]) {
  for (const mode of ['invite', 'enroll']) {
    const enroll = mode === 'enroll'
    test(
      runtime + ' loses ' + (enroll ? 'ISSUED' : 'READY') + ', retries after restart and recovers',
      { timeout: 60000 },
      async (t) => {
        const env = await setup(t)
        const { cert, key } = env.identity
        const { pin, ca, caKey } = await issuer(env)
        const marker = randomUUID()
        const enrollmentKey = join(env.dir, 'new.key')
        const certificateOut = join(env.dir, 'new.pem')
        if (enroll) await exec('openssl', ['genpkey', '-algorithm', 'ED25519', '-out', enrollmentKey])
        async function listen(id, open = false) {
          const server = await observed(
            env,
            id,
            'go:link-tcp-listen',
            {
              port: 0,
              security: {
                mode: 'tls',
                cert,
                key,
                ...(open ? { clientAuth: 'require', ca } : { clientAuth: 'none' }),
              },
              admission: {
                audience: 'office',
                grantDir: env.dir,
                mode: open ? 'open' : mode,
                ...(enroll && !open ? { issuerCert: ca, issuerKey: caKey } : {}),
              },
            },
            [row('beacon', 'test/fixtures/witness.mjs', { proof: marker })],
          )
          const port = Number((await server.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
          return { ...server, port }
        }
        const dial = (id, port, files) =>
          observed(env, id, plugin, {
            port,
            security: { mode: 'tls', pin },
            admission: {
              mode,
              proofFile: files.proofFile,
              ...(enroll ? { issuerCert: ca, enrollmentKey, certificateOut } : {}),
            },
          })
        const first = await listen('first')
        const old = await grantFiles(env, 'old', mode)
        const relay = await loseReply(env, first.port, old.spent)
        const [lost, { reply, receipt }] = await Promise.all([dial('lost', relay.port, old), relay.drop()])
        assert.equal(receipt.ID, 'old')
        assert.equal(reply[0], enroll ? 0x82 : 0x81)
        if (enroll) {
          assert.match(receipt.Request, /^[0-9a-f]{32}$/)
          assert.ok(reply.length > 1)
          assert.equal(reply.subarray(1).toString('base64'), receipt.Chain)
        } else {
          assert.equal(reply.length, 1)
          assert.equal(receipt.Chain, null)
        }
        assert.equal(
          (await first.check('ended', enroll ? 0 : 1, enroll ? 'enrolled' : undefined)).grant,
          'old',
        )
        await lost.check('ended', 0, runtime === 'go' ? 'connection-failed' : 'truncated-admission')
        if (enroll) await assert.rejects(readFile(certificateOut), { code: 'ENOENT' })

        const exit = once(first.child, 'close')
        first.child.kill('SIGTERM')
        await exit
        const restarted = await listen('restart')
        assert.notEqual(restarted.instance, first.instance)
        // No key is needed to reject a previously consumed registration.
        if (enroll) await rename(caKey, caKey + '.offline')
        const retry = await dial('retry', restarted.port, old)
        await retry.check('ended', 0, 'admission-denied')
        await restarted.check('ended', 0, 'admission-denied')
        assert.deepEqual(JSON.parse(await readFile(old.spent)), receipt)
        if (enroll) {
          await assert.rejects(readFile(certificateOut), { code: 'ENOENT' })
          await rename(caKey + '.offline', caKey)
        }

        const fresh = await grantFiles(env, 'fresh', mode)
        let client = await dial('fresh', restarted.port, fresh)
        let server = restarted
        if (enroll) {
          await client.check('ended', 0, 'enrolled')
          assert.equal((await restarted.check('ended', 0, 'enrolled')).grant, 'fresh')
          const leaf = new X509Certificate(await readFile(certificateOut))
          assert.ok(leaf.subject.split('\n').includes('CN=fresh'))
          server = await listen('mtls', true)
          client = await observed(env, 'open', plugin, {
            port: server.port,
            ca: cert,
            cert: certificateOut,
            key: enrollmentKey,
            admission: { mode: 'open' },
          })
        }
        await client.call(marker)
        assert.equal(JSON.parse(await readFile(fresh.spent)).ID, 'fresh')
        const attached = await server.check('attached', 1)
        if (!enroll) assert.equal(attached.grant, 'fresh')
        await client.check('attached', 1)
      },
    )
  }
}
