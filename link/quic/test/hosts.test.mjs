import assert from 'node:assert/strict'
import { copyFile, mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath } from 'node:url'
import { exec, row, setup, startHost } from '../../tcp/node/test/fixtures/hosts.mjs'

async function waitForService(host, name, present) {
  const deadline = Date.now() + 10000
  while (Date.now() < deadline) {
    const { services } = JSON.parse((await host.rootCall('rutis/loader.status')).stdout)
    if (services.some((s) => s.name === name) === present) return
    await delay(50)
  }
  assert.fail(`expected ${name} present=${present}\n${host.output()}`)
}

test(
  'two rutis hosts exchange QUIC RPCs after late credentials and listener restart',
  { timeout: 90000 },
  async (t) => {
    const pluginDir = await mkdtemp(join(tmpdir(), 'quic-plugin-'))
    t.after(() => rm(pluginDir, { recursive: true, force: true }))
    const env = await setup(t, { pluginDir })
    await exec('go', ['build', '-o', join(pluginDir, 'link-quic'), './cmd/link-quic'], {
      cwd: fileURLToPath(new URL('../', import.meta.url)),
    })

    const isolate = { 'listener-identity': 'local' }
    const b = await startHost(env, 'b', [
      { ...row('identity', 'test/fixtures/tls-credentials.mjs', env.identity), isolate },
      {
        ...row('in', 'go:link-quic-listen', {
          address: '127.0.0.1:0',
          credentialService: 'listener-identity',
        }),
        inject: ['listener-identity'],
        isolate,
      },
      row('proof', 'test/fixtures/witness.mjs', { proof: 'b' }),
    ])
    const [, address] = await b.waitFor(/link-quic-listen listening (127\.0\.0\.1:\d+)/)
    const key = join(env.dir, 'late.key')
    const a = await startHost(env, 'a', [
      row('bad', 'go:link-quic-dial', { address, serverName: 'wrong.example', ...env.identity }),
      row('marker', 'test/fixtures/remote-marker.mjs'),
    ])
    t.after(() => {
      if (!t.passed) t.diagnostic(a.output() + '\n' + b.output())
    })

    // A wrong server name must never let either side see a remote service.
    await Promise.all([
      a.waitFor(/bad: running/),
      a.waitFor(/marker: running/),
      a.waitFor(/link-quic-dial .* certificate-rejected/),
    ])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
    await a.rootCall('rutis/loader.remove', ['bad'])
    await a.rootCall('rutis/loader.create', [
      row('out', 'go:link-quic-dial', { address, serverName: 'localhost', ...env.identity, key }),
    ])
    await a.waitFor(/link-quic-dial .* invalid-credentials/)
    await waitForService(b, 'routed-marker', false)
    await copyFile(env.identity.key, key)
    const marker = async (host) => JSON.parse((await host.rootCall('routed-marker.pid')).stdout)
    async function bothWays(value) {
      await a.call('b', value)
      await waitForService(b, 'routed-marker', true)
      assert.equal(await marker(b), await marker(a))
    }
    await bothWays(37)
    await b.rootCall('rutis/loader.remove', ['in'])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
    await b.rootCall('rutis/loader.create', [row('in', 'go:link-quic-listen', { address, ...env.identity })])
    await bothWays(38)
    await a.rootCall('rutis/loader.remove', ['out'])
    await Promise.all([waitForService(a, 'witness', false), waitForService(b, 'routed-marker', false)])
  },
)
