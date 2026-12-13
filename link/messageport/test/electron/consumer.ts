import type { MessagePortMain } from 'electron'
import { attachMessagePort, type PortSessions } from '../../dist/port.js'

export function mount(port: MessagePortMain, sessions: PortSessions) {
  return attachMessagePort(port, sessions)
}
