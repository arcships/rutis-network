import { createPageEndpoint } from '/endpoint.mjs'
import { attachMessagePort } from '/port.mjs'

export function mount(id, port) {
  const endpoint = createPageEndpoint(id)
  endpoint.provide(id, {
    echo: (value) => id + '/' + value,
    roundTrip: (peer, value) => endpoint.call(peer, 'echo', value),
    knows: (name) => endpoint.remoteServices().includes(name),
  })
  const link = attachMessagePort(port, endpoint.sessions)
  return { endpoint, link }
}
