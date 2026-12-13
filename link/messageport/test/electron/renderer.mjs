import { mount } from '/peer.mjs'

function receive(event) {
  if (event.source !== window || event.origin !== location.origin) return
  if (event.data?.type !== 'rutis-port' || event.ports.length !== 1) return
  window.removeEventListener('message', receive)
  const { link } = mount(event.data.id, event.ports[0])
  window.addEventListener('pagehide', () => void link.close(), { once: true })
}
window.addEventListener('message', receive)
