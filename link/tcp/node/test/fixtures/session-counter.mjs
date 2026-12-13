import { appendFileSync } from 'node:fs'
import { definePlugin } from '@arcships/rutis'

// Only the wire row sees the counted service. Forward to the host's real
// sessions through a separate local row outside that isolation scope.
export default definePlugin({
  apply(ctx, { file, receiver }) {
    if (!file) {
      const sessions = ctx.use('rutis/sessions')
      ctx.provide('real-sessions', { open: (far) => sessions.open(far) })
      return
    }
    const sessions = ctx.use('real-sessions')
    ctx.provide('rutis/sessions', {
      open(far) {
        appendFileSync(file, '1')
        return sessions.open(far)
      },
    })
    if (receiver) {
      // Keep the Node dial history readable even when row activation fails.
      const history = Promise.withResolvers()
      ctx.provide(receiver, {
        attach: history.resolve,
        waitEvents: async (cursor) => (await history.promise).waitEvents(cursor),
      })
    }
  },
})
