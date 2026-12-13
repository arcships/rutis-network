import assert from 'node:assert/strict'
import { createHash, X509Certificate } from 'node:crypto'
import { copyFile, readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { exec, row, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'
import { manager } from '../../tcp/node/test/fixtures/manager.mjs'

async function issue(env, serial) {
  const { ca, key: issuer } = env.identity
  const cert = join(env.dir, serial + '.pem')
  const key = join(env.dir, serial + '.key')
  const csr = cert + '.csr'
  await writeFile(cert + '.ext', 'extendedKeyUsage=clientAuth\n')
  await exec('openssl', [
    'req',
    '-new',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-subj',
    '/CN=client-' + serial,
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
    ca,
    '-CAkey',
    issuer,
    '-set_serial',
    String(serial),
    '-days',
    '1',
    '-extfile',
    cert + '.ext',
    '-out',
    cert,
  ])
  const pub = new X509Certificate(await readFile(cert)).publicKey
  const grant =
    'spki:' +
    createHash('sha256')
      .update(pub.export({ type: 'spki', format: 'der' }))
      .digest('hex')
  return { files: { ca, cert, key }, grant }
}

export async function checkRevocation(t, env, waitForService) {
  const service = 'quic-life'
  const isolate = { [service]: 'local' }
  const ui = manager(env, 'quic', service, isolate)
  const server = await startHost(env, 'server', [
    {
      ...row('wire', 'go:link-quic-listen', {
        address: '127.0.0.1:0',
        ...env.identity,
        lifecycleService: service,
      }),
      isolate,
    },
    ui.ui,
    row('proof', 'test/fixtures/witness.mjs', { proof: 'server' }),
  ])
  const [, address] = await server.waitFor(/link-quic-listen listening (127\.0\.0\.1:\d+)/)
  await server.waitFor(/management socket ready/)
  const [first, second, replacement] = await Promise.all([2, 3, 4].map((serial) => issue(env, serial)))
  const dial = ({ files }) => row('out', 'go:link-quic-dial', { address, ...files })
  const a = await startHost(env, 'a', [dial(first), row('bulk', 'test/fixtures/large.mjs', {})])
  const b = await startHost(env, 'b', [dial(second), row('marker', 'test/fixtures/remote-marker.mjs')])
  t.after(() => {
    if (!t.passed) t.diagnostic([server.output(), a.output(), b.output()].join('\n'))
  })
  const checkA = async () => {
    await a.call('server')
    await waitForService(server, 'probe', true)
    const result = await server.rootCall('probe.roundTripChunks', [65536])
    assert.deepEqual(JSON.parse(result.stdout), ['server', 65536])
  }
  const checkB = async () => {
    await b.call('server')
    await waitForService(server, 'routed-marker', true)
    const pid = async (host) => JSON.parse((await host.rootCall('routed-marker.pid')).stdout)
    assert.equal(await pid(server), await pid(b))
  }
  await Promise.all([checkA(), checkB()])
  const before = await ui.invoke('waitEvents', {})
  assert.equal(before.active.length, 2)
  const original = (grant) => before.active.find((e) => e.grant === grant && e.stage === 'attached')
  const victim = original(first.grant)
  const survivor = original(second.grant)
  assert.ok(victim && survivor)

  await ui.invoke('revoke', before.cursor.instance, first.grant, before.revision)
  await Promise.all([waitForService(a, 'witness', false), waitForService(server, 'probe', false), checkB()])
  await assert.rejects(a.rootCall('witness.echo', [99]))
  // Wait for the actual denied reconnect, not a sleep long enough for a retry.
  let cursor = before.cursor
  const events = []
  async function until(condition) {
    for (;;) {
      const batch = await ui.invoke('waitEvents', cursor)
      assert.equal(batch.gap, false)
      events.push(...batch.events)
      cursor = batch.cursor
      assert.deepEqual(
        batch.active.find((e) => e.grant === second.grant),
        survivor,
      )
      if (condition(batch)) return batch
    }
  }
  const denied = await until(() =>
    events.some((e) => e.stage === 'ended' && e.reason === 'revoked' && e.connection !== victim.connection),
  )
  assert.deepEqual(
    denied.active.filter((e) => e.stage === 'attached'),
    [survivor],
  )
  assert.deepEqual(
    events.filter((e) => e.connection === victim.connection && e.stage === 'ended').map((e) => e.reason),
    ['revoked'],
  )
  assert.ok(!events.some((e) => e.stage === 'attached'))
  await checkB()

  // Keep A's row running. The next retry reads a replacement key and cert
  // from the original paths. No policy change re-enables the revoked key.
  await Promise.all([
    copyFile(replacement.files.key, first.files.key),
    copyFile(replacement.files.cert, first.files.cert),
  ])
  const after = await until((batch) =>
    batch.active.some((e) => e.stage === 'attached' && e.grant === replacement.grant),
  )
  assert.equal(after.active.length, 2)
  assert.deepEqual(
    events.filter((e) => e.stage === 'attached').map((e) => e.grant),
    [replacement.grant],
  )
  await Promise.all([checkA(), checkB()])
}
