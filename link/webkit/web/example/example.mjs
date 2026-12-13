import { createPageEndpoint } from './page.mjs'
import { attachWebKit } from './webkit.js'
import { provideServices } from './services.mjs'

const endpoint = createPageEndpoint('page', { servicesOnly: true })
provideServices(endpoint, 'page')
const updates = []
endpoint.provide('updates', {
  publish(value) {
    updates.push(value)
    return true
  },
})

// The test can pause one receive to observe backpressure at the Swift sender.
let gate,
  release,
  waiting = false
function resume() {
  release?.()
  release = gate = undefined
}
const link = attachWebKit({
  open(far) {
    const near = endpoint.sessions.open(far)
    return {
      async receive(data) {
        if (gate) {
          waiting = true
          await gate
          waiting = false
        }
        near.receive(data)
      },
      end(reason) {
        resume()
        near.end(reason)
      },
    }
  },
})

globalThis.demo = {
  endpoint,
  link,
  updates,
  close: link.close,
  ready: link.ready,
  pause() {
    gate ??= new Promise((resolve) => {
      release = resolve
    })
  },
  resume,
  get waiting() {
    return waiting
  },
}
