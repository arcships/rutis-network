// A single admitted connection for the reference example. A reconnecting adapter
// calls openTcp with a fresh socket after each successful admission.
import { definePlugin } from '@arcships/rutis'
import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { connect } from 'node:tls'
import { checkPin, parsePin, type Pin } from './pin.ts'
import { connect as connectPlain, isIP, type Socket } from 'node:net'
import { openTcp, type Sessions } from './bridge.ts'

interface Config {
  port: number
  host?: string
  security?: { mode: 'plain' } | { mode: 'tls'; pin: Pin }
  ca?: string
  cert?: string
  key?: string
}

export default definePlugin<Config>({
  inject: ['rutis/sessions'],
  config: {
    type: 'object',
    required: ['port'],
    additionalProperties: false,
    oneOf: [
      { required: ['ca', 'cert', 'key'], properties: { security: false } },
      { required: ['security'], properties: { ca: false, cert: false, key: false } },
    ],
    properties: {
      port: { type: 'integer', minimum: 1, maximum: 65535 },
      host: { type: 'string', minLength: 1 },
      security: {
        oneOf: [
          {
            type: 'object',
            required: ['mode'],
            properties: { mode: { const: 'plain' } },
            additionalProperties: false,
          },
          {
            type: 'object',
            required: ['mode', 'pin'],
            properties: {
              mode: { const: 'tls' },
              pin: {
                type: 'object',
                required: ['algorithm', 'hex'],
                properties: {
                  algorithm: { enum: ['sha256-spki', 'dim-ed25519-sha256-160'] },
                  hex: { type: 'string', minLength: 1 },
                },
                additionalProperties: false,
              },
            },
            additionalProperties: false,
          },
        ],
      },
      ca: { type: 'string' },
      cert: { type: 'string' },
      key: { type: 'string' },
    },
  },
  async apply(ctx, config) {
    const host = config.host ?? '127.0.0.1'
    let socket: Socket
    let verify: (() => void) | undefined
    const policy = config.security
    if (policy !== undefined) {
      if (config.ca !== undefined || config.cert !== undefined || config.key !== undefined)
        throw Error('security excludes legacy TLS credentials')
      if (policy?.mode === 'plain' && Object.keys(policy).length === 1) {
        socket = connectPlain({ host, port: config.port, keepAlive: true })
      } else if (policy?.mode === 'tls' && Object.keys(policy).every((k) => k === 'mode' || k === 'pin')) {
        const expected = parsePin(policy.pin)
        // This mode authenticates the server by its out-of-band public key.
        // No application bytes or client credentials are sent before checkPin.
        const tls = connect({
          host,
          port: config.port,
          servername: isIP(host) ? undefined : host,
          minVersion: 'TLSv1.3',
          rejectUnauthorized: false,
        })
        socket = tls
        verify = () => checkPin(tls.getPeerX509Certificate(), expected)
      } else {
        throw Error('invalid TCP security policy')
      }
    } else {
      if (!config.ca || !config.cert || !config.key) throw Error('mTLS requires ca, cert and key')
      const [ca, cert, key] = await Promise.all(
        [config.ca, config.cert, config.key].map((path) => readFile(path)),
      )
      socket = connect({
        host,
        servername: config.host ? (isIP(host) ? undefined : host) : 'localhost',
        port: config.port,
        ca,
        cert,
        key,
        rejectUnauthorized: true,
      })
    }
    ctx.effect(() => {
      socket.destroy()
    })
    try {
      await once(socket, policy?.mode === 'plain' ? 'connect' : 'secureConnect', {
        signal: AbortSignal.any([ctx.signal, AbortSignal.timeout(10_000)]),
      })
      verify?.()
      ctx.signal.throwIfAborted()
      const link = await openTcp(socket, ctx.use<Sessions>('rutis/sessions'))
      link.done.catch((error: NodeJS.ErrnoException) => {
        if (!ctx.signal.aborted)
          console.error(`link/tcp ${host}:${config.port} ${error.code ?? 'connection-failed'}`)
      })
    } catch (error) {
      socket.destroy()
      throw error
    }
  },
})
