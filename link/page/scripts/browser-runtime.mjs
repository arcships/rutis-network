import { createRequire } from 'node:module'
import { dirname, join, normalize, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

// Each bundle uses its own locked dependencies, including a standalone
// WebRTC build when the page package has no node_modules directory.
export function browserConfig(configUrl) {
  const require = createRequire(configUrl)
  const manifest = require.resolve('@arcships/rutis-runtime/package.json')
  const runtime = dirname(manifest)
  const { name, version } = require(manifest)
  // The browser binding aliases the protocol-5 session and codec sources;
  // 0.26.0 keeps the same files. Review the alias when a release changes them.
  if (!['0.23.0', '0.26.0'].includes(version))
    throw Error('Review the browser binding for this rutis release')

  const aliases = {
    'rutis-session-v5': join(runtime, 'src/session.mjs'),
    'rutis-codec-v5': join(runtime, 'src/codec.mjs'),
    'node:async_hooks': fileURLToPath(new URL('../src/scope.ts', import.meta.url)),
  }

  // The pinned session reads its manifest once. The error formatter also
  // references Node path helpers. Apply these bindings only inside that runtime.
  const shims = new Map([
    ['node:fs', 'export const readFileSync = () => ' + JSON.stringify(JSON.stringify({ name, version }))],
    ['node:url', 'export const fileURLToPath = url => new URL(url).pathname'],
    ['node:path', 'export const isAbsolute = p => p.startsWith("/"); export const relative = (_, p) => p'],
  ])
  const prefix = '\0rutis-browser:'
  const browserRuntime = {
    name: 'rutis-browser-runtime',
    enforce: 'pre',
    resolveId(id, importer) {
      if (!importer || !normalize(importer).startsWith(runtime + sep)) return
      if (shims.has(id)) return prefix + id
    },
    load(id) {
      if (id.startsWith(prefix)) return shims.get(id.slice(prefix.length))
    },
  }

  return {
    platform: 'browser',
    target: 'es2022',
    format: 'esm',
    fixedExtension: true,
    dts: true,
    alias: aliases,
    plugins: [browserRuntime],
    deps: { onlyBundle: ['@arcships/rutis-runtime', 'buffer', 'base64-js', 'ieee754'], onlyImport: [] },
    inputOptions: {
      transform: {
        inject: { Buffer: [require.resolve('buffer/'), 'Buffer'] },
      },
    },
  }
}
