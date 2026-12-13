import { createHash, randomBytes, X509Certificate } from 'node:crypto'
import { readFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { exec } from './hosts.mjs'

export async function issuer(env) {
  const { cert } = env.identity
  const pin = {
    algorithm: 'sha256-spki',
    hex: createHash('sha256')
      .update(new X509Certificate(await readFile(cert)).publicKey.export({ format: 'der', type: 'spki' }))
      .digest('hex'),
  }
  const ca = join(env.dir, 'issuer.pem'),
    caKey = join(env.dir, 'issuer.key')
  await exec('openssl', [
    'req',
    '-x509',
    '-newkey',
    'rsa:2048',
    '-nodes',
    '-days',
    '1',
    '-subj',
    '/CN=issuer',
    '-addext',
    'basicConstraints=critical,CA:TRUE',
    '-addext',
    'keyUsage=critical,keyCertSign',
    '-keyout',
    caKey,
    '-out',
    ca,
  ])
  return { pin, ca, caKey }
}

export async function grantFiles(env, id, mode) {
  const proof = randomBytes(32),
    proofFile = join(env.dir, id + mode + '.proof'),
    stem = createHash('sha256').update(proof).digest('hex')
  await writeFile(proofFile, proof, { mode: 0o600 })
  await writeFile(
    join(env.dir, stem + '.json'),
    JSON.stringify({
      id,
      audience: 'office',
      operation: mode,
      expiresAt: new Date(Date.now() + 3600000),
    }),
  )
  return { proofFile, spent: join(env.dir, stem + '.spent') }
}
