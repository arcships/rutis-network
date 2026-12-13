type MaybePromise<T> = T | Promise<T>
type Close = { kind: 'done' | 'replaced' } | { kind: 'rejected'; reason: string }

export interface WebKitSessions {
  open(far: { send(data: Uint8Array): Promise<void>; close(reason: Close): void }): MaybePromise<{
    receive(data: Uint8Array): MaybePromise<void>
    end(reason: Close): MaybePromise<void>
  }>
}

type Frame = { kind: 'open' | 'close'; id: string } | { kind: 'data'; id: string; data: string }
interface Page {
  webkit?: { messageHandlers?: { rutis?: { postMessage(frame: Frame): Promise<unknown> } } }
  __rutisWebKitReceive?: (frame: unknown) => Promise<boolean>
}

const maxBytes = 16 << 20
function encode(bytes: Uint8Array) {
  if (!bytes.byteLength || bytes.byteLength > maxBytes) throw Error('invalid WebKit frame size')
  // Only the final chunk can have padding. Keep each argument list small.
  const step = 3 * 8192
  let data = ''
  for (let i = 0; i < bytes.length; i += step) {
    data += btoa(String.fromCharCode(...bytes.subarray(i, i + step)))
  }
  return data
}

function decode(data: unknown) {
  if (
    typeof data !== 'string' ||
    !data.length ||
    data.length % 4 ||
    data.length > 4 * Math.ceil(maxBytes / 3)
  ) {
    throw Error('invalid WebKit frame')
  }
  const binary = atob(data)
  if (binary.length > maxBytes || btoa(binary) !== data) throw Error('invalid WebKit frame')
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < bytes.length; i++) bytes[i] = binary.charCodeAt(i)
  return bytes
}

export function attachWebKit(sessions: WebKitSessions) {
  const page = globalThis as Page
  const handler = page.webkit?.messageHandlers?.rutis
  if (!handler) throw Error('WebKit rutis message handler unavailable')
  if (page.__rutisWebKitReceive) throw Error('WebKit link already attached')
  const post = handler.postMessage.bind(handler)
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (n) =>
    n.toString(16).padStart(2, '0'),
  ).join('')
  const controller = new AbortController()
  const { signal } = controller
  let near: Awaited<ReturnType<WebKitSessions['open']>> | undefined
  let sending = false
  let receiving = false
  let endSession = false
  let cleanup = Promise.resolve()

  // A navigation must also settle a send or receive whose peer never replies.
  // Remove each listener as soon as the corresponding operation completes.
  async function whileOpen<T>(operation: () => MaybePromise<T>) {
    if (signal.aborted) throw Error('WebKit link closed')
    let onAbort!: () => void
    try {
      return await new Promise<T>((resolve, reject) => {
        onAbort = () => reject(Error('WebKit link closed'))
        signal.addEventListener('abort', onAbort, { once: true })
        // The operation can synchronously close the link and then throw.
        Promise.resolve(operation()).then(resolve, reject)
      })
    } finally {
      signal.removeEventListener('abort', onAbort)
    }
  }

  function finish(notifyHost: boolean, notifySession: boolean) {
    if (signal.aborted) return
    endSession = notifySession
    controller.abort()
    if (page.__rutisWebKitReceive === receive) delete page.__rutisWebKitReceive
    globalThis.removeEventListener('pagehide', onHide)
    if (notifyHost) {
      // Teardown is best effort once the document has gone away.
      void Promise.resolve()
        .then(() => post({ kind: 'close', id }))
        .catch(() => {})
    }
    if (near && notifySession) cleanup = Promise.resolve().then(() => near!.end({ kind: 'done' }))
    cleanup.catch(() => {})
  }
  function onHide() {
    finish(true, true)
  }

  async function receive(frame: unknown) {
    if (signal.aborted || !frame || typeof frame !== 'object' || !('id' in frame) || frame.id !== id)
      return false
    const count = Object.keys(frame).length
    if (count === 2 && 'kind' in frame && frame.kind === 'close') {
      finish(false, true)
      return true
    }
    if (receiving || count !== 3 || !('kind' in frame) || frame.kind !== 'data' || !('data' in frame)) {
      finish(true, true)
      return false
    }
    receiving = true
    try {
      const data = decode(frame.data)
      // Native Hello can arrive before the script receives its open reply.
      await ready
      await whileOpen(() => near!.receive(data))
      return true
    } catch {
      finish(true, true)
      return false
    } finally {
      receiving = false
    }
  }

  async function send(bytes: Uint8Array) {
    if (sending) {
      finish(true, true)
      throw Error('concurrent WebKit send')
    }
    sending = true
    try {
      const accepted = await whileOpen(() => post({ kind: 'data', id, data: encode(bytes) }))
      if (accepted !== true) throw Error('WebKit frame refused')
    } catch (error) {
      finish(true, true)
      throw error
    } finally {
      sending = false
    }
  }

  Object.defineProperty(receive, 'id', { value: id })
  page.__rutisWebKitReceive = receive
  globalThis.addEventListener('pagehide', onHide)
  const ready = whileOpen(async () => {
    await Promise.resolve()
    if (signal.aborted) return
    if ((await post({ kind: 'open', id })) !== true) throw Error('WebKit admission refused')
    if (signal.aborted) return
    near = await sessions.open({ send, close: () => finish(true, false) })
    if (signal.aborted && endSession) await near.end({ kind: 'done' })
  })
  ready.catch(() => finish(true, true))

  return {
    id,
    ready,
    close() {
      finish(true, true)
      return cleanup
    },
  }
}
