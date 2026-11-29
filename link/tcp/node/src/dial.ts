// A single admitted connection for the reference example. A reconnecting adapter
// calls openTcp with a fresh socket after each successful admission.
import { LinkRow, type RowControl } from '../../../lifecycle/js/row.mjs'
import { definePlugin } from '@arcships/rutis'
import { types } from 'node:util'
import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { connect, type TLSSocket } from 'node:tls'
import { admit, alpn, admissionSchema, type Admission } from './admission.ts'
import { checkPin, parsePin, type Pin } from './pin.ts'
import { connect as connectPlain, isIP, type Socket } from 'node:net'
import { openTcp, type Sessions } from './bridge.ts'

interface Config {
  credentialService?: string
  lifecycleReceiver?: string
  admission?: Admission
  port: number
  host?: string
  security?: { mode: 'plain' } | { mode: 'tls'; pin: Pin }
  ca?: string
  cert?: string
  key?: string
}

async function waitLocal<T>(work: Promise<T>, signal: AbortSignal) {
  signal.throwIfAborted()
  let abort!: () => void
  const stopped = new Promise<never>((_, reject) => {
    abort = () => reject(signal.reason)
    signal.addEventListener('abort', abort, { once: true })
  })
  try {
    return await Promise.race([work, stopped])
  } finally {
    signal.removeEventListener('abort', abort)
  }
}
export function createTcpDial(onLifecycle?: (control: RowControl) => void) {
  return definePlugin<Config>({
    inject: ['rutis/sessions'],
    config: {
      type: 'object',
      required: ['port'],
      additionalProperties: false,
      oneOf: [
        { required: ['ca', 'cert', 'key'], properties: { security: false } },
        {
          required: ['credentialService'],
          properties: { ca: false, cert: false, key: false, security: false },
        },
        { required: ['security'], properties: { ca: false, cert: false, key: false } },
      ],
      properties: {
        credentialService: { type: 'string', minLength: 1 },
        lifecycleReceiver: { type: 'string', minLength: 1 },
        admission: admissionSchema,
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
      function localService<T>(name: string): T {
        if (!name || /[#:\s]/.test(name) || name.startsWith('rutis/')) throw Error('expected a local service')
        const service = ctx.use<T>(name)
        if (!service || types.isProxy(service)) throw Error('same-runtime local service required')
        return service
      }
      const host = config.host ?? '127.0.0.1'

      if (config.admission && config.security?.mode === 'plain') throw Error('admission requires TLS')
      const history = new LinkRow()
      const attempt = history.begin(ctx.signal, config.security?.mode === 'plain' ? '' : host)

      ctx.effect(() => history.end())
      let socket: Socket
      let verify: (() => void) | undefined
      const signal = AbortSignal.any([attempt.signal, AbortSignal.timeout(10_000)])
      try {
        onLifecycle?.(history.control)
        if (config.lifecycleReceiver)
          await waitLocal(
            Promise.resolve(
              localService<{ attach(control: RowControl): Promise<void> | void }>(
                config.lifecycleReceiver,
              ).attach(history.control),
            ),
            signal,
          )
        const policy = config.security
        if (config.credentialService && (config.ca || config.cert || config.key || policy))
          throw Error('choose one mTLS credential source')
        if (policy !== undefined) {
          if (config.ca !== undefined || config.cert !== undefined || config.key !== undefined)
            throw Error('security excludes legacy TLS credentials')
          if (policy?.mode === 'plain' && Object.keys(policy).length === 1) {
            socket = connectPlain({ host, port: config.port, keepAlive: true })
          } else if (
            policy?.mode === 'tls' &&
            Object.keys(policy).every((k) => k === 'mode' || k === 'pin')
          ) {
            const expected = parsePin(policy.pin)
            // This mode authenticates the server by its out-of-band public key.
            // No application bytes or client credentials are sent before checkPin.
            const tls = connect({
              ALPNProtocols: config.admission ? [alpn] : undefined,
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
          let material: { ca: Uint8Array; cert: Uint8Array; key: Uint8Array }
          if (config.credentialService) {
            const source = localService<{
              acquire(host: string, signal: AbortSignal): Promise<typeof material>
            }>(config.credentialService)
            try {
              material = await waitLocal(source.acquire(host, signal), signal)
            } catch {
              throw Error('credentials-unavailable')
            }
          } else {
            if (!config.ca || !config.cert || !config.key) throw Error('mTLS requires ca, cert and key')
            const [ca, cert, key] = await Promise.all(
              [config.ca, config.cert, config.key].map((p) => readFile(p)),
            )
            material = { ca, cert, key }
          }
          signal.throwIfAborted()
          if (!material?.ca?.length || !material.cert?.length || !material.key?.length)
            throw Error('invalid-credentials')
          const [ca, cert, key] = [material.ca, material.cert, material.key].map((b) => Buffer.from(b))
          socket = connect({
            ALPNProtocols: config.admission ? [alpn] : undefined,
            minVersion: config.admission ? 'TLSv1.3' : undefined,
            host,
            servername: config.host ? (isIP(host) ? undefined : host) : 'localhost',
            port: config.port,
            ca,
            cert,
            key,
            rejectUnauthorized: true,
          })
        }
        const interrupt = () => socket.destroy()
        attempt.signal.addEventListener('abort', interrupt, { once: true })
        if (attempt.signal.aborted) interrupt()
        ctx.effect(() => {
          socket.destroy()
        })
        try {
          await once(socket, policy?.mode === 'plain' ? 'connect' : 'secureConnect', {
            signal,
          })
          verify?.()
          if (config.admission) {
            await admit(socket as TLSSocket, config.admission, signal)
            if (config.admission.mode === 'enroll') {
              socket.end()
              attempt.finish('enrolled')
              return
            }
          }
          attempt.signal.throwIfAborted()
          const link = await openTcp(socket, ctx.use<Sessions>('rutis/sessions'), attempt.signal)
          attempt.attached()
          link.done.then(
            () => attempt.finish(),
            () => attempt.finish('transport-loss'),
          )
          link.done.catch((error: NodeJS.ErrnoException) => {
            if (!ctx.signal.aborted)
              console.error(`link/tcp ${host}:${config.port} ${error.code ?? 'connection-failed'}`)
          })
        } catch (error) {
          socket.destroy()
          throw error
        }
      } catch (error) {
        attempt.finish('admission-failed')
        throw error
      }
    },
  })
}
export default createTcpDial()
