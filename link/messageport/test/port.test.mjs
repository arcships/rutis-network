import assert from 'node:assert/strict'
import { EventEmitter } from 'node:events'
import test from 'node:test'
import { attachMessagePort } from '../dist/port.js'

function peer(port, receive = () => {}) {
  let far
  let ends = 0
  const link = attachMessagePort(port, {
    open(channel) {
      far = channel
      return {
        receive,
        end() {
          ends++
        },
      }
    },
  })
  return {
    link,
    get far() {
      return far
    },
    get ends() {
      return ends
    },
  }
}

test(
  'one delivery in flight until the slow receiver acknowledges, independent sibling survives disposal',
  { timeout: 5000 },
  async () => {
    const channel = new MessageChannel()
    const gate = Promise.withResolvers()
    const arrived = Promise.withResolvers()
    const a = peer(channel.port1)
    const b = peer(channel.port2, async (bytes) => {
      assert.deepEqual([...bytes], [1, 2])
      arrived.resolve()
      await gate.promise
    })
    const sibling = new MessageChannel()
    const received = []
    const c = peer(sibling.port1)
    const d = peer(sibling.port2, (data) => received.push([...data]))
    try {
      await Promise.all([a, b, c, d].map((p) => p.link.ready))
      const backing = Uint8Array.of(0, 1, 2, 3)
      let acknowledged = false
      const write = a.far.send(backing.subarray(1, 3)).then(() => {
        acknowledged = true
      })
      await arrived.promise
      assert.equal(acknowledged, false)
      assert.equal(backing.length, 4)
      gate.resolve()
      await write
      await a.link.close()
      await b.link.close()
      await assert.rejects(a.far.send(backing))
      await c.far.send(new Uint8Array())
      assert.deepEqual(received, [[]])
      assert.equal(a.ends, 1)
      assert.equal(b.ends, 1)
    } finally {
      gate.resolve()
      await Promise.all([a, b, c, d].map((p) => p.link.close()))
    }
  },
)

test(
  'malformed traffic disposes the session once, including when mount is late',
  { timeout: 5000 },
  async () => {
    const { port1, port2 } = new MessageChannel()
    const opening = Promise.withResolvers(),
      mounted = Promise.withResolvers(),
      ended = Promise.withResolvers()
    let ends = 0
    const link = attachMessagePort(port1, {
      open() {
        opening.resolve()
        return mounted.promise
      },
    })
    await opening.promise
    const peerClosed = Promise.withResolvers()
    port2.onmessage = (e) => peerClosed.resolve(e.data)
    port2.postMessage('unexpected')
    assert.equal(await peerClosed.promise, 'rutis-port/1:close')
    mounted.resolve({
      receive() {
        assert.fail('late delivery')
      },
      end() {
        ends++
        ended.resolve()
      },
    })
    await ended.promise
    await link.close()
    port2.close()
    assert.equal(ends, 1)
  },
)

test('oversize and concurrent sends reject pending writes and release ports', { timeout: 5000 }, async () => {
  for (const mode of ['oversize', 'concurrent']) {
    const { port1, port2 } = new MessageChannel()
    const a = peer(port1)
    await a.link.ready
    let prior
    if (mode === 'concurrent') prior = assert.rejects(a.far.send(new Uint8Array(1)))
    await assert.rejects(a.far.send(new Uint8Array(mode === 'oversize' ? (16 << 20) + 1 : 0)))
    await prior
    await a.link.close()
    port2.close()
    assert.equal(a.ends, 1)
  }
})

test(
  'disposal cancels readiness and permits a new port while the old mount is pending',
  { timeout: 5000 },
  async () => {
    const old = new MessageChannel()
    const started = Promise.withResolvers()
    const mount = Promise.withResolvers()
    const ended = Promise.withResolvers()
    let ends = 0
    const link = attachMessagePort(old.port1, {
      open() {
        started.resolve()
        return mount.promise
      },
    })
    try {
      await started.promise
      const canceled = assert.rejects(link.ready, /port closed/)
      await link.close()
      await canceled
      const fresh = new MessageChannel()
      const received = []
      const a = peer(fresh.port1)
      const b = peer(fresh.port2, (bytes) => received.push(...bytes))
      try {
        await Promise.all([a.link.ready, b.link.ready])
        await a.far.send(Uint8Array.of(19))
        mount.resolve({
          receive() {
            assert.fail('delivery to a discarded session')
          },
          end() {
            ends++
            ended.resolve()
          },
        })
        await ended.promise
        await link.close()
        await a.far.send(Uint8Array.of(20))
        assert.deepEqual(received, [19, 20])
        assert.equal(ends, 1)
      } finally {
        await Promise.all([a.link.close(), b.link.close()])
      }
    } finally {
      old.port2.close()
    }
  },
)

test('main-process port closes during an unacknowledged send and releases its listeners', async () => {
  const frames = []
  let closes = 0
  const port = Object.assign(new EventEmitter(), {
    start() {},
    postMessage(value) {
      frames.push(structuredClone(value))
    },
    close() {
      closes++
    },
  })
  const a = peer(port)
  await a.link.ready
  const source = Uint8Array.of(1, 2)
  const pending = assert.rejects(a.far.send(source), /port closed/)
  source[0] = 9
  assert.deepEqual([...new Uint8Array(frames[0])], [1, 2])
  port.emit('close')
  await pending
  await a.link.close()
  assert.equal(port.listenerCount('message'), 0)
  assert.equal(port.listenerCount('close'), 0)
  assert.equal(closes, 1)
  assert.equal(a.ends, 1)
})
