import { copyFile, mkdir } from 'node:fs/promises'
import { defineConfig } from 'tsdown'
import { browserConfig } from '../../page/scripts/browser-runtime.mjs'

export default defineConfig({
  entry: { 'link-webrtc': 'src/browser/index.mts' },
  tsconfig: 'tsconfig.browser.json',
  ...browserConfig(import.meta.url),
  async onSuccess() {
    const example = new URL('../dist/', import.meta.url)
    await mkdir(example, { recursive: true })
    await copyFile(new URL('dist/link-webrtc.mjs', import.meta.url), new URL('link-webrtc.mjs', example))
  },
})
