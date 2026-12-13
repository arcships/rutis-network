import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { exec, setup } from '../../link/tcp/node/test/fixtures/hosts.mjs'

// Archive tests must load the supplied executable, even if the checkout
// contains newer sources. Direct test runs build a temporary plugin.
export async function protocolHost(t, name) {
  const installed = process.env.RUTIS_PROTOCOL_PLUGIN_DIR
  if (installed) return setup(t, { pluginDir: resolve(installed) })
  const pluginDir = await mkdtemp(join(tmpdir(), 'device-'))
  t.after(() => rm(pluginDir, { recursive: true, force: true }))
  const binary = 'protocol-' + name
  await exec('go', ['build', '-mod=readonly', '-o', join(pluginDir, binary), './cmd/' + binary], {
    cwd: new URL('../' + name + '/', import.meta.url),
  })
  return setup(t, { pluginDir })
}
