import { defineConfig } from 'tsdown'
import { browserConfig } from './scripts/browser-runtime.mjs'

export default defineConfig({
  ...browserConfig(import.meta.url),
  entry: { page: 'src/index.mts' },
})
