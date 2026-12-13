import assert from 'node:assert/strict'
import test from 'node:test'
import { createServer, createConnection } from 'node:net'
import { join } from 'node:path'
import { mkdtemp, rm, writeFile } from 'node:fs/promises'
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

// Pin both the broker and the external device client. All ports are temporary.
const image = 'eclipse-mosquitto@sha256:fa12172a051310efe5bcb7a6a11b77bd5faacb82cbacd7742aa758bf024fd8e4'
async function broker(t) {
  const script = [
    'mosquitto_passwd -b -c /tmp/users demo test-only',
    'chown mosquitto /tmp/users',
    'printf "%s\\n" "listener 1883" "allow_anonymous false" "password_file /tmp/users" > /tmp/server.conf',
    'exec mosquitto -c /tmp/server.conf',
  ].join(' && ')
  const { stdout } = await exec('docker', [
    'run',
    '--rm',
    '-d',
    '-p',
    '127.0.0.1::1883',
    '--entrypoint',
    'sh',
    image,
    '-c',
    script,
  ])
  const id = stdout.trim()
  t.after(() => exec('docker', ['rm', '-f', id]))
  const port = Number((await exec('docker', ['port', id, '1883/tcp'])).stdout.trim().split(':').at(-1))
  const publish = async (...args) =>
    exec(
      'docker',
      ['exec', id, 'mosquitto_pub', '-V', 'mqttv5', '-u', 'demo', '-P', 'test-only', '-q', '1', ...args],
      { timeout: 6000 },
    )
  for (let i = 0; i < 30; i++) {
    try {
      await publish('-t', 'ready', '-n')
      return { port, publish }
    } catch (e) {
      if (i === 29) assert.fail((await exec('docker', ['logs', id])).stderr + e)
      await delay(100)
    }
  }
}

// One subscriber goes through this loopback switch. Pause the client half
// to withhold a real PUBACK, then drop the connection without forwarding it.
async function gate(t, port) {
  let current,
    blocked = false,
    attempts = 0
  const server = createServer((client) => {
    attempts++
    if (blocked) {
      client.destroy()
      return
    }
    const upstream = createConnection(port, '127.0.0.1')
    const drop = () => {
      client.destroy()
      upstream.destroy()
    }
    for (const s of [client, upstream]) {
      s.on('error', drop)
      s.on('close', drop)
    }
    client.pipe(upstream).pipe(client)
    current = { client, drop }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  t.after(() => {
    current?.drop()
    server.close()
  })
  return {
    port: server.address().port,
    pause: () => current.client.pause(),
    cut: () => {
      blocked = true
      current.drop()
    },
    resume: () => {
      blocked = false
    },
    attempts: () => attempts,
  }
}

test('MQTT 5 fanout, retained replay, QoS 1 retry and session recovery', { timeout: 90000 }, async (t) => {
  const device = await broker(t)
  const bridge = await gate(t, device.port)
  const env = await fixture(t)
  await exec('go', ['build', '-o', join(env.goDir, 'protocol-mqtt'), './cmd/protocol-mqtt'], {
    cwd: new URL('../', import.meta.url),
  })
  const passwordFile = join(env.dir, 'password')
  await writeFile(passwordFile, 'test-only', { mode: 0o600 })
  function client(id, port, clearOnUnload) {
    const service = 'topics-' + id
    const isolate = { [service]: 'local' }
    const ui = manager(env, id, service, isolate)
    const config = {
      service,
      broker: 'mqtt://127.0.0.1:' + port,
      clientID: id,
      username: 'demo',
      passwordFile,
      subscriptions: [
        { filter: 'lab/+/reading', qos: 1 },
        { filter: id === 'first' ? 'result/#' : 'command/#', qos: 1 },
      ],
      publishTopics: ['lab/1/reading', 'command/sample', 'result/42'],
      queue: id === 'second' ? 1 : 16,
      sessionExpirySeconds: 120,
      clearOnUnload,
      resumeOnStart: true,
    }
    const rows = [{ ...row(id, 'go:protocol-mqtt', config), isolate }, ui.ui]
    const ready = async (host, offset = 0) => {
      await host.waitFor(new RegExp('management socket ready ' + service), offset)
      return ui.until((st) => st.phase === 'ready')
    }
    async function read(topic, bytes, qos = 1) {
      await ui.until((st) => st.queued > 0)
      const m = await ui.invoke('receive')
      assert.equal(m.topic, topic)
      assert.deepEqual(Object.values(m.payload), bytes)
      assert.equal(m.qos, qos)
      assert.ok(Number.isFinite(Date.parse(m.receivedAt)))
      return m
    }
    return { rows, ready, read, ui, publish: (p) => ui.invoke('publish', p) }
  }
  const a = client('first', bridge.port, true),
    b = client('second', device.port, false)
  const denied = client('denied', device.port, false)
  const wrong = join(env.dir, 'rejected')
  await writeFile(wrong, 'invalid', { mode: 0o600 })
  denied.rows[0].config.passwordFile = wrong
  const host = await startHost(env, 'workshop', denied.rows)
  await host.waitFor(/management socket ready topics-denied/)
  assert.equal((await denied.ui.until((s) => s.lastError === 'auth-rejected')).connections, 0)
  await host.reload(a.rows)
  assert.equal((await a.ready(host)).sessionPresent, false)
  const topic = 'lab/1/reading'
  await device.publish('-t', topic, '-r', '-m', '19')
  assert.equal((await a.read(topic, [49, 57])).retained, false)
  const all = [...a.rows, ...b.rows]
  await host.reload(all)
  await b.ready(host)
  assert.equal((await b.read(topic, [49, 57])).retained, true)
  const payload = [0, 255, 3]
  assert.equal((await a.publish({ topic, payload, qos: 0 })).brokerAck, false)
  await Promise.all([a.read(topic, payload, 0), b.read(topic, payload, 0)])
  await assert.rejects(a.publish({ topic: 'other', payload, qos: 1 }), /disallowed/)
  const result = await a.publish({
    topic: 'command/sample',
    qos: 1,
    payload: [42],
    responseTopic: 'result/42',
    correlationData: [0, 42],
  })
  assert.equal(result.brokerAck, true)
  assert.equal((await a.ui.invoke('status')).queued, 0)
  const cmd = await b.read('command/sample', [42])
  assert.deepEqual(Object.values(cmd.correlationData), [0, 42])
  await b.publish({ topic: cmd.responseTopic, qos: 1, payload: [99], correlationData: [0, 42] })
  assert.deepEqual(Object.values((await a.read('result/42', [99])).correlationData), [0, 42])

  bridge.pause()
  await device.publish('-t', topic, '-m', 'x')
  const first = await a.read(topic, [120])
  assert.equal(first.duplicate, false)
  await b.read(topic, [120])
  bridge.cut()
  await a.ui.until((s) => s.phase === 'retrying')
  await device.publish('-t', topic, '-m', 'y')
  await b.read(topic, [121])
  bridge.resume()
  const resumed = await a.ui.until((s) => s.phase === 'ready' && s.connections === 2)
  assert.equal(resumed.sessionPresent, true)
  assert.equal(resumed.subscribeCount, 1)
  const retry = await a.read(topic, [120])
  assert.equal(retry.duplicate, true)
  assert.equal(retry.packetID, first.packetID)
  await a.read(topic, [121])
  bridge.cut()
  await a.ui.until((s) => s.phase === 'retrying')
  // A separate Clean Start client clears the stored session while offline.
  await device.publish('-i', 'first', '-t', 'reset', '-n')
  bridge.resume()
  const rebuilt = await a.ui.until((s) => s.phase === 'ready' && s.connections === 3)
  assert.equal(rebuilt.sessionPresent, false)
  assert.equal(rebuilt.subscribeCount, 2)
  assert.equal((await a.read(topic, [49, 57])).retained, true)
  assert.equal((await a.publish({ topic, payload, qos: 1, retain: true })).brokerAck, true)
  await Promise.all([a.read(topic, payload), b.read(topic, payload)])

  const off = host.output().length
  await host.reload([])
  await Promise.all(
    ['first', 'second'].map((id) => host.waitFor(new RegExp(id + ': (?:removed|unloaded|stopped)'), off)),
  )
  const attempts = bridge.attempts()
  await device.publish('-t', topic, '-m', 'z')
  await delay(1250)
  assert.equal(bridge.attempts(), attempts)
  const on = host.output().length
  await host.reload(all)
  assert.equal((await a.ready(host, on)).sessionPresent, false)
  assert.equal((await b.ready(host, on)).sessionPresent, true)
  assert.equal((await a.read(topic, payload)).retained, true)
  assert.equal((await b.read(topic, [122])).retained, false)

  // A saturated subscriber closes before PUBACK. The other continues
  // reading, and Mosquitto retries once the slow subscriber drains.
  await device.publish('-t', topic, '-m', '1')
  await a.read(topic, [49])
  await b.ui.until((s) => s.queued === 1)
  await device.publish('-t', topic, '-m', '2')
  await a.read(topic, [50])
  await b.ui.until((s) => s.queueFull > 0)
  await b.read(topic, [49])
  await b.ui.until((s) => s.phase === 'ready' && s.connections >= 2 && s.sessionPresent)
  assert.equal((await b.read(topic, [50])).duplicate, true)
  assert.equal((await a.ui.invoke('status')).connections, 1)
})
