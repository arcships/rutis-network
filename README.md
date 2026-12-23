# ![rutis-network](assets/network.svg)

[![Latest release](https://img.shields.io/github/v/release/arcships/rutis-network?display_name=release&label=release)](https://github.com/arcships/rutis-network/releases/latest)
[![Quick checks](https://github.com/arcships/rutis-network/actions/workflows/checks.yml/badge.svg?branch=main)](https://github.com/arcships/rutis-network/actions/workflows/checks.yml)
[![Transport integration](https://github.com/arcships/rutis-network/actions/workflows/integration.yml/badge.svg?branch=main)](https://github.com/arcships/rutis-network/actions/workflows/integration.yml)
[![MIT license](https://img.shields.io/github/license/arcships/rutis-network)](LICENSE)

[Get started](#get-started) · [Choose a connection](#choose-a-connection) · [SDK compatibility](#sdk-compatibility) · [Version tags](https://github.com/arcships/rutis-network/tags) · [中文](README.zh-CN.md)

When you first deploy an application, you may not know every program it will need to work with. Some programs have to stay where the data is collected. Others run only while someone has a browser tab open. Some will be written after the application ships. If adding a capability means editing configuration in several places, those deployment files end up deciding which programs can work together.

rutis-network provides connection plugins for [rutis](https://github.com/arcships/rutis). They let an application establish, manage, and close connections while it runs. An application can start as a single process, then bring in another process in the same container, a remote compute service, or a program in a browser as the work requires. Each part keeps running where it belongs. The application can change which parts work together and grow into a cluster.

Baseline: rutis 0.26.0 (session protocol 5, plugin API 3, `rutis.json` format 1). 0.19.3 renamed the service to `rutis/sessions`; 0.20 changed unload order and gave a session its own writer thread; 0.21 made received functions asynchronous and changed error texts; 0.23 moved the session protocol to 5 (every end upgrades together; the WebSocket subprotocol is `rutis.5`); 0.25 added `rutis/sessions.open(far, { maxMessage })` and the mobile custom-link entry; 0.26 is additive (Rust minimum 1.98).

## How an application manages connections

Choose a connection plugin and configure which peers may connect. The application can load the plugin at startup or use `rutis/loader` to create and remove plugin instances at runtime. The plugin connects to the peer over the chosen network. Rutis opens a session over that connection, and the application can call the peer’s services by name. [Rutis sessions](https://github.com/arcships/rutis/blob/v0.23.0/docs/guide/nodes.en.md) · [Connection plugin guide](docs/guide/link-plugins.en.md)

Take a group of compute workers that will come online at different times. With Tailscale, you can decide up front which workers may join. Configure the host to discover nodes tagged `tag:rutis-worker` and each worker to accept hosts tagged `tag:rutis-controller`. Once the plugins are installed and the tailnet policy allows access, the host opens a separate session for each new worker it discovers. Renaming a worker preserves its connection. Removing its worker tag closes its session.

The operator maintains one admission rule. The application decides which service should handle each task. It can also turn on discovery when a task begins and remove that group of connections when the task ends. [Configure both ends and manage Tailscale connections](docs/design/04-link-tailscale.en.md)

## Choose a connection

| Your environment | How to connect |
| --- | --- |
| Two hosts connect over a WSS endpoint | Install the standalone Go dial and listen plugins. [WebSocket](link/websocket/README.md) |
| A Rust host connects into an E2B sandbox without inbound ports | Bridge the remote endpoint stdio stream over `envd` ConnectRPC with `rutis-link-e2b`. [E2B](link/e2b/README.md) |
| Two devices need end-to-end encryption over a direct connection or a relay | Configure one Go RCP row per device. [RCP device link](link/rcp/README.md) |
| Two Android apps on the same device share a signing key | Bind to a service over [Android Binder](link/binder/README.md) for calls in both directions. |
| Nodes already share a tailnet | Discover workers by tag or connect to one node by name. [Tailscale](docs/design/04-link-tailscale.en.md) |
| You have SSH access, or both ends can log in to the same VPS | Use the existing SSH endpoint or set up a reverse connection through the VPS. [SSH](docs/design/03-link-ssh.en.md) |
| A host can hand an approved document or Worker a port | Use [MessagePort](link/messageport/README.md) with a shared page endpoint in a Worker, iframe, Electron renderer or Android WebView. |
| A Swift app embeds a trusted web page | Connect the main frame with [WKWebView](link/webkit/README.md) and call page services from Swift. |
| Part of the application runs in a browser | Make calls in both directions between a page and a native host or another page. [WebRTC](docs/design/08-link-webrtc.en.md) |
| Two hosts can only dial out and have access to a cloud relay | Pair the hosts through a regional gRPC relay. [Deployment and failover](docs/guide/grpc-cloud.en.md) |
| Devices use an existing MQTT broker | Use the [MQTT 5 service](protocol/mqtt/README.md) to subscribe to readings, publish commands and receive device replies. |
| A Go cloud service already exposes a gRPC endpoint | Embed the plugin in the service and reuse its listener. [gRPC](docs/design/07-link-grpc.en.md) |
| An internal service already uses Cloudflare Tunnel | Connect through the existing named tunnel and Cloudflare Access. [Cloudflare Tunnel](docs/design/05-cloudflare-plugin-control.en.md) |
| A native application uses a standard QUIC library | Use mutual TLS and a reliable stream. [Native QUIC and standalone example](link/quic/README.md) |
| Each peer identifies the other by Peer ID | Use Go libp2p over a direct QUIC connection or a designated relay. [libp2p](docs/design/09-p2p-plugins.en.md) |
| You want to connect two local hosts or use an existing TCP forward | Connect with mutual TLS. [TCP](docs/design/06-link-tcp-integration.en.md) |
| LAN instruments report over unicast or multicast | Use the [UDP service](protocol/udp/README.md) to exchange raw datagrams with source addresses and reception times. |
| Multiple LAN members should form a ring, tree or mesh | Select neighbors from mDNS connection descriptions and assign one dialer per edge. [Go group plugin and ring example](group/peer/README.md) |

If you don’t know a peer’s address on the local network, use the DNS-SD/mDNS plugin to discover a service once its listener is ready. The connection plugin then verifies the peer and opens the session. [Discover and connect with mutual TLS](discovery/mdns/README.md) · [Discovery and network formation](docs/research/network-groups.en.md)

## Get started

To try rutis locally, run two hosts and call a service in one process from the other. If you already have a tailnet, try adding a worker and then removing it. To connect a different environment, use the connection plugin contract to build an adapter. [Two-host example](docs/design/06-link-tcp-integration.en.md#develop-and-load-the-tcp-plugins) · [Worker discovery](docs/design/04-link-tailscale.en.md#discover-workers-by-tag) · [Connection plugin contract](docs/design/01-link-plugin-contract.en.md)

Install the archive for your host’s OS and CPU, and use matching runtimes on both ends. [Install a prebuilt plugin](docs/guide/link-plugins.en.md#install-the-go-plugins)

### SDK compatibility

The modules release independently. These builds use session protocol 5 and plugin API 3. The last column identifies the host or test environment behind each entry.

| Module | Module version | rutis SDK | Host and test coverage |
| --- | --- | --- | --- |
| RCP | v0.2.2 | 0.26.0 | Rebuilt on the 0.26.0 SDK: the Go host plugins on the Go module and the Kotlin/Swift host adapters in the release workflow. Module vet and tests run in CI. |
| TCP, WSS, gRPC | v0.3.1, v0.3.1, v0.4.1 | 0.26.0 | TCP denies spent grants before signing; all three rebuilt on the 0.26.0 Go SDK. The integration suite runs on main. |
| SSH, Tailscale, Cloudflared, libp2p | v0.2.2, v0.3.1, v0.2.2, v0.2.2 | 0.26.0 | Rebuilt on the 0.26.0 Go SDK; SSH gains per-device revocation and relay-loss tests. |
| WebRTC | v0.3.0 | 0.26.0 | Adds a standalone page endpoint shared with MessagePort; Chromium and Pion expiry verified on two live connections. |
| MessagePort | v0.2.0 | JS 0.26.0, Kotlin 0.26.0 | Page endpoints connect to a reply-capable WebKit handler; the release workflow verifies both npm tarballs and the Android AAR. |
| WebKit | v0.1.1 | JS 0.26.0, Swift 0.26.0 | Rebuilt on the 0.26.0 SDKs. |
| Android Binder | v0.1.1 | Kotlin 0.26.0 | The release AAR is verified from isolated source bundles. |
| E2B | v0.2.0 | Rust 0.26.0 | fmt, clippy and tests run in CI; the release workflow publishes the crate to crates.io. |
| UDP, MQTT 5 | v0.1.1 each | 0.26.0 | Archives re-verified by the release workflow's host integration test on Linux amd64. |
| mDNS, peer group | v0.1.3 each | 0.26.0 | The peer group adds direct-ring RPC isolation tests; both rebuilt on the 0.26.0 Go SDK. |
| Shared lifecycle library | v0.2.1 | 0.26.0 | Rebuilt on the 0.26.0 Go SDK. |
| ADB, usbmuxd | v0.1.0 each | 0.26.0 | First releases: per-device USB forward management for Android (adb) and iOS (usbmuxd), wired through link/tcp; release workflow support added. |
| RCP | [v0.2.0](https://github.com/arcships/rutis-network/releases/tag/link/rcp/v0.2.0) | 0.25.1 | Go, Kotlin and Swift. All three pairs passed bidirectional RPC over direct and relay on desktop and the Android/iOS simulators. |
| RCP | [v0.2.1](https://github.com/arcships/rutis-network/releases/tag/link/rcp/v0.2.1) | 0.25.2 | Go, Kotlin and Swift passed 12 bidirectional RPC cases over direct and relay connections on desktop and the Android/iOS simulators, plus 8 revocation and restart cases. [Acceptance results](https://github.com/arcships/rutis-network/pull/112) |
| TCP, WSS, gRPC | v0.3.0, v0.3.0, v0.4.0 | 0.23.0 | Native rutis hosts on Linux with Go plugins. [Transport integration](https://github.com/arcships/rutis-network/actions/workflows/integration.yml) |
| Native QUIC | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/quic/v0.1.0) | 0.23.0 | rutis-host and an independent quic-go peer in both roles. Installed archives passed RPC tests on Linux and macOS (arm64 and amd64, with Rosetta on macOS amd64). Windows amd64 coverage was limited to archive and binary checks. [Results](https://github.com/arcships/rutis-network/issues/105) |
| WebRTC | v0.2.1 | 0.23.0 | Go/Pion and browser endpoints on Linux, Chromium and Firefox. [Integration suite](link/webrtc/web) |
| SSH, Tailscale, Cloudflared, libp2p | v0.2.1, v0.3.0, v0.2.1, v0.2.1 | 0.23.0 | Go adapters. See individual lifecycle results for the tested roles and external services. [Acceptance record](https://github.com/arcships/rutis-network/issues/47#issuecomment-7301167221) |
| MessagePort | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/messageport/v0.1.0) | JS 0.23.0, Kotlin 0.25.2 | Installed npm packages in a Chromium Worker and iframe and in Electron 45.7.0. The Android AAR and page packages passed on an Android 16 emulator with WebView 134. [Results](https://github.com/arcships/rutis-network/issues/106) |
| WebKit | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/webkit/v0.1.0) | JS 0.23.0, Swift 0.25.2 | Installed npm packages and SwiftPM sources in WKWebView on macOS and the iOS 26.5 simulator. [Results](https://github.com/arcships/rutis-network/issues/107) |
| Android Binder | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/binder/v0.1.0) | Kotlin 0.25.2 | Two separately installed apps used the release AAR on an Android 16 emulator. Verified duplex calls, permission denial and recovery after process death. [Results](https://github.com/arcships/rutis-network/issues/108) |
| E2B | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/e2b/v0.1.0) | Rust 0.25.0+ | Rust `rutis-link-e2b` crate verified with local mock E2B/envd integration tests (duplex RPC, chunked uploads, timeout renewal, cancellation, cleanup). [PR #134](https://github.com/arcships/rutis-network/pull/134) |
| UDP, MQTT 5 | [UDP v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/udp/v0.1.0) · [MQTT v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/mqtt/v0.1.0) | 0.23.0 | Before publication the Linux amd64 archives run [UDP unicast and multicast](protocol/udp/README.md) and [Mosquitto messaging and recovery](protocol/mqtt/README.md) tests. |
| mDNS, peer group | v0.1.2 each | 0.23.0 | Three native hosts on macOS using mDNS and TCP/mTLS. [Ring test](group/peer/test/ring.test.mjs) |
| Shared lifecycle library | v0.2.0 | 0.23.0 | Go library tested in its module and by the adapters. [Lifecycle tests](link/lifecycle) |

To work on the repository, run `make setup` at the root to install development dependencies, then `make check` for formatting, static checks, and fast tests.

<details>
<summary>Development checks</summary>

Push a `protocol/udp/vX.Y.Z` or `protocol/mqtt/vX.Y.Z` tag on a commit in the history of `main` to trigger a [device protocol release](.github/workflows/release.yml). Each release builds five archives, checks the module version, target and checksums, and runs the extracted plugin in a Linux amd64 host.

To rehearse a mobile release, run `scripts/package-mobile-link.sh link/webkit/v0.0.0-ci.1 /tmp/webkit-assets` on macOS or `scripts/package-mobile-link.sh link/binder/v0.0.0-ci.1 /tmp/binder-assets` with a clean Android emulator. Follow the [WebKit](link/webkit/README.md) or [Binder](link/binder/README.md) prerequisites first. Use a new output directory. The script packages committed files at `HEAD` and tests the extracted bundles. Pushing a `link/webkit/vX.Y.Z` or `link/binder/vX.Y.Z` tag on a commit from `main` runs the [release workflow](.github/workflows/release.yml). A suffix such as `-rc.1` creates a prerelease. Published assets must match on retry.

From the repository root, use Git, Make, Go with toolchain selection enabled, and a supported Node.js version (`^22.18.0 || ^24.11.0 || >=26.0.0`). Run `make setup` after checkout or a lockfile change to install the pinned formatter, the TypeScript development dependencies and the host used by the RCP integration tests.

| Command | What it runs |
| --- | --- |
| `make fmt` | Format tracked Go files with gofmt and tracked `.ts`, `.mts`, and `.mjs` files with Prettier. |
| `make fmt-check` | List files that need formatting and exit with an error if any do. Leaves source files untouched. |
| `make test` | Run Go short tests in each module and Vitest unit tests in each TypeScript package. |
| `make check` | Check formatting, run Go vet and strict TypeScript checks, then run the fast tests. |
| `make integration` | Run TCP, QUIC, WebSocket, RCP and gRPC host tests, MessagePort browser tests and WebRTC browser/TURN tests. Set `MDNS_TEST_INTERFACE` to include the three-host mTLS ring, or run it separately with `MDNS_TEST_INTERFACE=lo0 make integration-peer-group` on macOS. |

The root commands and Linux PR jobs use Go 1.27.4 from [.go-version](.go-version), including its gofmt. To use that toolchain for standalone commands in the same shell, run `export GOTOOLCHAIN="go$(cat .go-version)"` from the repository root. Each module's `go.mod` declares its minimum Go version for consumers. Checks for modules that depend on the TCP bridge use the checked-out bridge in a temporary Go workspace. For a single job, run e.g. `make go-check GO_MODULES=link/ssh` or `make typecheck ts-test TS_PACKAGES=link/webrtc/web`. Both packages provide `npm run test:delivery` for development reload and tarball installation.

After `make setup`, run `link/webrtc/web/node_modules/.bin/playwright install --with-deps chromium firefox` on Linux to install the browsers and their system libraries. TCP uses OpenSSL and the locked rutis host. WebRTC starts its own authenticated loopback TURN server. It tests bidirectional RPC over direct ICE and forced relay, loss and recovery of the relay, and in-flight calls during credential rotation.

On PRs, TCP and WebRTC changes select their respective suites. Changes to the Go TCP bridge or host fixtures used by WebRTC also select WebRTC. gRPC code, its TCP dependency and native host package changes select the gRPC suite. Peer-group, mDNS and TCP changes select the ring on macOS loopback. WebSocket and RCP changes select their respective host suites. TCP changes select both. Changes to shared CI or toolchain configuration and pushes to `main` run all suites. Docs-only PRs skip integration. [Integration workflow](.github/workflows/integration.yml)

</details>
