// Both endpoints are stock desktop hosts. Each stream crosses a real adbd
// twice: the opposite mapping stands in for the app's device-local socket.
import test from 'node:test'
import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { join } from 'node:path'
import { exec, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'
import { manager } from '../../tcp/node/test/fixtures/manager.mjs'
import { availablePort } from '../../tcp/node/test/fixtures/sshd.mjs'

const serial = process.env.RUTIS_ADB_EMULATOR
async function adb(...args) {
  const { stdout } = await exec('adb', ['-s', serial, ...args], { timeout: 8000 })
  return stdout.trim()
}

test(
  'ADB forward and reverse carry admitted sessions, recover and clean up independently',
  { timeout: 90000 },
  async (t) => {
    assert.match(serial ?? '', /^emulator-\d+$/, 'set RUTIS_ADB_EMULATOR to a dedicated emulator')
    assert.equal(await adb('get-state'), 'device')
    const env = await setup(t)
    await exec('go', ['build', '-o', join(env.goDir, 'link-adb'), './cmd/link-adb'], {
      cwd: new URL('../', import.meta.url),
    })
    const marker = randomUUID()
    const policy = { ...env.identity, admission: { mode: 'open' } }
    const target = await availablePort()
    // Use two distinct app ports on a disposable emulator. Never recycle
    // the same reverse target as a temporary port reservation.
    const remote = 17443,
      devicePort = 17444
    const existing = await adb('reverse', '--list')
    assert.doesNotMatch(existing, /\btcp:1744[34]\b/, 'test app ports already mapped')
    await adb('reverse', '--no-rebind', 'tcp:' + remote, 'tcp:' + target)
    env.stops.push(() => adb('reverse', '--remove', 'tcp:' + remote))
    const local = await adb('forward', '--no-rebind', 'tcp:0', 'tcp:' + devicePort)
    assert.match(local, /^\d+$/)
    env.stops.push(() => adb('forward', '--remove', 'tcp:' + local))
    function adapter(id, direction, port) {
      const service = id + '-status',
        life = id + '-events'
      const isolate = { [service]: 'local', [life]: 'local' }
      const status = manager(env, id, service, isolate),
        events = manager(env, id + '-life', life, isolate)
      const wire = {
        ...row(id, 'go:link-adb', {
          serial,
          direction,
          devicePort: Number(port),
          ...env.identity,
          statusService: service,
          lifecycleService: life,
        }),
        isolate,
      }
      return { rows: [wire, status.ui, events.ui], status, events }
    }
    const a = adapter('a', 'forward', remote)
    const b = adapter('b', 'reverse', devicePort)
    const busy = adapter('busy', 'reverse', remote)
    const beacon = row('beacon', 'test/fixtures/witness.mjs', { proof: marker })
    const desktop = await startHost(env, 'desk', [beacon, ...a.rows, ...b.rows, ...busy.rows])
    await Promise.all(
      ['a', 'b', 'busy'].map((id) =>
        desktop.waitFor(new RegExp('management socket ready ' + id + '-status')),
      ),
    )
    await busy.status.until((s) => s.lastError === 'mapping-conflict')
    await a.status.until((s) => s.lastError === 'port-unavailable')
    await b.status.until((s) => s.phase === 'listening')
    const first = await startHost(env, 'first', [
      row('listener', 'go:link-tcp-listen', { ...policy, port: target }),
      row('device', 'test/fixtures/remote-marker.mjs', {}),
    ])
    const second = await startHost(env, 'second', [
      row('dial', 'go:link-tcp-dial', { ...policy, port: Number(local), reconnect: true }),
    ])
    // The Go listener can already dial back to the desktop witness
    // while the device's Node runtime is still loading its own service.
    await first.waitFor(/device: running/)
    await Promise.all([first.call(marker, 1), second.call(marker, 2)])
    const devicePid = JSON.parse((await first.rootCall('routed-marker.pid')).stdout)
    const remotePid = async () => JSON.parse((await desktop.rootCall('routed-marker.pid')).stdout)
    assert.equal(await remotePid(), devicePid)
    const forward = await a.status.until((s) => s.phase === 'connected')
    const reverse = await b.status.until((s) => s.phase === 'connected')
    const history = async (adapter) => {
      const { cursor } = await adapter.events.invoke('waitEvents', {})
      if (!cursor.sequence) return []
      const batch = await adapter.events.invoke('waitEvents', { instance: cursor.instance, sequence: 0 })
      assert.equal(batch.gap, false)
      return batch.events
    }
    const attaches = (events) => events.filter((e) => e.stage === 'attached')
    assert.deepEqual(await history(busy), [])
    const original = attaches(await history(a))
    assert.equal(original.length, 1)
    const sibling = await history(b)
    assert.equal(attaches(sibling).length, 1)

    // Dropping the mapping does not necessarily interrupt a stream in flight.
    // The monitor must fence it and reacquire rather than reuse the old handle.
    await adb('forward', '--remove', 'tcp:' + forward.localPort)
    await desktop.waitFor(/link\/adb forward .* retrying .*mapping-lost/)
    await a.status.until((s) => s.phase === 'connected')
    await first.call(marker, 3)
    assert.equal(await remotePid(), devicePid)
    const recovered = await history(a)
    assert.equal(attaches(recovered).length, 2)
    assert.notEqual(attaches(recovered)[1].connection, original[0].connection)
    assert.equal(
      recovered.filter((e) => e.connection === original[0].connection && e.stage === 'ended').length,
      1,
    )
    const live = await a.status.invoke('status')
    const offset = desktop.output().length
    await desktop.reload([beacon, ...b.rows])
    await desktop.waitFor(/a: (?:removed|unloaded|stopped)/, offset)
    await second.call(marker, 4)
    await assert.rejects(desktop.rootCall('routed-marker.pid'), /no row provides/)
    assert.deepEqual(await history(b), sibling)
    assert.deepEqual(await b.status.invoke('status'), reverse)
    const mappings = async (direction) =>
      (await adb(direction, '--list')).split('\n').map((x) => x.split(/\s+/).slice(1).join(' '))
    assert.ok(!(await mappings('forward')).includes('tcp:' + live.localPort + ' tcp:' + remote))
    const before = desktop.output().length
    await desktop.reload([beacon])
    await desktop.waitFor(/b: (?:removed|unloaded|stopped)/, before)
    assert.ok(!(await mappings('reverse')).includes('tcp:' + devicePort + ' tcp:' + reverse.localPort))
    assert.ok((await mappings('forward')).includes('tcp:' + local + ' tcp:' + devicePort))
    assert.ok((await mappings('reverse')).includes('tcp:' + remote + ' tcp:' + target))
  },
)
