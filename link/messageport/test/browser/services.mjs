export function provideServices(endpoint, id) {
  endpoint.provide(id, {
    echo: (value) => id + '/' + value,
    roundTrip: (peer, value) => endpoint.call(peer, 'echo', value),
    knows: (name) => endpoint.remoteServices().includes(name),
  })
}
