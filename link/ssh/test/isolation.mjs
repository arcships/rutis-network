import assert from 'node:assert/strict'
import { createHash, X509Certificate } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import { userInfo } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { exec, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'
import { manager } from '../../tcp/node/test/fixtures/manager.mjs'
import { sshServer } from '../../tcp/node/test/fixtures/sshd.mjs'

async function deviceIdentity(env, name) {
  const cert = join(env.dir, name + '.crt')
  const key = join(env.dir, name + '.key')
  await exec('openssl', [
    'req',
    '-x509',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-days',
    '1',
    '-subj',
    '/CN=' + name,
    '-keyout',
    key,
    '-out',
    cert,
  ])
  const pem = await readFile(cert)
  const spki = new X509Certificate(pem).publicKey.export({ type: 'spki', format: 'der' })
  return {
    pem,
    files: { ca: env.identity.ca, cert, key },
    grant: 'spki:' + createHash('sha256').update(spki).digest('hex'),
  }
}

// Each side waits for explicit admission over mTLS. A revoked retry must
// therefore fail before either side calls sessions.open.
const inner = (files) => ({ ...files, admission: { mode: 'open' } })
const probe = '../../ssh/test/fixtures/handles.mjs'
const holder = (name) => row('holder', probe, { name })
const call = async (host, method, ...args) => JSON.parse((await host.rootCall(method, args)).stdout)

// The test generates fewer than 128 events. Replaying from sequence zero
// catches transient mounts or replacements hidden by a final active snapshot.
async function history(service, instance) {
  const batch = await service.invoke('waitEvents', { instance, sequence: 0 })
  assert.equal(batch.gap, false)
  assert.equal(batch.cursor.instance, instance)
  return batch
}

function outerState({ cursor, phase, boundAddress, localAddress, remoteAddress, retryCount }) {
  return { instance: cursor.split('/')[0], phase, boundAddress, localAddress, remoteAddress, retryCount }
}

test(
  'one reverse SSH tunnel isolates device revocation and keeps the original sibling handles',
  { timeout: 60000 },
  async (t) => {
    const env = await setup(t)
    await exec('go', ['build', '-o', join(env.goDir, 'link-ssh'), './cmd/link-ssh'], {
      cwd: new URL('../', import.meta.url),
    })
    const ssh = await sshServer(env, [
      'AllowTcpForwarding yes',
      'PermitListen 127.0.0.1:*',
      'PermitOpen 127.0.0.1:*',
    ])
    const profile = { user: userInfo().username, knownHosts: ssh.knownHosts, identityFile: ssh.identity }
    const config = { sshAddress: '127.0.0.1:' + ssh.port, profile: 'relay', reconnect: false }
    const [alice, bob] = await Promise.all(['a', 'b'].map((name) => deviceIdentity(env, name)))
    const ca = join(env.dir, 'devices.pem')
    await writeFile(ca, Buffer.concat([alice.pem, bob.pem]))

    const isolate = { 'ssh-control': 'local', 'ssh-life': 'local' }
    const control = manager(env, 'control', 'ssh-control', isolate)
    const life = manager(env, 'life', 'ssh-life', isolate)
    const office = await startHost(env, 'office', [
      {
        ...row('wire', 'go:link-ssh-listen', {
          ...config,
          listenAddress: '127.0.0.1:0',
          profiles: { relay: { ...profile, inner: inner({ ...env.identity, ca }) } },
          controlService: 'ssh-control',
          lifecycleService: 'ssh-life',
        }),
        isolate,
      },
      holder('office'),
      control.ui,
      life.ui,
    ])
    await Promise.all([
      office.waitFor(/management socket ready ssh-control/),
      office.waitFor(/management socket ready ssh-life/),
    ])
    const listening = await control.until((s) => s.phase === 'listening')
    assert.equal(listening.retryCount, 0)
    const {
      cursor: { instance },
    } = await life.invoke('waitEvents', {})
    async function startDevice(name, identity) {
      const ui = manager(env, name, 'ssh-control', isolate)
      const events = manager(env, name + '-life', 'ssh-life', isolate)
      const host = await startHost(env, name, [
        {
          ...row('wire', 'go:link-ssh-dial', {
            ...config,
            targetAddress: listening.boundAddress,
            profiles: { relay: { ...profile, inner: inner(identity.files) } },
            controlService: 'ssh-control',
            lifecycleService: 'ssh-life',
          }),
          isolate,
        },
        holder(name),
        {
          ...row('pair', probe, { name, pair: true }),
          inject: ['office', name],
        },
        ui.ui,
        events.ui,
      ])
      await Promise.all([
        host.waitFor(/management socket ready ssh-control/),
        host.waitFor(/management socket ready ssh-life/),
        host.waitFor(/paired callbacks/),
      ])
      const connected = await ui.until((s) => s.phase === 'connected')
      const snapshot = await events.invoke('waitEvents', {})
      return { name, ui, connected, host, events, snapshot }
    }
    const [a, b] = await Promise.all([startDevice('a', alice), startDevice('b', bob)])
    async function exchange({ host, name }, step) {
      const out = name + '-' + step
      const back = 'office-' + out
      assert.deepEqual(await call(host, name + '.send', 'office', out), ['office', out])
      assert.deepEqual(await call(office, 'office.send', name, back), [name, back])
    }
    await exchange(a, 'before')
    await exchange(b, 'before')
    const before = await history(life, instance)
    const active = (grant) => {
      const connection = before.active.find((e) => e.grant === grant)
      assert.ok(connection, 'missing active grant ' + grant)
      return connection
    }
    const outer = active('relay')
    const first = active(alice.grant)
    const second = active(bob.grant)
    assert.equal(outer.stage, 'forwarding')
    assert.equal(first.stage, 'attached')
    assert.equal(second.stage, 'attached')
    assert.equal(new Set([outer.connection, first.connection, second.connection]).size, 3)
    assert.equal(before.active.length, 3)
    const status = await control.until((s) => s.connections === 2)
    assert.deepEqual(outerState(status), outerState(listening))

    const revision = await life.invoke('revoke', instance, alice.grant, before.revision)
    const revoked = await history(life, instance)
    assert.equal(revision, before.revision + 1)
    assert.equal(revoked.revision, revision)
    assert.deepEqual(
      revoked.events.slice(before.events.length).map((e) => [e.stage, e.connection, e.grant, e.reason]),
      [
        ['policy', '', alice.grant, 'revoked'],
        ['ended', first.connection, alice.grant, 'revoked'],
      ],
    )
    await a.ui.until((s) => s.phase === 'failed')
    const staleDevice = await call(a.host, 'a.send', 'office', 'stale-a')
    const staleOffice = await call(office, 'office.send', 'a', 'stale-office')
    assert.deepEqual(staleDevice, { rejected: true, code: 'peer-gone' })
    assert.deepEqual(staleOffice, staleDevice)

    // Reuse A's unchanged row and key for exactly one real retry.
    await a.ui.invoke('start')
    const denied = await a.ui.until((s) => s.phase === 'failed')
    assert.equal(denied.lastError, 'admission-denied')
    const last = await control.until((s) => s.connections === 1 && s.lastClientError === 'revoked')
    assert.deepEqual(outerState(last), outerState(status))
    await exchange(b, 'after')
    assert.deepEqual(await b.ui.invoke('status'), b.connected)
    assert.deepEqual(await call(office, 'office.received'), ['a-before', 'b-before', 'b-after'])
    assert.deepEqual(await call(a.host, 'a.received'), ['office-a-before'])
    assert.deepEqual(await call(b.host, 'b.received'), ['office-b-before', 'office-b-after'])

    const after = await history(life, instance)
    const retry = after.events.slice(revoked.events.length)
    assert.deepEqual(
      retry.map((e) => [e.stage, e.reason]),
      [
        ['attempt', undefined],
        ['ended', 'revoked'],
      ],
    )
    assert.equal(retry[0].connection, retry[1].connection)
    assert.ok(!before.active.some((e) => e.connection === retry[0].connection))
    assert.equal(after.active.length, 2)
    for (const current of [outer, second]) {
      assert.deepEqual(
        after.active.find((e) => e.connection === current.connection),
        current,
      )
    }
    const stages = (connection) => after.events.filter((e) => e.connection === connection).map((e) => e.stage)
    assert.deepEqual(stages(outer.connection), ['attempt', 'authorized', 'forwarding'])
    assert.deepEqual(stages(first.connection), ['attempt', 'authorized', 'attached', 'ended'])
    assert.deepEqual(stages(second.connection), ['attempt', 'authorized', 'attached'])
    assert.equal(after.events.filter((e) => e.stage === 'forwarding').length, 1)
    assert.equal(after.events.filter((e) => e.stage === 'attached').length, 2)
    for (const device of [a, b]) {
      const dial = await history(device.events, device.snapshot.cursor.instance)
      const original = device.snapshot.active.find((e) => e.stage === 'attached')
      assert.ok(original)
      assert.deepEqual(
        dial.events.filter((e) => e.stage === 'attached'),
        [original],
      )
      const ends = dial.events.filter((e) => e.connection === original.connection && e.stage === 'ended')
      assert.equal(ends.length, device === a ? 1 : 0)
      if (device === b) assert.deepEqual(dial.cursor, device.snapshot.cursor)
    }
    t.diagnostic(
      'outer ' +
        JSON.stringify({
          instance,
          outer,
          state: outerState(last),
          connections: [status.connections, last.connections],
        }),
    )
    t.diagnostic(
      'inner ' +
        JSON.stringify({
          instance,
          a: first.connection,
          b: second.connection,
          events: after.events.filter((e) => e.connection !== outer.connection),
        }),
    )
  },
)
