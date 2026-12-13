# WKWebView and Swift

[简体中文](README.zh-CN.md)

Use `RutisWebKit` on iOS 17+ or macOS 14+ with the [WebKit page adapter](web/README.md) and [common page endpoint](../page/README.md). A Swift `RutisApp` and the page both select `servicesOnly: true`. They can call each other's services independently. A native notification can invoke `updates.publish` even when the page has no outstanding request.

## Connect a page

Add `link/webkit` as a local Swift package and link its `RutisWebKit` product. The package pins the Swift Rutis SDK to 0.25.2. [Example.swift](Example/Example.swift) registers `swift.echo` and exposes a native `publish` method. Copy the example into the app and keep one instance and bridge per view. On the main actor, install the bridge **before** loading the first page.

```swift
let view = WKWebView()
let example = Example()
let origin = URL(string: "https://app.example")!
let bridge = try example.attach(to: view, origin: origin)
view.load(URLRequest(url: origin.appendingPathComponent("index.html")))

// Later, in a native event handler. Returns false until updates is available.
let delivered = try await example.publish("refreshed")

// When removing the view, wait for plugin cleanup.
await bridge.close()
```

Serve the [page example](web/example/example.mjs) as an ES module alongside `page.mjs`, `webkit.js` and [services.mjs](../messageport/test/browser/services.mjs). The example reuses the Worker and Electron service definitions. Once `demo.endpoint.remoteServices()` includes `swift`, use `await demo.endpoint.call('swift', 'echo', 'hello')`. Register additional methods with `endpoint.provide` or Swift's `ctx.provide`.

## Admission and lifetime

- Reserve the `rutis` handler in the page world and give each view its own `WKUserContentController`. WebKit rejects duplicate handler names with an Objective-C exception. The bridge owns the navigation delegate until `close()`. Do not replace it.
- Allow one origin by scheme, host and effective port. Pass an origin URL without a path, credentials, query or fragment. Only the main frame in that view, after navigation commits, can connect. Trust all scripts served at this origin. The document ID distinguishes attachments and does not authenticate scripts.
- Starting navigation, reloading, closing the page link or losing the web content process ends pending calls and stops that document's app. A new attachment waits for the previous plugin cleanup. Reattach after navigation, including when restoring a cached page. If a provisional navigation fails, reload before reconnecting. `await bridge.close()` also removes the native handler and delegate.

## Wire contract

The page installs `globalThis.__rutisWebKitReceive`, then awaits `webkit.messageHandlers.rutis.postMessage({ kind: 'open', id })`. The handler validates the frame, origin and callback's read-only `id` (32 random lowercase hex digits) before starting a fresh `RutisApp`. An open reply of `true` lets the page open its session. A native first frame can arrive before that reply.

Both directions send `{ kind: 'data', id, data }` with one complete 1-byte to 16 MiB message encoded as canonical padded Base64. Swift calls the page callback via `callAsyncJavaScript` with bound arguments in the admitted frame. Each direction waits independently for `true` from its receiver before sending the next frame. The Swift reader acknowledges on consumption. Overlapping frames in one direction, malformed payloads, missing acknowledgements or the Swift deadline (`frameTimeout`, default 30 seconds for admission or a pending delivery) end the attempt. Either side can send `{ kind: 'close', id }`. Old IDs are ignored. Rutis handles greetings, service discovery and RPC.

## Run the regression

From the repository root on macOS with Xcode and Node.js 22.18+ run

```sh
npm ci --prefix link/page
npm ci --prefix link/webkit/web
scripts/test-webkit.sh
```

The script packs both web modules, installs them offline in a temporary consumer, checks their TypeScript API and runs `swift test --package-path link/webkit` with `RUTIS_WEBKIT_ASSETS` pointing to the installed files. Without that variable the tests use both packages' local `dist` builds. The [integration tests](Tests/RutisWebKitTests/IntegrationTests.swift) load real macOS WKWebViews using a local URL scheme. They exercise delayed startup, admission refusals, bidirectional and nested RPC, native push, a stalled receiver, two views across reload, stale handles and unload. They invoke the public process-termination delegate callback directly.
