// Each adapter owns one instance. Only control is handed to the host.
export class LinkRow {
  #id = crypto.randomUUID()
  #sequence = 0
  #revision = 1
  #next = 0
  #live = new Map()
  #grants = new Map()
  #history = []
  #ended = false
  #observers = new Set()
  #emit(event) {
    this.#history.push({ ...event, sequence: ++this.#sequence })
    if (this.#history.length > 128) this.#history.shift()
    for (const notify of this.#observers) notify()
  }
  #read(cursor) {
    const gap =
      cursor?.instance !== this.#id ||
      !Number.isSafeInteger(cursor.sequence) ||
      cursor.sequence > this.#sequence ||
      cursor.sequence < (this.#history[0]?.sequence ?? 1) - 1
    return {
      cursor: { instance: this.#id, sequence: this.#sequence },
      revision: this.#revision,
      ended: this.#ended && !this.#live.size,
      gap,
      active: [...this.#live.values()].map((v) => ({ ...v.event })),
      events: gap ? [] : this.#history.filter((e) => e.sequence > cursor.sequence).map((e) => ({ ...e })),
    }
  }
  control = {
    waitEvents: async (cursor, signal) => {
      let batch = this.#read(cursor)
      if (batch.ended || batch.gap || batch.cursor.sequence !== cursor.sequence) return batch
      await new Promise((resolve, reject) => {
        const clear = () => {
          this.#observers.delete(notify)
          signal?.removeEventListener('abort', abort)
        }
        const notify = () => {
          clear()
          resolve()
        }
        const abort = () => {
          clear()
          reject(signal.reason)
        }
        this.#observers.add(notify)
        signal?.addEventListener('abort', abort, { once: true })
        if (signal?.aborted) abort()
      })
      return this.#read(cursor)
    },
    close: async (instance, id) => {
      if (instance !== this.#id) throw Error('stale-instance')
      const v = this.#live.get(id)
      if (v) {
        v.controller.abort(Error('closed'))
        await v.done
      }
    },
    setGrant: async (instance, grant, revision, allow) => {
      if (this.#ended || !grant || instance !== this.#id || revision !== this.#revision)
        throw Error('revision-conflict')
      const next = ++this.#revision
      this.#grants.set(grant, { revision: next, allow })
      const waits = []
      if (!allow)
        for (const v of this.#live.values()) {
          if (v.event.grant === grant) {
            v.controller.abort(Error('revoked'))
            waits.push(v.done)
          }
        }
      this.#emit({ stage: 'policy', grant, reason: allow ? 'authorized' : 'revoked' })
      await Promise.all(waits)
      return next
    },
    revoke: (instance, grant, revision) => this.control.setGrant(instance, grant, revision, false),
  }
  begin(parent, grant) {
    if (this.#ended) throw Error('ended')
    const controller = new AbortController(),
      id = String(++this.#next)
    const signal = AbortSignal.any([parent, controller.signal])
    const { promise, resolve } = Promise.withResolvers()
    const v = { controller, done: promise, event: { connection: id, grant, stage: 'attempt' } }
    this.#live.set(id, v)
    this.#emit(v.event)
    if (grant && this.#grants.get(grant)?.allow === false) controller.abort(Error('revoked'))
    return {
      signal,
      attached: () => {
        if (!signal.aborted) {
          v.event.stage = 'attached'
          this.#emit(v.event)
        }
      },
      finish: (reason = 'closed') => {
        if (!this.#live.delete(id)) return
        if (signal.aborted) reason = controller.signal.reason?.message ?? 'stopped'
        this.#emit({ ...v.event, stage: 'ended', reason })
        resolve()
      },
    }
  }
  async end() {
    this.#ended = true
    const waits = []
    for (const v of this.#live.values()) {
      v.controller.abort(Error('stopped'))
      waits.push(v.done)
    }
    this.#emit({ stage: 'unload' })
    await Promise.all(waits)
  }
}
