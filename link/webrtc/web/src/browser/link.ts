import type { Description, Grant } from '../shared/signaling.ts'
import { LinkRow } from '../../../../lifecycle/js/row.mjs'
import type { LinkOptions, LinkStatus, Settings, WebRtcLink } from './types.ts'
import { abortable, attachChannel, delay } from './channel.ts'

const fatal = new Set(['pairing-denied', 'online-expired', 'incompatible-channel'])
const codes = new Set([...fatal, 'channel-closed', 'turn-unavailable', 'invalid-grant', 'signaling-failed'])
async function signalCall<T>(call: () => Promise<T>, signal: AbortSignal, retry = false) {
  for (;;) {
    signal.throwIfAborted()
    try {
      return await abortable(call(), signal)
    } catch (error) {
      signal.throwIfAborted()
      if (
        error &&
        typeof error === 'object' &&
        (('name' in error && error.name === 'PairingDenied') ||
          ('code' in error && error.code === 'pairing-denied'))
      )
        throw Error('pairing-denied')
      if (!retry) throw Error('signaling-failed')
      await delay(250, signal)
    }
  }
}

async function selectedRoute(pc: RTCPeerConnection): Promise<LinkStatus['route']> {
  type Candidate = { candidateType?: string; type?: string | null }
  let pair: { local?: Candidate; remote?: Candidate } | null | undefined =
    pc.sctp?.transport?.iceTransport?.getSelectedCandidatePair?.()
  if (!pair) {
    const stats = await pc.getStats()
    const entries = [...stats.values()]
    const transport = entries.find((x) => x.type === 'transport' && x.selectedCandidatePairId)
    const candidates = entries.filter(
      (x) => x.type === 'candidate-pair' && x.nominated && x.state === 'succeeded',
    )
    const id =
      (transport && stats.get(transport.selectedCandidatePairId)) ??
      entries.find((x) => x.type === 'candidate-pair' && x.selected) ??
      (candidates.length === 1 && candidates[0])
    if (id) pair = { local: stats.get(id.localCandidateId), remote: stats.get(id.remoteCandidateId) }
  }
  const types = [pair?.local, pair?.remote].map((c) => c?.candidateType ?? c?.type)
  return types.includes('relay') ? 'relay' : types.every(Boolean) ? 'direct' : 'unknown'
}

// During an ICE restart an answerer can otherwise run checks against the
// new offer from its old TURN allocation before it has gathered the new one.
// Install the offer's candidates once the fresh answer has been published.
function deferOfferCandidates(desc: Description) {
  const candidates: RTCIceCandidateInit[] = []
  let media = -1
  const lines = desc.sdp.split(/\r?\n/).filter((line) => {
    if (line.startsWith('m=')) media++
    if (line.startsWith('a=candidate:') || line === 'a=end-of-candidates') {
      candidates.push({
        sdpMLineIndex: media,
        candidate: line.startsWith('a=candidate:') ? line.slice(2) : '',
      })
      return false
    }
    return true
  })
  return { offer: { type: 'offer' as const, sdp: lines.join('\r\n') }, candidates }
}

function serversFor(grant: Grant, policy: RTCIceTransportPolicy) {
  const { iceServers = [] } = grant
  if (!Array.isArray(iceServers)) throw Error('invalid-grant')
  if (policy === 'relay' && !iceServers.some((s) => [s.urls].flat().some((url) => /^turns?:/i.test(url))))
    throw Error('turn-unavailable')
  return iceServers
}

function onlineDeadline(value: string | undefined) {
  if (value == null) return Infinity
  // Date.parse accepts partial dates and rolls invalid calendar days forward.
  const match =
    typeof value === 'string' &&
    /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.exec(value)
  if (!match) throw Error('invalid-grant')
  const time = Date.parse(value)
  const wall = new Date(match[1] + 'Z')
  if (
    !Number.isFinite(time) ||
    !Number.isFinite(wall.getTime()) ||
    wall.toISOString().slice(0, 19) !== match[1]
  )
    throw Error('invalid-grant')
  return time
}

async function connect(
  { signaling, sessions }: Pick<LinkOptions, 'signaling' | 'sessions'>,
  config: Settings,
  grant: Grant,
  parent: AbortSignal,
  update: (patch: Partial<LinkStatus>) => void,
  onAttached: () => void,
) {
  const expiry = Date.parse(grant.expiresAt)
  const remaining = expiry - Date.now()
  if (!(remaining > 0)) throw Error('invalid-grant')
  const onlineUntil = onlineDeadline(grant.onlineUntil)
  if (Date.now() >= onlineUntil) throw Error('online-expired')
  const pc = new RTCPeerConnection({
    iceServers: serversFor(grant, config.iceTransportPolicy),
    iceTransportPolicy: config.iceTransportPolicy,
  })
  const life = new AbortController()
  const stop = () => life.abort(parent.reason)
  parent.addEventListener('abort', stop, { once: true })
  if (parent.aborted) stop()
  const { signal } = life
  let wire: ReturnType<typeof attachChannel> | undefined,
    disconnected: number | undefined,
    statsTimer: number | undefined
  let onlineTimer: ReturnType<typeof setTimeout> | undefined
  function expireOnline() {
    const left = onlineUntil - Date.now()
    if (left <= 0) life.abort(Error('online-expired'))
    else if (Number.isFinite(left)) onlineTimer = setTimeout(expireOnline, Math.min(left, 2147483647))
  }
  expireOnline()
  const attached = Promise.withResolvers<ReturnType<typeof attachChannel>>()
  const timeout = setTimeout(() => life.abort(Error('invalid-grant')), Math.min(remaining, 2147483647))
  function attach(dc: RTCDataChannel) {
    if (
      wire ||
      dc.label !== 'rutis' ||
      dc.protocol !== 'rutis-link/1' ||
      !dc.ordered ||
      dc.maxRetransmits !== null ||
      dc.maxPacketLifeTime !== null
    ) {
      life.abort(Error('incompatible-channel'))
      return
    }
    wire = attachChannel(dc, life, onlineUntil)
    attached.resolve(wire)
  }
  pc.ondatachannel = (e) =>
    grant.role === 'answerer' ? attach(e.channel) : life.abort(Error('incompatible-channel'))
  pc.oniceconnectionstatechange = () => {
    const state = pc.iceConnectionState
    if (state === 'failed' || state === 'closed') life.abort(Error('channel-closed'))
    if (state === 'disconnected')
      disconnected ??= setTimeout(() => life.abort(Error('channel-closed')), 10000)
    else {
      clearTimeout(disconnected)
      disconnected = undefined
    }
  }
  async function exchange(g: Grant, signal: AbortSignal, restart: boolean) {
    const fields = { pairId: config.pairId, attemptId: g.attemptId }
    let deferred: RTCIceCandidateInit[] = []
    const receive = async (type: Description['type']) => {
      for (;;) {
        const desc = await signalCall(
          () => signaling.receive({ ...fields, type, waitMs: 1000 }, signal),
          signal,
          restart,
        )
        if (desc !== null && desc !== undefined) {
          if (desc.type !== type || typeof desc.sdp !== 'string' || !desc.sdp) throw Error('invalid-grant')
          let remote = desc
          if (restart && type === 'offer') {
            const { offer, candidates } = deferOfferCandidates(desc)
            remote = offer
            deferred = candidates
          }
          await abortable(pc.setRemoteDescription(remote), signal)
          return
        }
        await delay(50, signal)
      }
    }
    const publish = async (desc: RTCSessionDescriptionInit) => {
      // On restart Chromium may still report the previous generation's
      // "complete" immediately after setLocalDescription has resolved.
      const gathered = Promise.withResolvers<void>()
      let relayTimer: number | undefined
      const hasCandidates = () =>
        config.iceTransportPolicy === 'relay'
          ? /^a=candidate:.* typ relay(?:\s|$)/im.test(pc.localDescription?.sdp ?? '')
          : /^a=candidate:/im.test(pc.localDescription?.sdp ?? '')
      const check = () => {
        if (pc.iceGatheringState === 'complete' && (!restart || hasCandidates())) gathered.resolve()
      }
      // Some interfaces can keep gathering after a usable relay is available.
      // The answerer must deliver its SDP before the offerer's ICE checks expire.
      const candidate = (event: RTCPeerConnectionIceEvent) => {
        if (event.candidate?.type === 'relay')
          relayTimer ??= setTimeout(
            () => {
              relayTimer = undefined
              if (hasCandidates()) gathered.resolve()
            },
            restart ? 100 : 2000,
          )
      }
      pc.addEventListener('icegatheringstatechange', check)
      pc.addEventListener('icecandidate', candidate)
      try {
        await abortable(pc.setLocalDescription(desc), signal)
        if (pc.iceGatheringState !== 'complete' || (restart && !hasCandidates())) {
          await abortable(gathered.promise, signal)
        }
      } finally {
        clearTimeout(relayTimer)
        pc.removeEventListener('icecandidate', candidate)
        pc.removeEventListener('icegatheringstatechange', check)
      }
      const local = pc.localDescription
      if (!local || (local.type !== 'offer' && local.type !== 'answer')) throw Error('invalid-grant')
      const { type, sdp } = local
      if (config.iceTransportPolicy === 'relay' && !/^a=candidate:.* typ relay(?:\s|$)/im.test(sdp))
        throw Error('turn-unavailable')
      await signalCall(() => signaling.publish({ ...fields, type, sdp }, signal), signal, restart)
    }

    if (g.role === 'offerer') {
      await publish(await pc.createOffer({ iceRestart: restart }))
      await receive('answer')
    } else {
      await receive('offer')
      await publish(await pc.createAnswer())
      for (const candidate of deferred) await abortable(pc.addIceCandidate(candidate), signal)
    }
  }
  async function renew() {
    let previous = grant
    while (previous.refreshAt && !signal.aborted) {
      const refreshAt = Date.parse(previous.refreshAt)
      if (!Number.isFinite(refreshAt)) throw Error('invalid-grant')
      while (Date.now() < refreshAt) await delay(Math.min(refreshAt - Date.now(), 2147483647), signal)
      let next
      let backoff = 250
      while (!next) {
        try {
          next = await signalCall(
            () =>
              signaling.acquire(
                {
                  pairId: config.pairId,
                  after: previous.attemptId,
                  renewOf: grant.attemptId,
                  waitMs: 1000,
                },
                signal,
              ),
            signal,
          )
        } catch (error) {
          if (!(error instanceof Error) || error.message !== 'signaling-failed') throw error
        }
        // A signaling outage before ICE restart leaves the data channel usable.
        if (!next) {
          await delay(backoff, signal)
          backoff = Math.min(backoff * 2, 3000)
        }
      }
      if (next.onlineUntil != null && next.onlineUntil !== grant.onlineUntil) throw Error('pairing-denied')
      const remaining = Date.parse(next.expiresAt) - Date.now()
      if (
        typeof next.attemptId !== 'string' ||
        !next.attemptId ||
        next.attemptId === grant.attemptId ||
        next.attemptId === previous.attemptId ||
        next.renewOf !== grant.attemptId ||
        next.role !== grant.role ||
        !(remaining > 0) ||
        !(Date.parse(next.refreshAt ?? '') > refreshAt)
      )
        throw Error('invalid-grant')
      pc.setConfiguration({
        ...pc.getConfiguration(),
        iceServers: serversFor(next, config.iceTransportPolicy),
      })
      const deadline = AbortSignal.any([signal, AbortSignal.timeout(Math.min(remaining, 2147483647))])
      await exchange(next, deadline, true)
      previous = next
    }
  }
  try {
    if (grant.role === 'offerer')
      attach(pc.createDataChannel('rutis', { protocol: 'rutis-link/1', ordered: true }))
    await exchange(grant, signal, false)
    const channel = await abortable(attached.promise, signal)
    await abortable(channel.opened, signal)
    if (Date.now() >= expiry) throw Error('invalid-grant')
    clearTimeout(timeout)
    const refresh = async () => {
      const route = await selectedRoute(pc).catch(() => 'unknown' as const)
      if (!signal.aborted) update({ phase: 'connected', route, lastError: undefined })
    }
    await channel.serve(sessions, pc.sctp?.maxMessageSize ?? 0, () => {
      onAttached()
      update({ phase: 'connected', lastError: undefined })
      void renew().catch((error) => life.abort(error))
      void refresh()
      statsTimer = setInterval(refresh, 500)
    })
  } finally {
    life.abort(Error('channel-closed'))
    clearTimeout(timeout)
    clearTimeout(disconnected)
    clearTimeout(onlineTimer)
    clearInterval(statsTimer)
    parent.removeEventListener('abort', stop)
    pc.close()
  }
}

function validate(config: Settings) {
  if (
    typeof config.pairId !== 'string' ||
    !config.pairId.trim() ||
    !['all', 'relay'].includes(config.iceTransportPolicy) ||
    typeof config.reconnect !== 'boolean'
  )
    throw Error('invalid WebRTC settings')
}

export function createWebRtcLink({ sessions, signaling, config: initial }: LinkOptions): WebRtcLink {
  if (!sessions?.open || !signaling?.acquire || !signaling?.receive || !signaling?.publish)
    throw Error('sessions and signaling are required')
  if (
    !initial ||
    typeof initial !== 'object' ||
    Array.isArray(initial) ||
    Object.keys(initial).some(
      (k) => !['pairId', 'iceTransportPolicy', 'reconnect', 'autoStart'].includes(k),
    ) ||
    ('autoStart' in initial && typeof initial.autoStart !== 'boolean')
  )
    throw Error('invalid WebRTC settings')
  let config = {
    pairId: initial.pairId,
    iceTransportPolicy: initial.iceTransportPolicy ?? 'all',
    reconnect: initial.reconnect ?? true,
  }
  validate(config)
  const history = new LinkRow()
  let unloaded = false
  const instance = crypto.randomUUID()
  let revision = 0,
    after: string | null = null,
    changed = Promise.withResolvers<void>()
  let lifetime: AbortController | undefined,
    worker: Promise<void> | undefined,
    commands = Promise.resolve()
  let state: LinkStatus = {
    ...config,
    desired: 'stopped',
    phase: 'stopped',
    route: 'unknown',
    retryCount: 0,
    cursor: instance + '/0',
  }
  const update = (patch: Partial<LinkStatus>) => {
    if ((Object.keys(patch) as (keyof LinkStatus)[]).every((key) => state[key] === patch[key])) return
    state = { ...state, ...patch, cursor: instance + '/' + ++revision }
    changed.resolve()
    changed = Promise.withResolvers<void>()
  }
  const serialize = (action: () => Promise<void>) => {
    const result = commands.then(action)
    commands = result.catch(() => {})
    return result
  }
  async function run(parent: AbortSignal) {
    let backoff = 500
    while (!parent.aborted) {
      const attempt = history.begin(parent, config.pairId),
        signal = attempt.signal
      const started = Date.now()
      update({ phase: 'pairing', route: 'unknown', retryAt: undefined })
      try {
        signal.throwIfAborted()
        let grant
        while (!grant) {
          grant = await signalCall(
            () => signaling.acquire({ pairId: config.pairId, after, waitMs: 1000 }, signal),
            signal,
          )
          if (!grant) await delay(50, signal)
        }
        if (
          typeof grant.attemptId !== 'string' ||
          !grant.attemptId ||
          grant.attemptId === after ||
          !['offerer', 'answerer'].includes(grant.role)
        )
          throw Error('invalid-grant')
        after = grant.attemptId
        update({ phase: 'negotiating' })
        await connect({ signaling, sessions }, config, grant, signal, update, attempt.attached)
        attempt.finish()
      } catch (error) {
        attempt.finish(
          error instanceof Error && codes.has(error.message) ? error.message : 'connection-failed',
        )
        if (signal.aborted) {
          if (!parent.aborted)
            update({ phase: 'failed', route: 'unknown', lastError: signal.reason?.message ?? 'stopped' })
          return
        }
        const code = error instanceof Error && codes.has(error.message) ? error.message : 'connection-failed'
        if (fatal.has(code) || !config.reconnect) {
          update({ phase: 'failed', route: 'unknown', lastError: code })
          return
        }
        if (Date.now() - started >= 60000) backoff = 500
        update({
          phase: 'retrying',
          route: 'unknown',
          lastError: code,
          retryCount: state.retryCount + 1,
          retryAt: new Date(Date.now() + backoff).toISOString(),
        })
        await delay(backoff, signal).catch(() => {})
        backoff = Math.min(30000, backoff * 2)
      }
    }
  }
  async function join() {
    lifetime?.abort(Error('stopped'))
    await worker
  }
  function launch() {
    if (unloaded) throw Error('unloaded')
    lifetime = new AbortController()
    update({ ...config, desired: 'running', retryCount: 0, lastError: undefined, retryAt: undefined })
    worker = run(lifetime.signal)
  }
  const api: WebRtcLink = {
    lifecycle: history.control,
    async unload() {
      unloaded = true
      changed.resolve()
      await api.stop()
      await history.end()
    },
    status: () => ({ ...state }),
    async waitForChange(cursor: string, signal?: AbortSignal) {
      if (!unloaded && cursor === state.cursor)
        await (signal ? abortable(changed.promise, signal) : changed.promise)
      if (unloaded) throw Error('unloaded')
      return api.status()
    },
    start: () =>
      serialize(async () => {
        if (state.desired !== 'running' || state.phase === 'failed') {
          await join()
          launch()
        }
      }),
    stop: () =>
      serialize(async () => {
        await join()
        update({
          desired: 'stopped',
          phase: 'stopped',
          route: 'unknown',
          retryCount: 0,
          lastError: undefined,
          retryAt: undefined,
        })
      }),
    configure: (patch: Partial<Settings>) =>
      serialize(async () => {
        if (
          !patch ||
          typeof patch !== 'object' ||
          Array.isArray(patch) ||
          Object.keys(patch).some((k) => !Object.hasOwn(config, k))
        )
          throw Error('invalid settings')
        const next = { ...config, ...patch }
        validate(next)
        const pairChanged = next.pairId !== config.pairId
        const replace = pairChanged || next.iceTransportPolicy !== config.iceTransportPolicy
        if (!replace && config.reconnect === next.reconnect) return
        if (replace) await join()
        if (pairChanged) after = null
        config = next
        update(config)
        if (state.desired !== 'running') return
        if (replace || (state.phase === 'failed' && next.reconnect && !fatal.has(state.lastError ?? '')))
          launch()
        else if (state.phase === 'retrying' && !next.reconnect) {
          await join()
          update({ phase: 'failed', retryAt: undefined })
        }
      }),
  }
  if (initial.autoStart !== false) launch()
  return api
}
