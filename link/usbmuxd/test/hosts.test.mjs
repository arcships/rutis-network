import test from 'node:test'
import assert from 'node:assert/strict'
import { randomUUID } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { createConnection } from 'node:net'
import { once } from 'node:events'
import { exec, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'
import { manager } from '../../tcp/node/test/fixtures/manager.mjs'
import { daemon } from './fixtures/daemon.mjs'

async function released(port, pid) {
  assert.throws(() => process.kill(pid, 0), { code: 'ESRCH' })
  const socket = createConnection(port, '127.0.0.1')
  try {
    await assert.rejects(once(socket, 'connect'), { code: 'ECONNREFUSED' })
  } finally {
    socket.destroy()
  }
}

test(
  'two USB devices on one port keep independent iproxy processes and sessions',
  { timeout: 90000 },
  async (t) => {
    const env = await setup(t)
    await exec('go', ['build', '-o', join(env.goDir, 'link-usbmuxd'), './cmd/link-usbmuxd'], {
      cwd: new URL('../', import.meta.url),
    })
    const proxy = (await exec('which', ['iproxy'])).stdout.trim()
    const devicePort = 7443
    const mux = await daemon(env, devicePort)
    const marker = randomUUID()
    // Record the PID of the exact child, then exec the real binary. The
    // simulated trust decision never calls the machine's pairing service.
    await writeFile(
      join(env.dir, 'iproxy'),
      `#!/bin/sh
set -eu
[ "$1" = -l ] && [ "$2" = -u ] && [ "$4" = -s ] && [ "$5" = 127.0.0.1 ] || exit 2
echo $$ > "$TEST_DIR/$3.pid"
exec "$REAL_IPROXY" "$@"
`,
      { mode: 0o700 },
    )
    await writeFile(
      join(env.dir, 'idevicepair'),
      `#!/bin/sh
[ "$1" = -u ] && [ "$3" = validate ] && [ -e "$TEST_DIR/$2.trusted" ]
`,
      { mode: 0o700 },
    )

    async function endpoint(id, udid) {
      const peer = await startHost(env, 'phone' + id, [
        ...(id === 1 ? [row('device', 'test/fixtures/remote-marker.mjs', {})] : []),
        row('listener', 'go:link-tcp-listen', { ...env.identity, port: 0, admission: { mode: 'open' } }),
      ])
      const port = Number((await peer.waitFor(/link\/tcp listening 127\.0\.0\.1:(\d+)/))[1])
      const service = 'status-' + id,
        life = 'life-' + id
      const isolate = { [service]: 'local', [life]: 'local' }
      const ui = manager(env, 'ui' + id, service, isolate),
        events = manager(env, 'life' + id, life, isolate)
      const wire = {
        ...row('usb' + id, 'go:link-usbmuxd', {
          udid,
          devicePort,
          ...env.identity,
          statusService: service,
          lifecycleService: life,
        }),
        isolate,
      }
      const device = { id, udid, target: 0 }
      async function history() {
        const { cursor } = await events.invoke('waitEvents', {})
        if (!cursor.sequence) return []
        const batch = await events.invoke('waitEvents', { instance: cursor.instance, sequence: 0 })
        assert.equal(batch.gap, false)
        return batch.events
      }
      return {
        id,
        device,
        peer,
        history,
        ui,
        port,
        rows: [wire, ui.ui, events.ui],
        trust: () => writeFile(join(env.dir, udid + '.trusted'), ''),
        pid: async () => Number(await readFile(join(env.dir, udid + '.pid'), 'utf8')),
      }
    }
    const a = await endpoint(1, '00008110-0000000000000001')
    const b = await endpoint(2, '00008110-0000000000000002')
    mux.devices.set(b.id, b.device)
    b.device.target = b.port
    await b.trust()
    const beacon = row('beacon', 'test/fixtures/witness.mjs', { proof: marker })
    const host = await startHost(env, 'desk', [beacon, ...a.rows, ...b.rows], {
      env: {
        ...process.env,
        TEST_DIR: env.dir,
        REAL_IPROXY: proxy,
        PATH: env.dir + ':' + process.env.PATH,
        USBMUXD_SOCKET_ADDRESS: mux.address,
      },
    })
    await host.waitFor(/management socket ready status-1/)
    await host.waitFor(/management socket ready status-2/)
    await a.ui.until((s) => s.lastError === 'device-unavailable')
    const stable = await b.ui.until((s) => s.phase === 'connected')
    const sibling = await b.history(),
      siblingPID = await b.pid()
    await b.peer.call(marker, 1)
    mux.devices.set(a.id, a.device)
    await a.ui.until((s) => s.lastError === 'pairing-unconfirmed')
    await a.trust()
    await a.ui.until((s) => s.lastError === 'port-unavailable')
    const attached = (events) => events.filter((e) => e.stage === 'attached')
    assert.deepEqual(attached(await a.history()), [])
    a.device.target = a.port
    const first = await a.ui.until((s) => s.phase === 'connected')
    await a.peer.call(marker, 2)
    const devicePid = JSON.parse((await a.peer.rootCall('routed-marker.pid')).stdout)
    const remotePid = async () => JSON.parse((await host.rootCall('routed-marker.pid')).stdout)
    assert.equal(await remotePid(), devicePid)
    const pid = await a.pid()
    assert.ok(Number.isSafeInteger(pid) && pid > 1 && pid !== siblingPID)
    process.kill(pid, 'SIGKILL')
    await a.ui.until((s) => s.phase === 'retrying')
    await released(first.localPort, pid)
    await a.ui.until((s) => s.phase === 'connected')
    assert.notEqual(await a.pid(), pid)
    await a.peer.call(marker, 3)

    mux.devices.delete(a.id)
    a.device.client.destroy()
    await a.ui.until((s) => s.lastError === 'device-unavailable')
    mux.devices.set(a.id, a.device)
    const third = await a.ui.until((s) => s.phase === 'connected')
    await a.peer.call(marker, 4)
    assert.equal(await remotePid(), devicePid)
    const all = await a.history(),
      mounts = attached(all)
    assert.equal(mounts.length, 3)
    assert.equal(new Set(mounts.map((m) => m.connection)).size, 3)
    assert.deepEqual(
      all
        .filter((e) => e.stage === 'ended' && mounts.some((m) => m.connection === e.connection))
        .map((e) => e.connection),
      mounts.slice(0, 2).map((m) => m.connection),
    )
    const lastPID = await a.pid()
    const offset = host.output().length
    await host.reload([beacon, ...b.rows])
    await host.waitFor(/usb1: (?:removed|unloaded|stopped)/, offset)
    await released(third.localPort, lastPID)
    assert.deepEqual(await b.history(), sibling)
    assert.deepEqual(await b.ui.invoke('status'), stable)
    assert.equal(await b.pid(), siblingPID)
    await b.peer.call(marker, 5)
    await assert.rejects(host.rootCall('routed-marker.pid'), /no row provides/)
    const before = host.output().length
    await host.reload([beacon])
    await host.waitFor(/usb2: (?:removed|unloaded|stopped)/, before)
    await released(stable.localPort, siblingPID)
  },
)
