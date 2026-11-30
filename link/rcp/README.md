# RCP device link

[简体中文](README.zh-CN.md)

`go:link-rcp` connects one rutis device per configuration row. Both ends dial an opaque WebSocket relay, or a client dials a daemon listener directly. The Go runtime shares the plugin process across rows. Each row owns its socket, session, credential callback and retry loop. The host starts and stops the plugin process. Removing a row drains its connection. To revoke an active device, remove its row and revoke the grant at the issuer.

A Go dialer waits with backoff for a missing `credentialFile`. An existing invalid grant follows the credential rejection policy. A Go credential service can return `rcp.ErrProviderUnavailable` directly for a temporary outage. Across plugin processes, the RPC error must carry the code `credential-provider-unavailable` on the returned error itself.

## Release downloads

Choose the Go plugin archive for the host OS and CPU. The separate mobile archive contains the local Swift packages in `swift/` and `swift-host/`, the Kotlin Gradle project in `kotlin/`, and the compiled transport and host libraries in `prebuilt/jvm/` (JAR) and `prebuilt/android/` (AAR). The Gradle project declares the dependencies required by the binaries. Verify the download against the release’s `SHA256SUMS`. See “Android and iOS” below for SDK and platform requirements.

## Configure a host

Build `go build -o /path/to/project/plugins/go/link-rcp ./cmd/link-rcp` from this directory. Register the Go runtime directory and one row in the project's `rutis.json`.

```json
{
  "id": "desk",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [
    {
      "id": "tablet",
      "name": "go:link-rcp",
      "config": { "linkId": "tablet", "credentialFile": "/run/rcp/tablet.json" }
    }
  ]
}
```

The standalone binary rereads the caller's credential file on every connection attempt. Use an atomically replaced regular file, accessible only to its owner (0600 on Unix, equivalent ACL on Windows). Account systems embedding the Go definition can pass their own `Provider` to `rcp.Plugin`. The callback runs locally and receives the row's `linkId`. Network timeouts use transport backoff. Wrap `rcp.ErrProviderUnavailable` for other temporary issuer errors (for example, an HTTP 503). A direct listener returns HTTP 503 during such an outage. Other provider errors reject the grant.

| Credential field | Value supplied by the caller |
| --- | --- |
| `role` | `client` initiates pairing, `daemon` responds |
| `address` | Dial URL, including any short-lived routing ticket required by the relay. Optional on direct listeners. WSS uses system trust roots. Plain WS requires a numeric loopback address. |
| `privateKey`, `peerKey` | Base64-encoded 32-byte local X25519 private key and independently pinned remote public key |
| `binding` | Base64-encoded nonempty byte string shared by the pair, up to 1024 bytes. The issuer binds it to the current grant. |
| `expiresAt` | RFC 3339 admission expiry. A grant must be current at completion of pairing. Existing sessions follow the row lifecycle. |

For direct connections add `"listen": "wss://0.0.0.0:7443/pair"` and TLS certificate and key file paths (`cert`, `key`) to the daemon row. The client grant supplies the corresponding dialable URL. Local testing can use `ws://127.0.0.1:7443/pair`. In relay mode both roles dial the address from their own grant. The credential issuer supplies the complete URL for each role. Relay deployments must allow the configured message size plus 33 bytes per encrypted record and the 60-byte handshake messages.

`maxMessage` defaults to 16 MiB of rutis message bytes and `heartbeatMs` to 10000. With rutis 0.25 the Go link passes the negotiated plaintext limit to `sessions.open(far, {maxMessage})`. Protocol 5 chunks larger calls when both session peers offer `chunked`. The session owns its transfer budget and reassembly. The link serializes writes and waits for the receiver before delivering another message. The host session also queues outgoing frames before they reach the link. Its `outbound_limit` defaults to unbounded. The Go plugin can configure only the per-message limit through `sessions.open`. An embedding Rust host can set the queue budget with `SessionOptions::outbound_limit`.

The diagnostic fields are the operator-supplied link ID, direction, stage and a fixed reason code. Keep link IDs suitable for logs. Transport failures, peer restarts, oversized messages and relay or provider outages trigger another attempt after 250 ms, doubling up to 30 s. A credential refusal or expired grant allows one refresh attempt. Version mismatch, malformed frames, replacement and session refusal stop the dial task. A local session close stops redial even when the peer cannot receive its final record. Reload the row after correcting a terminal error. Every successful pairing resets the backoff.

## Android and iOS

The [Kotlin module](kotlin) supports Android API 29+ and JVM 17. The [Swift package](swift) supports iOS 15+ and macOS 12+. Both implement RCP/1 and consume the same wire vector as Go. For Android, use JDK 17 and build the AAR with `cd link/rcp/kotlin && ./gradlew -Pandroid=true :android:assembleRelease` with an Android SDK installed. Use the Android Gradle module with its declared dependencies. On iOS, add `link/rcp/swift` as a local Swift package and select the `RutisRCP` product.

Start one Kotlin coroutine per device with `runRcp(provider = { freshGrant() }) { sender -> receiverFor(sender) }`. On Swift, start one task per device with `try await RCPLink.run(provider: { try await freshGrant() }) { sender in try await receiverFor(sender) }`. The app supplies both callbacks. The provider returns a grant using the fields above on each attempt. The second callback receives a sender after authenticated READY and returns a `Receiver` (Kotlin) or `RCPReceiver` (Swift). Await each send and receive callback for ordered delivery and backpressure. The receiver's end callback gets the close reason. A local close defaults to done. To stop the remote dialer on replacement or rejection, pass Kotlin `CloseReason.REPLACED` or `CloseReason.REJECTED`, or Swift `.replaced` or `.rejected`, to `sender.close`. A Kotlin cleanup callback failure preserves the link's original close and retry decision. Cancel the owning coroutine or task to unload the link. A local sender close also stops redial. The optional retry callback reports the public reason and delay in milliseconds.

Use the daemon's URL for a direct dial or the role-specific URL for a relay. Both dialers require WSS except on numeric loopback. An app that already accepts WebSockets can pass a binary socket to `serveRcp` or `RCPLink.serve`. Its adapter must pull messages on demand, check each frame length and cumulative fragmented message size before buffering the payload, and unblock pending I/O on abort. The read ceiling is 128 bytes until READY, then the negotiated message limit plus 33 bytes. An inbound limit violation or WebSocket close code 1009 reports `frame-too-large`. The mobile API exchanges opaque messages.

From the repository root on macOS with JDK 17 and Xcode installed, run `make integration-rcp-mobile`. It builds both native-language test peers, checks the shared Go vector and exercises Go↔Kotlin, Go↔Swift and Kotlin↔Swift over direct and relayed WebSockets. Each peer sends a distinct message and checks the acknowledgement. Tests also cover both mobile daemon roles, rejection and retry, heartbeat loss, slow consumers, cancellation and exact message limits. The Android vector can run on an attached test device using `./gradlew -Pandroid=true :android:connectedDebugAndroidTest` from the Kotlin module.

### Hosting services with rutis 0.25

On iOS 17+ / macOS 14+, add [RutisRCPHost](swift-host) as a local Swift package and import `Rutis`, `RutisRCP`, and `RutisRCPHost`. On Android API 29+ use the `:android-host` Gradle module (`:host` on desktop JVM), JDK 17, and a checkout of [rutis v0.25.0](https://github.com/arcships/rutis/tree/v0.25.0). Set `RUTIS_SDK` to that checkout when building from the Kotlin project. Both adapters hand the negotiated plaintext message limit to the SDK.

```swift
let link = RCPHostLink(row: row) { try await freshGrant() }
let app = try RutisApp(plugins: plugins, link: link, id: "phone")
try await app.start()
// On unload:
await app.stop()
```

```kotlin
val link = RcpHostLink(row = row) { freshGrant() }
val app = RutisApp(plugins = plugins, link = link, id = "phone")
app.start()
// On unload:
app.stop()
```

The SDK schedules connection attempts. The adapter fetches credentials per attempt, hands off the channel after peer READY, and propagates stop to pending RCP I/O. For an accepted socket, use `RcpHostLink.accepting { open -> row.serve(socket, grant, limits, open) }` in Kotlin or pass `RCPLink.serve` through `RCPHostLink(attempt:)` in Swift. The standalone transport packages keep their original platform requirements.

Run `make integration-rcp-host-matrix` on macOS with Xcode, JDK 17, Node and Go. It fetches the tagged Kotlin SDK when `RUTIS_SDK` is unset. With Go↔Kotlin (JVM) and Go↔Swift (macOS), each peer sends a 17 MiB echo over a 1 MiB channel, checks its full return value, and queries the remote call count on the same connection. Both direct and relay paths also check unload.

**Known limitation in 0.25.0.** For Kotlin↔Swift, both SDKs reach the connected state over both paths. A 0.25.0 `RutisApp` offers `services` and waits for its peer to offer `events` before installing plugins. Between two apps this leaves both services unavailable. The matrix reports these two RPC cases as skipped after observing both connections. Run `RCP_REQUIRE_APP_PAIR=1 make integration-rcp-host-matrix` to require all six RPC cases to pass. [Kotlin install condition](https://github.com/arcships/rutis/blob/v0.25.0/kotlin/rutis/rutis/src/shared/kotlin/arcships/rutis/internal/Runtime.kt#L476-L494) · [Upstream #1468](https://github.com/arcships/rutis/issues/1468) · [Swift install condition](https://github.com/arcships/rutis/blob/v0.25.0/swift/rutis/Sources/Rutis/API/Runtime.swift#L663-L680)

## Test an SDK candidate on desktop and simulators

On macOS, boot an Android emulator (API 29 or newer) and an iOS simulator (iOS 17 or newer). Use Xcode, JDK 17, Python 3, Go, Node, and Android SDK 34 with `adb` on PATH. From the repository root, run the command below with the exact commit of the clean SDK checkout. `RUTIS_HOST` may point to a published host binary for the Go controls; the default comes from the existing npm lockfile.

```sh
RUTIS_SDK=/path/to/rutis RCP_SDK_SHA=2d5259e887cb0732f79754adb1de014e8f33245d \
RCP_ANDROID_SERIAL=emulator-5554 RCP_IOS_UDID="$ios_udid" \
make integration-rcp-candidate
```

Set `ios_udid` from `xcrun simctl list devices booted` and choose the serial from `adb devices`. Gradle and SwiftPM resolve the same checkout. The command runs six desktop cases, builds and installs the instrumentation APK and builds the simulator XCTest, then runs the same six cases on those devices. App pairs select `servicesOnly` on both ends. The Go controls use the default event-host mode. Inspect the per-peer connected, installed and RPC-complete markers on a failure. [Simulator failures](https://github.com/arcships/rutis-network/issues/77)

## Verify

From this directory run `go test -race ./...` for vectors, admission, relay fault mapping, message order, limits, backpressure and refresh. From the repository root run `npm ci --prefix link/rcp/testdata/host` and `make integration-rcp` for three real host processes with two device rows, a direct connection and a local forwarding relay. The test creates its own grants. It runs service calls in both directions and examines captured relay records.

Run `make integration-rcp-direct` or `make integration-rcp-relay` from the repository root for the Go fault matrix. CI reports each path in a separate step. To run one case from this directory, use `go test -race -v -run '^TestGoFaultMatrix$/^relay$/^peer_offline$' .`.

| Fault case | Expected dial behavior |
| --- | --- |
| `version_mismatch` | Stop on version rejection without opening a session. |
| `invalid_grant`, `revoked_grant` | Refresh once after a binding mismatch or HTTP 403. A second rejection stops the row's dial task. |
| `unavailable_503` | Retry after HTTP 503 and exchange a message on the new session. |
| `peer_offline` | A closed direct endpoint reports `transport-error`. Relay HTTP 404 reports `peer-offline`. Both retry and exchange a message after recovery. |

`go test -race -run '^TestDialBackoff$' .` uses virtual time to check each retry interval from 250 ms to the 30 s cap, the reset after a live session, and cancellation during a pending retry. `make integration-rcp-hosts` also unloads a real configuration row during backoff and checks that credential requests stop.

[Wire specification and vectors](wire.md)
