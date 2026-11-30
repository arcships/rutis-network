import test from 'node:test'
import assert from 'node:assert/strict'
import { prepareLinkConfig } from './prepare-link-config.mjs'

test('separate consumers retain their own dependencies across expansion and reload', () => {
  const input = {
    rows: [
      {
        id: 'local',
        group: true,
        config: [
          { id: 'first', name: 'go:link-webrtc', inject: ['audit'], config: { signalingService: 'a' } },
          { id: 'second', name: 'go:link-webrtc', config: { signalingService: 'b' } },
          { id: 'provider', name: 'provider', config: { name: 'a' } },
        ],
      },
    ],
  }
  assert.throws(
    () => prepareLinkConfig(input, true),
    (err) =>
      /first: signalingService.*"a"/.test(err.message) && /second: signalingService.*"b"/.test(err.message),
  )
  const result = prepareLinkConfig(input)
  assert.deepEqual(
    result.rows[0].config.map((row) => row.inject),
    [['audit', 'a'], ['b'], undefined],
  )
  assert.deepEqual(prepareLinkConfig(result, true), result)
  assert.deepEqual(input.rows[0].config[0].inject, ['audit'])
})

test('managed SSH attaches each isolated signer once and leaves the transport independent', () => {
  const input = {
    rows: [
      {
        id: 'local',
        group: true,
        isolate: { ctrl: 'office', keys: 'local' },
        config: [
          {
            id: 'ssh',
            name: 'go:link-ssh-dial',
            inject: ['keys', 'audit'],
            config: {
              controlService: 'ctrl',
              profiles: { key: {}, backup: { signerService: 'keys' }, alternate: { signerService: 'keys' } },
            },
          },
        ],
      },
    ],
  }
  const prepared = prepareLinkConfig(input)
  const [transport, attachment] = prepared.rows[0].config
  assert.deepEqual(transport.inject, ['audit'])
  assert.deepEqual(attachment, {
    id: 'ssh-signer-keys',
    name: 'go:link-ssh-signer',
    inject: ['ctrl', 'keys'],
    isolate: { ctrl: 'office', keys: 'local' },
    config: { controlService: 'ctrl', signerService: 'keys' },
  })
  assert.deepEqual(prepareLinkConfig(prepared, true), prepared)
  input.rows[0].isolate.keys = true
  const privateGroup = prepareLinkConfig(input)
  assert.deepEqual(privateGroup.rows[0].config[1].isolate, { ctrl: 'office' })
  assert.deepEqual(prepareLinkConfig(privateGroup, true), privateGroup)
  input.rows[0].config[0].isolate = { keys: true }
  assert.throws(
    () => prepareLinkConfig(input),
    /ssh: profiles.backup.signerService requires shared isolate labels/,
  )
})
