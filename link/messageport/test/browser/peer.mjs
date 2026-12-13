import { createPageEndpoint } from '/endpoint.mjs'
import { attachMessagePort } from '/port.mjs'
import { provideServices } from './services.mjs'

export function mount(id, port, options) {
  const endpoint = createPageEndpoint(id, options)
  provideServices(endpoint, id)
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
