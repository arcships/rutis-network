// The host fixture reads test identities and supplies their PEM bytes across runtimes.
import { readFile } from 'node:fs/promises'
import { definePlugin } from '@arcships/rutis'

export default definePlugin({
  provides: { 'listener-identity': { acquire: 'async' } },
  apply(ctx, paths) {
    ctx.provide('listener-identity', {
      async acquire(role) {
        if (role !== 'listen') throw Error('expected listener credentials request')
        const material = {}
        for (const [field, file] of Object.entries(paths)) material[field] = await readFile(file)
        return material
      },
    })
  },
})
