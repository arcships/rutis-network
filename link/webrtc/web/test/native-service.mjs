import { definePlugin } from '@arcships/rutis'

export default definePlugin({
  provides: {
    sensor: { echo: 'async', callback: 'async', retain: 'async', invoke: 'async', received: 'async' },
  },
  apply(ctx) {
    const handles = new Map()
    const received = []
    ctx.provide('sensor', {
      echo(value) {
        received.push(value)
        return ['sensor', value]
      },
      callback: (fn, value) => fn(value),
      retain(name, fn) {
        if (handles.has(name)) throw Error('already retained')
        handles.set(name, fn)
        return true
      },
      async invoke(name, value) {
        const fn = handles.get(name)
        if (!fn) throw Error('missing handle')
        try {
          return await fn(value)
        } catch {
          return 'rejected'
        }
      },
      received: () => received,
    })
  },
})
