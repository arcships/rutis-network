type MaybePromise<T> = T | Promise<T>
type Close = { kind: 'done' | 'replaced' } | { kind: 'rejected'; reason: string }

export interface PortSessions {
  open(far: { send(data: Uint8Array): Promise<void>; close(reason: Close): void }): MaybePromise<{
    receive(data: Uint8Array): MaybePromise<void>
    end(reason: Close): MaybePromise<void>
  }>
}

// Structural subset of Electron.MessagePortMain. Browser consumers do not
// need Electron (or Node's EventEmitter types) installed.
interface MessagePortMain {
  on(event: 'message', listener: (event: { data: unknown }) => void): void
  on(event: 'close', listener: () => void): void
  off(event: 'message', listener: (event: { data: unknown }) => void): void
  off(event: 'close', listener: () => void): void
  start(): void
  postMessage(value: ArrayBuffer | string): void
  close(): void
}

const limit = 16 << 20
const ack = 'rutis-port/1:ack'
const end = 'rutis-port/1:close'

// The intrinsic getter accepts ArrayBuffers from another window and rejects
// other structured-clone values, including SharedArrayBuffer and typed views.
const bufferLength = Object.getOwnPropertyDescriptor(ArrayBuffer.prototype, 'byteLength')!.get!
function isMessageBuffer(value: unknown): value is ArrayBuffer {
  try {
    return bufferLength.call(value) <= limit
  } catch {
    return false
  }
}

// The host transfers a fresh port to each admitted document or worker.
export function attachMessagePort(port: MessagePort | MessagePortMain, sessions: PortSessions) {
  const canceled = Promise.withResolvers<never>()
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
    if ('removeEventListener' in port) {
      port.removeEventListener('message', onMessage)
      port.removeEventListener('messageerror', onError)
      port.removeEventListener('close', onClose)
    } else {
      port.off('message', onMessage)
      port.off('close', onClose)
    }
    if (notifyPeer) {
      try {
        port.postMessage(end)
      } catch {
        /* The peer may already have closed. */
      }
    }
    port.close()
    const error = Error('port closed')
    canceled.reject(error)
    pending?.reject(error)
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
  async function onMessage(event: { data: unknown }) {
    if (closed) return
    const value: unknown = event.data
    if (value === end) return onClose()
    if (value === ack && pending) {
      pending.resolve()
      pending = undefined
      return
    }
    if (receiving || !isMessageBuffer(value)) return onError()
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

  const opening = Promise.resolve().then(async () => {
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
          // Electron's main process cannot deserialize a transferred ArrayBuffer.
          // Structured clone snapshots the bytes without detaching the sender.
          const { buffer } = data
          port.postMessage(
            isMessageBuffer(buffer) && buffer.byteLength === data.byteLength
              ? buffer
              : Uint8Array.from(data).buffer,
          )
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
  // Navigation can finish while the host is still opening the old session.
  // The opening task retains ownership of any late near.end above.
  const ready = Promise.race([opening, canceled.promise])
  ready.catch(onError)
  if ('addEventListener' in port) {
    port.addEventListener('message', onMessage)
    port.addEventListener('messageerror', onError)
    port.addEventListener('close', onClose)
  } else {
    port.on('message', onMessage)
    port.on('close', onClose)
  }
  port.start()

  return {
    ready,
    close() {
      finish(true, true)
      return cleanup
    },
  }
}
