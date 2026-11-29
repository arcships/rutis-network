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
export class LinkRow {
  control: RowControl
  begin(
    parent: AbortSignal,
    grant: string,
  ): { signal: AbortSignal; attached(): void; finish(reason?: string): void }
  end(): Promise<void>
}
