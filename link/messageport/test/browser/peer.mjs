import { createPageEndpoint } from '/endpoint.mjs'
import { attachMessagePort } from '/port.mjs'

export function mount(id, port, options) {
  const endpoint = createPageEndpoint(id, options)
  endpoint.provide(id, {
    echo: (value) => id + '/' + value,
    roundTrip: (peer, value) => endpoint.call(peer, 'echo', value),
    knows: (name) => endpoint.remoteServices().includes(name),
  })
  const counts = { received: 0, ended: 0 }
  const link = attachMessagePort(port, {
    open(far) {
      const near = endpoint.sessions.open(far)
      return {
        receive(data) {
          counts.received++
          return near.receive(data)
        },
        end(reason) {
          counts.ended++
          return near.end(reason)
        },
      }
    },
  })
  return { endpoint, link, counts }
}
