# MessagePort link

Attach an already-admitted browser MessagePort to a rutis session provider. Every window or worker receives a fresh port and owns a separate session. [中文](README.zh-CN.md)

```js
import { attachMessagePort } from '@arcships/rutis-link-messageport'

const link = attachMessagePort(port, endpoint.sessions)
await link.ready
// On navigation or disposal of this document:
await link.close()
```

The caller supplies `sessions.open(far)`, for example from the existing `createPageEndpoint(id)`. The transport package has zero runtime dependencies. Transfer the port only after checking the destination. For iframe transfers use the expected target origin, and check the sender window and origin before mounting the received port. Call `link.close()` on navigation or teardown, including on platforms where the peer disappearing produces no close event.

## Port messages

Each binary `ArrayBuffer` carries one rutis message of up to 16 MiB. Each direction permits one outstanding message. After `near.receive` completes the receiver replies with the string `rutis-port/1:ack`; the sender can then send again. The string `rutis-port/1:close` ends the session. An invalid control, overlapping delivery, oversized payload or message decoding error closes that port. Closing while a session is mounting releases the eventual session.

Run `npm ci && npm run test:unit && npm pack` in this directory. From the repository root run `npm ci --prefix link/webrtc/web`, install Chromium with `link/webrtc/web/node_modules/.bin/playwright install chromium`, then run `make integration-messageport`. Worker and iframe share one service implementation. Both make bidirectional calls and the Worker remains callable after the iframe reloads. The standalone page-endpoint export, Electron and Android WebView are tracked in [#106](https://github.com/arcships/rutis-network/issues/106).
