import type { Signaling } from '../shared/signaling.ts'
import type { Sessions } from '../../../../page/src/index.mts'

export type { Close, Far, Near, Sessions } from '../../../../page/src/index.mts'

export interface LinkConfig {
  pairId: string
  iceTransportPolicy?: RTCIceTransportPolicy
  reconnect?: boolean
  autoStart?: boolean
}
export type Settings = Required<Omit<LinkConfig, 'autoStart'>>
export interface LinkStatus extends Settings {
  desired: 'stopped' | 'running'
  phase: 'stopped' | 'pairing' | 'negotiating' | 'connected' | 'retrying' | 'failed'
  route: 'unknown' | 'relay' | 'direct'
  retryCount: number
  retryAt?: string
  lastError?: string
  cursor: string
}
export interface LinkOptions {
  sessions: Sessions
  signaling: Signaling
  config: LinkConfig
}

export interface WebRtcLink {
  lifecycle: RowControl
  unload(): Promise<void>
  status(): LinkStatus
  waitForChange(cursor: string, signal?: AbortSignal): Promise<LinkStatus>
  start(): Promise<void>
  stop(): Promise<void>
  configure(patch: Partial<Settings>): Promise<void>
}

export interface Cursor {
  instance: string
  sequence: number
}
export interface RowEvent {
  connection?: string
  grant?: string
  stage: string
  reason?: string
  sequence?: number
}
export interface Events {
  cursor: Cursor
  revision: number
  ended: boolean
  gap: boolean
  active: RowEvent[]
  events: RowEvent[]
}
export interface RowControl {
  waitEvents(cursor?: Cursor, signal?: AbortSignal): Promise<Events>
  close(instance: string, connection: string): Promise<void>
  setGrant(instance: string, grant: string, revision: number, allow: boolean): Promise<number>
  revoke(instance: string, grant: string, revision: number): Promise<number>
}
