type MaybePromise<T> = T | Promise<T>
type Close = { kind: 'done' | 'replaced' } | { kind: 'rejected'; reason: string }

export interface PortSessions {
  open(far: { send(data: Uint8Array): Promise<void>; close(reason: Close): void }): MaybePromise<{
    receive(data: Uint8Array): MaybePromise<void>
    end(reason: Close): MaybePromise<void>
  }>
}

const limit = 16 << 20
const ack = 'rutis-port/1:ack'
const end = 'rutis-port/1:close'

// The host transfers a fresh port to each admitted document or worker.
export function attachMessagePort(port: MessagePort, sessions: PortSessions) {
  let closed = false
  let receiving = false
  let pending: PromiseWithResolvers<void> | undefined
  let near: Awaited<ReturnType<PortSessions['open']>> | undefined
  let cleanup: Promise<void> = Promise.resolve()
  let notifySession = true

  function finish(notifyPeer: boolean, notifyNear: boolean) {
    if (closed) return
    closed = true
    notifySession = notifyNear
    port.removeEventListener('message', onMessage)
    port.removeEventListener('messageerror', onError)
    port.removeEventListener('close', onClose)
    if (notifyPeer) {
      try {
        port.postMessage(end)
      } catch {
        /* The peer may already have closed. */
      }
    }
    port.close()
    pending?.reject(Error('port closed'))
    pending = undefined
    if (near && notifyNear) cleanup = Promise.resolve().then(() => near!.end({ kind: 'done' }))
    cleanup.catch(() => {})
  }

  function onError() {
    finish(true, true)
  }
  function onClose() {
    finish(false, true)
  }
  async function onMessage(event: MessageEvent) {
    if (closed) return
    const value: unknown = event.data
    if (value === end) return onClose()
    if (value === ack && pending) {
      pending.resolve()
      pending = undefined
      return
    }
    if (!(value instanceof ArrayBuffer) || value.byteLength > limit || receiving) return onError()
    receiving = true
    try {
      await ready
      if (closed) return
      await near!.receive(new Uint8Array(value))
      if (!closed) port.postMessage(ack)
    } catch {
      onError()
    } finally {
      receiving = false
    }
  }

  const ready = Promise.resolve().then(async () => {
    if (closed) return
    near = await sessions.open({
      async send(data) {
        if (closed) throw Error('port closed')
        if (data.byteLength > limit || pending) {
          onError()
          throw Error('message too large or concurrent send')
        }
        const receipt = Promise.withResolvers<void>()
        pending = receipt
        try {
          const buffer = Uint8Array.from(data).buffer
          port.postMessage(buffer, [buffer])
        } catch {
          onError()
        }
        await receipt.promise
      },
      close() {
        finish(true, false)
      },
    })
    if (closed && notifySession) await near.end({ kind: 'done' })
  })
  ready.catch(onError)
  port.addEventListener('message', onMessage)
  port.addEventListener('messageerror', onError)
  port.addEventListener('close', onClose)
  port.start()

  return {
    ready,
    async close() {
      finish(true, true)
      await ready
      await cleanup
    },
  }
}
