type MaybeAsync<T> = T | Promise<T>
export type Close = { kind: 'done' | 'replaced' } | { kind: 'rejected'; reason: string }

export interface Far {
  send(data: Uint8Array): MaybeAsync<void>
  close(why: Close): void
}
export interface Near {
  receive(data: Uint8Array): MaybeAsync<void>
  end(why: Close): MaybeAsync<void>
}
export interface Sessions {
  open(far: Far): MaybeAsync<Near>
}
