// Use the same Node SDK as the host fixture without a second npm project.
import { createRequire } from 'node:module'
const { definePlugin } = createRequire(new URL('../../../tcp/node/package.json', import.meta.url))(
  '@arcships/rutis',
)

export default definePlugin({
  async apply(ctx, { name, pair }) {
    if (pair) {
      // Only this short-lived row depends on a remote service. The local
      // holders keep the original functions even after that service leaves.
      const local = ctx.use(name)
      const remote = ctx.use('office')
      local.exchange('office', await remote.exchange(name, local.receive))
      console.log('paired callbacks', name)
      return
    }
    const held = new Map()
    const received = []
    function receive(value) {
      received.push(value)
      return [name, value]
    }
    ctx.provide(name, {
      receive,
      exchange(peer, callback) {
        if (held.has(peer)) throw Error('attempted to replace a captured handle')
        held.set(peer, callback)
        return receive
      },
      async send(peer, value) {
        const callback = held.get(peer)
        if (!callback) throw Error('missing captured handle')
        try {
          return await callback(value)
        } catch (error) {
          return { rejected: true, code: error.code ?? error.name }
        }
      },
      received: () => received,
    })
  },
})
