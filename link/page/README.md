# rutis page endpoint

[中文](README.zh-CN.md)

Use `createPageEndpoint` in a browser page, iframe or Worker. The package includes the session and codec from `@arcships/rutis-runtime@0.23.0` (protocol 5), an ESM entry and TypeScript declarations. A transport such as [MessagePort](../messageport/README.md) hands it an admitted channel. The WebRTC package still exports the same API and bundles the same source.

## Install from source

Run these commands at the repository root with Node.js 22.18+ and npm. Install the two resulting archives in your application with `npm install /path/to/page.tgz /path/to/port.tgz`, using the actual filenames printed by npm. Both packages work without runtime dependencies.

```sh
(cd link/page && npm ci && npm pack)
(cd link/messageport && npm ci && npm pack)
```

## Expose a service

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

export async function connect(port) {
  const endpoint = createPageEndpoint('dashboard')
  const withdraw = endpoint.provide('display', { echo: (value) => value })
  const link = attachMessagePort(port, endpoint.sessions)
  await link.ready
  return { endpoint, withdraw, close: () => link.close() }
}
```

Use one endpoint per live session. The host controls which peer receives the port. The local ID goes in the session Hello. A ready port can still be waiting for the peer’s service announcement. Once `endpoint.remoteServices()` lists `display` at the other end, that peer can run `await endpoint.call('display', 'echo', 42)`. Inside a handler, capture `endpoint.captureCall()` before awaiting to preserve the invocation context for nested calls.

Call `withdraw()` to remove the service and `close()` to end the session on navigation or disposal. A captured call remains bound to its old connection. The endpoint queues up to 1,024 outbound frames and 32 MiB. Overflow ends the connection.

Run `npm run test:unit` here to test the bundled endpoint, including callbacks, collisions and a stock protocol-5 peer. The [MessagePort integration test](../messageport/test/browser.mjs) exercises both installed packages in Chromium.

For an application peer such as the [Android WebView adapter](../messageport/android/README.md), use `createPageEndpoint('dashboard', { servicesOnly: true })` and enable `servicesOnly` in the Kotlin app. This advertises `app-services` in Hello. The default remains off for existing peers, including WebRTC.
