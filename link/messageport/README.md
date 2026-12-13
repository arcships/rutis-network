# MessagePort link

Attach an already-admitted browser MessagePort to a rutis session provider. Every window or worker receives a fresh port and owns a separate session. [中文](README.zh-CN.md)

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

const endpoint = createPageEndpoint('dashboard')
const link = attachMessagePort(port, endpoint.sessions)
await link.ready
```

Use the [standalone page endpoint](../page/README.md) or supply your own `sessions.open(far)`. The transport package has zero runtime dependencies. Transfer the port only after checking the destination. For iframe transfers use the expected target origin, and check the sender window and origin before mounting the received port. Call `link.close()` on navigation or teardown, including on platforms where the peer disappearing produces no close event.

For an iframe, register the next navigation as soon as the host attaches the current document's port, before awaiting `link.ready`.

```js
iframe.addEventListener('load', () => void link.close(), { once: true })
```

## Port messages

Each binary `ArrayBuffer` carries one rutis message of up to 16 MiB. Each direction permits one outstanding message. After `near.receive` completes the receiver replies with the string `rutis-port/1:ack`; the sender can then send again. The string `rutis-port/1:close` ends the session. An invalid control, overlapping delivery, oversized payload or message decoding error closes that port. Closing during mount rejects the pending `ready` promise and releases the port immediately. When the host eventually returns the session it is ended once.

Run `npm ci && npm run test:unit && npm pack` in this directory and install Chromium with `npx playwright install chromium`. From the repository root run `make integration-messageport`. This packs the page endpoint and transport, installs both archives offline in a new TypeScript project, and runs the same service in a Worker and iframe. Both make bidirectional calls and the Worker remains callable after the iframe reloads. Electron and Android WebView are tracked in [#106](https://github.com/arcships/rutis-network/issues/106).
