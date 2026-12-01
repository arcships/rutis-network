import { once } from 'node:events'
import { randomBytes, createPrivateKey, createPublicKey, X509Certificate } from 'node:crypto'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { open, link, mkdtemp, writeFile, rm } from 'node:fs/promises'
import { join, dirname } from 'node:path'
import type { TLSSocket } from 'node:tls'
import { AdmissionError } from './errors.ts'

const exec = promisify(execFile)
export const alpn = 'rutis-admit/1'
export type Admission =
  | { mode: 'open' }
  | { mode: 'invite'; proofFile: string }
  | { mode: 'enroll'; proofFile: string; issuerCert: string; enrollmentKey: string; certificateOut: string }
const pathField = { type: 'string', minLength: 1 }
export const admissionSchema = {
  oneOf: ['open', 'invite', 'enroll'].map((mode) => {
    const files =
      mode === 'open'
        ? []
        : mode === 'invite'
          ? ['proofFile']
          : ['proofFile', 'issuerCert', 'enrollmentKey', 'certificateOut']
    return {
      type: 'object',
      additionalProperties: false,
      required: ['mode', ...files],
      properties: { mode: { const: mode }, ...Object.fromEntries(files.map((k) => [k, pathField])) },
    }
  }),
}

async function boundedFile(path: string, limit: number) {
  const f = await open(path, 'r')
  try {
    const b = Buffer.alloc(limit + 1)
    let n = 0
    while (n < b.length) {
      const { bytesRead } = await f.read(b, n, b.length - n, null)
      if (!bytesRead) break
      n += bytesRead
    }
    if (!n || n > limit) throw new AdmissionError('invalid-credentials')
    return b.subarray(0, n)
  } finally {
    await f.close()
  }
}
async function exact(socket: TLSSocket, n: number, signal: AbortSignal) {
  const result = Buffer.allocUnsafe(n)
  let offset = 0
  while (offset < n) {
    signal.throwIfAborted()
    const len = Math.min(n - offset, socket.readableLength)
    if (len) {
      const b = socket.read(len) as Buffer
      b.copy(result, offset)
      offset += b.length
      continue
    }
    if (socket.readableEnded || socket.destroyed) throw new AdmissionError('truncated-admission')
    await once(socket, 'readable', { signal })
  }
  return result
}
export async function admit(socket: TLSSocket, policy: Admission, signal: AbortSignal) {
  if (socket.alpnProtocol !== alpn) throw new AdmissionError('incompatible-admission')
  let tag = 1,
    body: Buffer = Buffer.alloc(0)
  if (policy.mode !== 'open') {
    tag = 2
    body = await boundedFile(policy.proofFile, 4096)
  }
  if (policy.mode === 'enroll') {
    tag = 3
    const { stdout } = await exec(
      'openssl',
      ['req', '-new', '-key', policy.enrollmentKey, '-passin', 'pass:', '-subj', '/', '-outform', 'DER'],
      { encoding: 'buffer', maxBuffer: 65536, signal },
    ).catch(() => {
      throw new AdmissionError('invalid-enrollment-key')
    })
    const prefix = randomBytes(18)
    prefix.writeUInt16BE(body.length, 16)
    body = Buffer.concat([prefix, body, stdout])
  }
  if (body.length > 65535) throw new AdmissionError('admission-malformed')
  const h = Buffer.alloc(5)
  h.writeUInt32BE(body.length + 1)
  h[4] = tag
  signal.throwIfAborted()
  socket.write(Buffer.concat([h, body]))
  const size = (await exact(socket, 4, signal)).readUInt32BE()
  if (size < 1 || size > 65536) throw new AdmissionError('admission-malformed')
  const reply = await exact(socket, size, signal)
  if (reply[0] === 255) {
    if (size !== 2 || reply[1] < 1 || reply[1] > 5) throw new AdmissionError('admission-malformed')
    throw new AdmissionError(
      [
        '',
        'admission-denied',
        'busy',
        'admission-unavailable',
        'admission-malformed',
        'incompatible-admission',
      ][reply[1]],
    )
  }
  if (policy.mode !== 'enroll') {
    if (reply.length !== 1 || reply[0] !== 129) throw new AdmissionError('admission-malformed')
    return
  }
  if (reply[0] !== 130) throw new AdmissionError('admission-malformed')
  const chain: X509Certificate[] = []
  for (let i = 1; i < reply.length;) {
    if (i + 3 > size || chain.length === 8) throw new AdmissionError('admission-malformed')
    const n = reply.readUIntBE(i, 3)
    i += 3
    if (!n || i + n > size) throw new AdmissionError('admission-malformed')
    const der = reply.subarray(i, i + n)
    const cert = new X509Certificate(der)
    if (!cert.raw.equals(der)) throw new AdmissionError('admission-malformed')
    chain.push(cert)
    i += n
  }
  const leaf = chain[0]
  const pub = createPublicKey(createPrivateKey(await boundedFile(policy.enrollmentKey, 65536)))
  if (!leaf || leaf.ca || !pub.equals(leaf.publicKey)) throw new AdmissionError('admission-denied')
  const tmp = await mkdtemp(join(dirname(policy.certificateOut), '.rutis-enroll-'))
  try {
    const out = join(tmp, 'chain'),
      leafPath = join(tmp, 'leaf'),
      inter = join(tmp, 'issuers')
    await writeFile(leafPath, leaf.toString())
    const args = ['verify', '-purpose', 'sslclient', '-trusted', policy.issuerCert]
    if (chain.length > 1) {
      await writeFile(
        inter,
        chain
          .slice(1)
          .map((c) => c.toString())
          .join('\n'),
      )
      args.push('-untrusted', inter)
    }
    await exec('openssl', [...args, leafPath], { signal }).catch(() => {
      throw new AdmissionError('admission-denied')
    })
    const f = await open(out, 'wx', 0o600)
    try {
      await f.writeFile(chain.map((c) => c.toString()).join('\n'))
      await f.sync()
    } finally {
      await f.close()
    }
    signal.throwIfAborted()
    await link(out, policy.certificateOut)
    if (process.platform === 'win32') {
      const output = await open(policy.certificateOut, 'r+')
      try {
        await output.sync()
      } finally {
        await output.close()
      }
      return
    }
    const dir = await open(dirname(policy.certificateOut), 'r')
    try {
      await dir.sync()
    } finally {
      await dir.close()
    }
  } finally {
    await rm(tmp, { recursive: true, force: true })
  }
}
