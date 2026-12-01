import test from 'node:test'
import assert from 'node:assert/strict'
import { join } from 'node:path'
import { exec, project, row, setup, startHost } from './fixtures/hosts.mjs'

test('Go and Node expose matching TLS bindings per connection to a separate host runtime', async (t) => {
  const env = await setup(t)
  await exec('go', ['build', '-o', join(env.goDir, 'binding'), './test/fixtures/binding'], {
    cwd: join(project, '..'),
  })
  const isolate = { 'rutis/sessions': 'witness' }
  const witness = { ...row('witness', 'go:binding-witness', {}), isolate }
  const link = (name, port, extra = {}) => ({
    ...row('wire', name, { ...env.identity, port, ...extra }),
    isolate,
  })
  const listen = (port) => [witness, link('go:link-tcp-listen', port)]
  const server = await startHost(env, 'listen', listen(0))
  const listening = /link\/tcp listening 127\.0\.0\.1:(\d+)/
  const port = Number((await server.waitFor(listening))[1])
  const [go, node] = await Promise.all([
    startHost(env, 'go-client', [witness, link('go:link-tcp-dial', port, { reconnect: true })]),
    startHost(env, 'node-client', [witness, link('../dial.ts', port)]),
  ])
  const matched = /matched binding ([\da-f]{64})/
  const [[, first], [, second]] = await Promise.all([go.waitFor(matched), node.waitFor(matched)])
  assert.notEqual(first, second)
  await server.waitFor(new RegExp('matched binding ' + first))
  await server.waitFor(new RegExp('matched binding ' + second))

  // Drop both sockets, then let the same Go row reconnect with the same credentials.
  const offset = go.output().length
  await server.reload([witness])
  await go.waitFor(/retry in 500ms/, offset)
  await server.reload(listen(port))
  const [, next] = await go.waitFor(matched, offset)
  assert.ok(next !== first && next !== second)
  await server.waitFor(new RegExp('matched binding ' + next))
})
