import { createPageEndpoint, type Sessions } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

export function mount(port: MessagePort) {
  const endpoint = createPageEndpoint('page')
  endpoint.provide('example', { echo: (value: string) => value })
  return attachMessagePort(port, endpoint.sessions satisfies Sessions)
}

// Resolve package exports in this independent project using ESM import conditions.
export const pageModule = new URL(import.meta.resolve('@arcships/rutis-page-endpoint'))
export const portModule = new URL(import.meta.resolve('@arcships/rutis-link-messageport'))
