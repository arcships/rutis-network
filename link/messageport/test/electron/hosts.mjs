import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { copyFile } from 'node:fs/promises'
import { basename, join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { promisify } from 'node:util'
import electron from 'electron'
import { install } from '../install.mjs'

const exec = promisify(execFile)

test('isolated Electron renderers keep independent RPC sessions across reload and disposal', async (t) => {
  const { cwd } = await install(t)
  await exec(process.execPath, [
    fileURLToPath(import.meta.resolve('typescript/bin/tsc')),
    '--ignoreConfig',
    '--strict',
    '--noEmit',
    '--target',
    'ES2022',
    '--module',
    'NodeNext',
    fileURLToPath(new URL('consumer.ts', import.meta.url)),
  ])
  for (const name of [
    'main.mjs',
    'preload.cjs',
    'renderer.mjs',
    '../browser/peer.mjs',
    '../browser/services.mjs',
  ]) {
    await copyFile(new URL(name, import.meta.url), join(cwd, basename(name)))
  }
  const { stdout } = await exec(electron, ['main.mjs'], { cwd, timeout: 45000, killSignal: 'SIGKILL' })
  assert.match(stdout, /Electron .* passed/)
  t.diagnostic(stdout.trim())
})
