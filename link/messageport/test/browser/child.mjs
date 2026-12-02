import { mount } from './peer.mjs'

// Dedicated Worker ports come from their creator. An embedded document also
// checks the sender's window and origin before accepting a transferred port.
globalThis.addEventListener(
  'message',
  (event) => {
    if (typeof window !== 'undefined' && (event.source !== parent || event.origin !== location.origin)) return
    if (event.ports.length === 1) mount(event.data, event.ports[0])
  },
  { once: false },
)
