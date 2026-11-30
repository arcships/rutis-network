import { createHash, type X509Certificate } from 'node:crypto'

export interface Pin {
  algorithm: 'sha256-spki' | 'dim-ed25519-sha256-160'
  hex: string
}

function failure(code: string) {
  return Object.assign(new Error(code), { code })
}

export function parsePin(pin: Pin | undefined) {
  if (!pin || Object.keys(pin).some((k) => k !== 'algorithm' && k !== 'hex') || typeof pin.hex !== 'string')
    throw failure('no-trust-anchor')
  const size = pin.algorithm === 'sha256-spki' ? 32 : pin.algorithm === 'dim-ed25519-sha256-160' ? 20 : 0
  if (!size || pin.hex.length !== size * 2 || !/^[0-9a-f]+$/i.test(pin.hex)) throw failure('no-trust-anchor')
  return { algorithm: pin.algorithm, digest: Buffer.from(pin.hex, 'hex') }
}

export function checkPin(
  cert: X509Certificate | undefined,
  pin: ReturnType<typeof parsePin>,
  now = Date.now(),
) {
  if (!cert) throw failure('pin-mismatch')
  const usages = cert.keyUsage
  if (
    now < cert.validFromDate.getTime() ||
    now > cert.validToDate.getTime() ||
    (usages && !usages.includes('1.3.6.1.5.5.7.3.1') && !usages.includes('2.5.29.37.0'))
  )
    throw failure('invalid-credentials')
  let key: Buffer
  if (pin.algorithm === 'dim-ed25519-sha256-160') {
    const jwk = cert.publicKey.export({ format: 'jwk' })
    if (jwk.crv !== 'Ed25519' || !jwk.x) throw failure('pin-mismatch')
    key = Buffer.from(jwk.x, 'base64url')
  } else {
    key = cert.publicKey.export({ format: 'der', type: 'spki' })
  }
  const digest = createHash('sha256').update(key).digest()
  if (!pin.digest.equals(digest.subarray(0, pin.digest.length))) throw failure('pin-mismatch')
}
