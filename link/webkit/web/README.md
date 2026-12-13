# WebKit page link

[中文](README.zh-CN.md)

Connect the [page endpoint](../../page/README.md) to a [Swift host](../README.md) in a WKWebView. The host installs the `rutis` reply handler before loading the document and admits only the main frame at its configured origin. Use a page whose scripts you trust. Every script in the page world can access the handler.

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachWebKit } from '@arcships/rutis-link-webkit'

const endpoint = createPageEndpoint('page', { servicesOnly: true })
endpoint.provide('updates', {
  publish(value) {
    console.log(value)
    return true
  },
})
const link = attachWebKit(endpoint.sessions)
await link.ready

// For example, in a button click handler after the host has advertised its service.
async function echo(value) {
  if (!endpoint.remoteServices().includes('swift')) throw Error('swift unavailable')
  return endpoint.call('swift', 'echo', value)
}
```

The [Swift example](../Example/Example.swift) calls `updates.publish` on a native event even when the page has no pending requests. The [integration page](example/example.mjs) also registers the [same services](../../messageport/test/browser/services.mjs) as the Worker, iframe, Electron and Android examples.

## Delivery and lifecycle

- Attach once per page. The adapter installs `globalThis.__rutisWebKitReceive` before calling `webkit.messageHandlers.rutis.postMessage({ kind: 'open', id })`. A new random `id` of 32 lowercase hex digits distinguishes each attachment. Swift checks it against the callback's read-only `id` in the target frame. The session still declares its own endpoint name in Hello.
- The handler must reply `true` to admit the page. Only then does the adapter call `sessions.open(far)`. An early native Hello waits for this step. `link.ready` resolves when the local session opens. Service discovery continues asynchronously.
- Both directions carry `{ kind: 'data', id, data }`. Each `data` string contains one complete message of 1 byte to 16 MiB encoded as canonical RFC 4648 Base64 with padding as needed. The page posts to the handler. Swift invokes the callback in the admitted frame. Each sender waits for `true` after the receiving side accepts the message. Each direction allows one outstanding message independently. Overlapping deliveries, invalid payloads or failed acknowledgements end the link. Old IDs are ignored.
- Call `await link.close()` when unmounting. Either side can send `{ kind: 'close', id }`. The page also closes on `pagehide`, unregisters the callback and listener, and cancels pending operations. Notification to the host is best effort during navigation. Attach again for a new session.

## Build and test

Run from the repository root with Node.js 22.18 or newer.

```sh
(cd link/page && npm ci && npm pack)
(cd link/webkit/web && npm ci && npm run test:unit && npm pack)
```

Copy the two archives into your web application and run `npm install ./arcships-rutis-page-endpoint-*.tgz ./arcships-rutis-link-webkit-*.tgz`. The WebKit package includes TypeScript declarations and has no runtime dependencies. See the [Swift host guide](../README.md) for the real WKWebView regression.
