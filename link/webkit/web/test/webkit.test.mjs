import assert from 'node:assert/strict'
import test from 'node:test'
import { setImmediate as tick } from 'node:timers/promises'
import { attachWebKit } from '../dist/webkit.js'

function host(t, post = () => true) {
  const events = new EventTarget()
  const sent = []
  const handler = {
    async postMessage(frame) {
      sent.push(frame)
      return post(frame)
    },
  }
  Object.assign(globalThis, {
    webkit: { messageHandlers: { rutis: handler } },
    addEventListener: events.addEventListener.bind(events),
    removeEventListener: events.removeEventListener.bind(events),
  })
  t.after(async () => {
    events.dispatchEvent(new Event('pagehide'))
    await tick()
    assert.equal(globalThis.__rutisWebKitReceive, undefined)
    delete globalThis.addEventListener
    delete globalThis.removeEventListener
    delete globalThis.webkit
  })
  return { sent, events }
}

function attach(t, { receive = () => {}, opening } = {}) {
  let far
  let ends = 0
  const link = attachWebKit({
    async open(channel) {
      far = channel
      await opening
      return {
        receive,
        end: () => {
          ends++
        },
      }
    },
  })
  const deliver = globalThis.__rutisWebKitReceive
  assert.equal(deliver.id, link.id)
  assert.match(link.id, /^[0-9a-f]{32}$/)
  t.after(() => link.close())
  return {
    ...link,
    deliver: (data) => deliver({ kind: 'data', data, id: link.id }),
    get far() {
      return far
    },
    get ends() {
      return ends
    },
  }
}

test('missing or refused handler never opens a session, and retry uses a fresh id', async (t) => {
  assert.throws(() => attachWebKit({}), /handler unavailable/)
  const { sent } = host(t, (frame) => frame.kind !== 'open' || frame.id !== sent[0].id)
  const denied = attach(t)
  await assert.rejects(denied.ready, /admission refused/)
  assert.equal(denied.far, undefined)
  const current = attach(t)
  await current.ready
  assert.notEqual(denied.id, current.id)
  assert.throws(() => attach(t), /already attached/)
  const receive = globalThis.__rutisWebKitReceive
  assert.equal(await receive({ kind: 'close', id: denied.id }), false)
  assert.equal(await receive({ kind: 'data', id: denied.id, data: 'AQ==' }), false)
  assert.equal(await denied.deliver('AQ=='), false)
  assert.equal(current.ends, 0)
  await current.far.send(Uint8Array.of(1))
  assert.deepEqual(sent.at(-1), { kind: 'data', id: current.id, data: 'AQ==' })
})

test('early native data waits for admission and a slow near while outbound delivery proceeds', async (t) => {
  const admitted = Promise.withResolvers()
  const consumed = Promise.withResolvers()
  const delivered = Promise.withResolvers()
  let reply
  const { sent } = host(t, ({ kind, id }) => {
    if (kind === 'open') {
      reply = globalThis.__rutisWebKitReceive({ kind: 'data', id, data: 'AP8=' })
      return admitted.promise
    }
    return true
  })
  const link = attach(t, {
    receive(bytes) {
      delivered.resolve(bytes)
      return consumed.promise
    },
  })
  await tick()
  assert.equal(link.far, undefined)
  admitted.resolve(true)
  assert.deepEqual(await delivered.promise, Uint8Array.of(0, 255))
  let ack = false
  reply.then(() => {
    ack = true
  })
  const bytes = Uint8Array.from({ length: 50000 }, (_, i) => i % 256)
  await link.far.send(bytes.subarray(1))
  assert.equal(sent.at(-1).data, Buffer.from(bytes.subarray(1)).toString('base64'))
  assert.equal(ack, false)
  consumed.resolve()
  assert.equal(await reply, true)
  assert.equal(await globalThis.__rutisWebKitReceive({ kind: 'close', id: link.id }), true)
  await link.close()
  assert.equal(link.ends, 1)
  assert.equal(sent.filter((f) => f.kind === 'close').length, 0)
})

test('pagehide cancels outstanding delivery in both directions and discards late acknowledgements', async (t) => {
  const pending = Promise.withResolvers()
  const { events, sent } = host(t, ({ kind }) => (kind === 'data' ? pending.promise : true))
  const link = attach(t, { receive: () => pending.promise })
  await link.ready
  const outgoing = assert.rejects(link.far.send(Uint8Array.of(5)), /closed/)
  const incoming = link.deliver('AA==')
  await tick()
  assert.equal(link.ends, 0)
  events.dispatchEvent(new Event('pagehide'))
  await outgoing
  assert.equal(await incoming, false)
  const next = attach(t)
  await next.ready
  pending.resolve(true)
  await tick()
  assert.equal(link.ends, 1)
  assert.equal(next.ends, 0)
  assert.equal(sent.filter((f) => f.kind === 'close').length, 1)
})

test('closing an incomplete mount releases the slot and ends a late near exactly once', async (t) => {
  const { sent } = host(t)
  const opening = Promise.withResolvers()
  const link = attach(t, { opening: opening.promise })
  await tick()
  assert.ok(link.far)
  const canceled = assert.rejects(link.ready, /closed/)
  await link.close()
  await canceled
  const sibling = attach(t)
  await sibling.ready
  opening.resolve()
  await tick()
  assert.equal(link.ends, 1)
  assert.equal(sibling.ends, 0)
  sibling.far.close({ kind: 'done' })
  await sibling.close()
  assert.equal(sibling.ends, 0)
  assert.equal(sent.filter((f) => f.kind === 'close').length, 2)
})

test('concurrent sends or deliveries terminate the offending session', async (t) => {
  const slow = Promise.withResolvers()
  host(t, ({ kind }) => (kind === 'data' ? slow.promise : true))
  const first = attach(t)
  await first.ready
  const blocked = assert.rejects(first.far.send(Uint8Array.of(1)), /closed/)
  await assert.rejects(first.far.send(Uint8Array.of(2)), /concurrent/)
  await blocked
  const second = attach(t, { receive: () => slow.promise })
  await second.ready
  const receiving = second.deliver('AQ==')
  await tick()
  assert.equal(await second.deliver('Ag=='), false)
  assert.equal(await receiving, false)
  slow.resolve(true)
  assert.equal(first.ends, 1)
  assert.equal(second.ends, 1)
})

test('malformed, empty and oversized data and failed replies close the bridge', async (t) => {
  host(t, ({ kind }) => (kind === 'data' ? false : true))
  let deliveries = 0
  for (const invalid of [
    undefined,
    1,
    '',
    'AA',
    '====',
    'AA?=',
    'AB==',
    'A'.repeat(4 * Math.ceil((16 << 20) / 3)),
    'A'.repeat(4 * Math.ceil((16 << 20) / 3) + 4),
  ]) {
    const link = attach(t, { receive: () => deliveries++ })
    await link.ready
    assert.equal(await link.deliver(invalid), false)
    await link.close()
    assert.equal(link.ends, 1)
  }
  assert.equal(deliveries, 0)
  for (const size of [0, 1, (16 << 20) + 1]) {
    const link = attach(t)
    await link.ready
    await assert.rejects(link.far.send(new Uint8Array(size)), size === 1 ? /refused/ : /size/)
    await link.close()
    assert.equal(link.ends, 1)
  }
})

test('a complete 16 MiB frame survives both directions', async (t) => {
  const { sent } = host(t)
  const payload = new Uint8Array(16 << 20).fill(0xfe)
  let received
  const link = attach(t, {
    receive(bytes) {
      received = bytes
    },
  })
  await link.ready
  await link.far.send(payload)
  assert.equal(await link.deliver(sent.at(-1).data), true)
  assert.deepEqual(received, payload)
})

test('session faults and rejected native promises detach the callback', async (t) => {
  host(t, ({ kind }) => {
    if (kind === 'data') throw Error('native error')
    return true
  })
  const link = attach(t, {
    receive() {
      link.far.close({ kind: 'done' })
      throw Error('session error')
    },
  })
  await link.ready
  assert.equal(await link.deliver('AA=='), false)
  assert.equal(globalThis.__rutisWebKitReceive, undefined)
  assert.equal(link.ends, 0)
  const next = attach(t)
  await next.ready
  await assert.rejects(next.far.send(Uint8Array.of(1)), /native error/)
  assert.equal(globalThis.__rutisWebKitReceive, undefined)
  assert.equal(next.ends, 1)
})
