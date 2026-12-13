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

Run `npm ci && npm run test:unit && npm pack` in this directory and install Chromium with `npx playwright install chromium`. From the repository root run `make integration-messageport`. This packs the page endpoint and transport, installs both archives offline in a new TypeScript project, and runs the same service in a Worker and iframe. Both make bidirectional calls and the Worker remains callable after the iframe reloads. Host integration is tracked in [#106](https://github.com/arcships/rutis-network/issues/106).

## Electron main process and renderer

Use `attachMessagePort` on both sides. The main process accepts Electron's [MessagePortMain](https://www.electronjs.org/docs/latest/api/message-port-main) directly. The renderer uses a DOM port and the same [page service](test/browser/peer.mjs) as the Worker and iframe. Electron is only installed for this test.

After the approved document loads, check the exact URL of its main frame and give it a fresh port. The [main process example](test/electron/main.mjs) also closes the link on main-frame navigation, renderer exit and window disposal.

```js
import { MessageChannelMain } from 'electron'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

function connect(frame, expectedURL, endpoint) {
  if (frame.url !== expectedURL) throw Error('unexpected renderer')
  const { port1, port2 } = new MessageChannelMain()
  const link = attachMessagePort(port1, endpoint.sessions)
  frame.postMessage('rutis-port', 'panel', [port2])
  return link
}
```

Keep `contextIsolation` and `sandbox` enabled and `nodeIntegration` disabled. The [preload](test/electron/preload.cjs) forwards the port to the document’s origin, keeping IPC private. The [renderer](test/electron/renderer.mjs) verifies the source window and origin and accepts one port. Transfer the port itself. Send each binary payload by structured clone to keep it readable in the main process.

Run the following from the repository root with Node.js 22.18+ in a graphical session. The test installs two locally built archives in an isolated directory. It verifies bidirectional calls in two windows, pending and stale calls during reload, and continued RPC through the other window after destruction.

```sh
npm ci --prefix link/page
npm ci --prefix link/messageport
npm ci --prefix link/messageport/test/electron
npm run test:electron --prefix link/messageport
```

## Android WebView

The [Android adapter](android/README.md) gives one port to the approved HTTPS document and connects the other to Kotlin's `RutisApp`. Enable `servicesOnly` on both endpoints. Run `make integration-messageport-android` with a connected Android device to test the shared page, native push, backpressure and navigation.

## Install the release artifacts

The `link/messageport/v*` workflow packs the page endpoint and the transport at the same version. It installs those exact archives for the Chromium test. From a directory containing the complete set of downloaded assets, verify `sha256sum -c SHA256SUMS`. Then run `npm install ./arcships-rutis-page-endpoint-*.tgz ./arcships-rutis-link-messageport-*.tgz`. A project with its own session provider only needs the transport archive. The Android AAR is optional.
