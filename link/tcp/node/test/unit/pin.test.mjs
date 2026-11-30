import { test } from 'vitest'
import assert from 'node:assert/strict'
import { createPublicKey } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { checkPin, parsePin } from '../../src/pin.ts'

test('pin modes use the shared public-key encodings', async () => {
  const { pins } = JSON.parse(
    await readFile(
      new URL('../../../../../docs/design/vectors/tcp-admission-v1.json', import.meta.url),
      'utf8',
    ),
  )
  const cert = {
    publicKey: createPublicKey({ format: 'der', type: 'spki', key: Buffer.from(pins.spkiDerHex, 'hex') }),
    validFromDate: new Date(0),
    validToDate: new Date(2000),
  }
  for (const [algorithm, hex] of [
    ['sha256-spki', pins.sha256SpkiHex],
    ['dim-ed25519-sha256-160', pins.dimSha256First20Hex],
  ]) {
    const pin = parsePin({ algorithm, hex })
    checkPin(cert, pin, 1000)
    assert.throws(() => checkPin({ ...cert, keyUsage: ['1.3.6.1.5.5.7.3.2'] }, pin, 1000), {
      code: 'invalid-credentials',
    })
    assert.throws(() => checkPin(cert, pin, 3000), { code: 'invalid-credentials' })
    assert.throws(() => parsePin({ algorithm, hex: '0' }), { code: 'no-trust-anchor' })
  }
})
