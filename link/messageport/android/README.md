# Android WebView MessagePort

[中文](README.zh-CN.md)

[WebViewPortLink](src/main/kotlin/arcships/messageport/WebViewPortLink.kt) connects one approved main document to the rutis Kotlin SDK 0.25.2. The library targets Android API 29+ and uses AndroidX WebKit 1.12.1. Check `supported()` on the installed WebView provider. It must support binary message ports. The page needs ES modules and `Promise.withResolvers`.

## Deliver one port

Install the [page listener](src/androidTest/assets/index.html) before signaling readiness. Host the document on a trusted HTTPS origin and restrict its scripts and navigation. On the UI thread check the full URL against the app’s allowlist. Supply a fixed origin without a path or trailing slash. In this example `plugin` is the app’s rutis plugin.

```kotlin
val origin = Uri.parse("https://appassets.androidplatform.net")
check(view.url == "$origin/index.html")
check(WebViewPortLink.supported())
val link = WebViewPortLink.open(view, origin)
val app = RutisApp(plugins = listOf(plugin), link = link, id = "native", servicesOnly = true)
app.start()
```

The adapter checks the current origin and calls [WebViewCompat.postWebMessage](https://developer.android.com/reference/androidx/webkit/WebViewCompat) with the exact target origin, `rutis-port/1` and one port. The receiving page can use the two [JS packages](../../page/README.md) with a bundler. Its status element receives updates even when it has no pending call.

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

function receive(event) {
  if (event.source !== null || event.data !== 'rutis-port/1' || event.ports.length !== 1) return
  window.removeEventListener('message', receive)
  const page = createPageEndpoint('page', { servicesOnly: true })
  page.provide('updates', {
    publish(value) {
      document.querySelector('#status').textContent = value
      return 'delivered'
    },
  })
  const link = attachMessagePort(event.ports[0], page.sessions)
  window.addEventListener('pagehide', () => void link.close(), { once: true })
}
window.addEventListener('message', receive)
```

Both peers declare `app-services`. After service discovery Kotlin can call `updates.publish("connected")` through an `@RutisClient` proxy. Register additional methods as regular rutis services. The [instrumentation test](src/androidTest/kotlin/arcships/messageport/WebViewPortTest.kt) also calls Kotlin from the same [page module](../test/browser/peer.mjs) used by the iframe, Worker and Electron tests.

## Framing and teardown

Each `WebMessageCompat` byte array maps to one JS `ArrayBuffer`, at most 16 MiB. Follow the [port protocol](../README.md#port-messages). The Kotlin reader acknowledges consumption with `rutis-port/1:ack`. The writer suspends until it receives that string. Each direction has one outstanding message. Duplicate acknowledgements, extra ports and invalid messages terminate the channel.

Call `link.close()` at the start of navigation, on renderer loss and before destroying the WebView. Stop the associated `RutisApp`. A disappearing document can leave its peer without a close signal. Closing wakes both reader and writer and repeated calls are safe. Each approved replacement gets a fresh link and app.

## Run on Android

Use JDK 17, Android SDK platform 34, build tools 35.0.0, Node.js 22.18+ and a connected device or emulator with a current WebView. Set `ANDROID_HOME` and point `RUTIS_SDK` to a checkout of [rutis v0.25.2](https://github.com/arcships/rutis/tree/v0.25.2). Run from the repository root.

```sh
export RUTIS_SDK=/path/to/rutis
npm ci --prefix link/page
npm ci --prefix link/messageport
make integration-messageport-android
```

This builds the release AAR and runs three tests on Android. They cover two WebViews, wrong-origin rejection, bidirectional calls, native push, stale calls after navigation, duplicate acknowledgements and closing under backpressure. The page assets are served locally with network access disabled.

## Use a prebuilt AAR

Copy the verified Android archive to `app/libs/messageport.aar`. A local AAR carries no transitive dependencies. Include the rutis SDK as in [settings.gradle.kts](settings.gradle.kts) and add the following to the app module.

```kotlin
dependencies {
    implementation(files("libs/messageport.aar"))
    implementation("io.github.arcships:rutis:0.25.2")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
}
```

For annotated services and clients, apply KSP and add `ksp("io.github.arcships:rutis-ksp:0.25.2")`.
