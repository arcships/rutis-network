import assert from 'node:assert/strict'
import test from 'node:test'
import { createSocket } from 'node:dgram'
import { join } from 'node:path'
import { mkdtemp, rm } from 'node:fs/promises'
import { once } from 'node:events'
import { setTimeout as delay } from 'node:timers/promises'
import { tmpdir } from 'node:os'
import { exec, row, setup, startHost } from '../../../link/tcp/node/test/fixtures/hosts.mjs'
import { manager } from '../../../link/tcp/node/test/fixtures/manager.mjs'

async function fixture(t) {
  const pluginDir = await mkdtemp(join(tmpdir(), 'device-'))
  t.after(() => rm(pluginDir, { recursive: true, force: true }))
  return setup(t, { pluginDir })
}

async function bind(t, port = 0, address = '127.0.0.1') {
  const sock = createSocket('udp4')
  sock.bind(port, address)
  await once(sock, 'listening')
  t.after(() => sock.close())
  return sock
}

test('two UDP devices, raw sequences, group membership and row teardown', { timeout: 45000 }, async (t) => {
  const env = await fixture(t)
  await exec('go', ['build', '-o', join(env.goDir, 'protocol-udp'), './cmd/protocol-udp'], {
    cwd: new URL('../', import.meta.url),
  })
  const service = 'meter'
  const isolate = { meter: 'local' }
  const ui = manager(env, 'meter', service, isolate)
  const iface = process.platform === 'darwin' ? 'lo0' : 'lo'
  const group = '239.255.82.73'
  const wire = {
    ...row('datagrams', 'go:protocol-udp', {
      service,
      bind: '0.0.0.0:0',
      interface: iface,
      groups: [group],
      maxBytes: 4,
      sendPerSecond: 100000,
      queue: 8,
    }),
    isolate,
  }
  const host = await startHost(env, 'collector', [wire, ui.ui])
  await host.waitFor(/management socket ready meter/)
  const { local } = await ui.invoke('status')
  const port = Number(local.split(':')[1])
  const a = await bind(t),
    b = await bind(t)
  const source = (s) => '127.0.0.1:' + s.address().port
  const send = (socket, data, to = '127.0.0.1') =>
    new Promise((ok, fail) => socket.send(Buffer.from(data), port, to, (e) => (e ? fail(e) : ok())))
  async function receive(socket, data) {
    await ui.until((s) => s.queued > 0)
    const msg = await ui.invoke('receive')
    assert.deepEqual(Object.values(msg.payload), data)
    assert.equal(msg.from, source(socket))
    assert.ok(Number.isFinite(Date.parse(msg.receivedAt)))
  }
  await send(a, [1, 2, 3, 4, 5, 6, 7, 8])
  await ui.until((s) => s.oversized === 1)
  for (const [socket, n] of [
    [a, 1],
    [b, 1],
    [a, 3],
    [a, 3],
    [a, 2],
    [b, 4],
  ]) {
    const bytes = [0, 255, 0, n]
    await send(socket, bytes)
    await receive(socket, bytes)
  }
  const reply = once(b, 'message', { signal: AbortSignal.timeout(3000) })
  assert.equal(await ui.invoke('send', source(b), [255, 0]), 2)
  const [payload, origin] = await reply
  assert.deepEqual([...payload], [255, 0])
  assert.equal(origin.port, port)
  a.setMulticastInterface('127.0.0.1')
  a.setMulticastLoopback(true)
  a.setMulticastTTL(1)
  assert.deepEqual((await ui.invoke('status')).groups, [group])
  const multicast = await bind(t, 0, '0.0.0.0')
  multicast.addMembership(group, '127.0.0.1')
  const announcement = once(multicast, 'message', { signal: AbortSignal.timeout(3000) })
  await ui.invoke('send', group + ':' + multicast.address().port, [18])
  assert.deepEqual([...(await announcement)[0]], [18])
  await send(a, [7], group)
  await receive(a, [7])
  await ui.invoke('leave', group)
  await send(a, [8], group)
  await delay(120)
  assert.equal((await ui.invoke('status')).queued, 0)
  await send(b, [9])
  await receive(b, [9])
  await ui.invoke('join', group)
  await send(a, [10], group)
  await receive(a, [10])
  const offset = host.output().length
  await host.reload([])
  await host.waitFor(/datagrams: (?:removed|unloaded|stopped)/, offset)
  await bind(t, port, '0.0.0.0')
})
