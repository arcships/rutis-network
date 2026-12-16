# Developing a connection plugin

[中文](link-plugins.md)

The default TCP policy uses mTLS. See the [#47 proposal for the nine link plugins](../design/47-link-admission.en.md) for paired plain TCP configuration, outer tunnel trust boundaries, authentication and rotation.

Match the host and language runtimes to the module’s build SDK in the [compatibility table](../../README.md#sdk-compatibility). The published modules use session protocol 5 and plugin API 3. A protocol 4 endpoint is rejected during handshake. [Migration guide](https://github.com/arcships/rutis/blob/v0.23.0/docs/migration-0.23.en.md)

| Component | Responsibility |
| --- | --- |
| Adapter | Reach the peer through a CLI, SDK or sidecar, check admission, manage heartbeat and reconnect, and hand over a fresh connection after each success. |
| Bridge | Preserve binary message boundaries and order, apply backpressure, hand each admitted connection to a session and handle closure and unload. |
| rutis session | Handshake, mount remote plugins and exchange services and events. The peer registers its ID in Hello. Imported plugin names have the form `<remote ID>:<plugin>`. |
| Application plugin | Consume services. A `<connection row>:<plugin>` row requests that the peer run a plugin. |

Admitting a peer grants trust in the identity it registers. Complete admission before handoff and close a denied connection. The adapter keeps certificates and tokens. A random port selects an address. Rust's Channel carries opaque messages with boundaries. Greeted provides the identity after handshake. [Channel](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/channel/mod.rs) · [Session and Greeted](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/session/plugin/mod.rs)

## Preparing service dependencies

From a checkout, run `node scripts/prepare-link-config.mjs --check rutis.json` to identify a link row and the service name missing from its `inject`. For a manifest written with just the service fields, use `node scripts/prepare-link-config.mjs --expand source.json > rutis.json` and start or reload the host with the generated file. Keep both files in the same directory for relative paths. The tool preserves existing injections and isolation labels, including those in nested row groups. Providers can appear after consumers. A manifest with an omitted or empty top-level `rows` array passes the check and keeps its original form on expansion.

For managed SSH, give the control and each signer an explicit shared string label in `isolate`, matching their provider rows. The expander adds a separate `go:link-ssh-signer` row per signer and removes its dependency from the transport. The main profile and its control can start while a standby signer is offline. Selecting that profile requires its isolated signer. When the signer arrives the selected profile connects, and removing a standby signer leaves the current session running.

## Go RCP

Standalone Go rows call `credentialService.acquire(linkId)` for Noise material and optional `wssRootsPEM`, `grantId` and `onlineUntil`. The default grant is the row's `linkId`. A WSS listener can call `tlsService.certificate(linkId)` for `{cert, key}` PEM bytes. Use Kotlin `RcpRow.run` / `serve`, or pass an `RCPRow` to Swift `RCPLink.run` / `serve`, to manage one device with revision-checked withdrawal, close, cursor history and unload. Kotlin `Grant` accepts `wssSocketFactory` and `onlineUntilMillis`. Swift `RCPGrant` accepts DER `wssRoots` and `onlineUntil`. [Local controls and cursors](../../link/lifecycle/README.md)

An embedded Go `Provider` can supply `Credentials.WSSRoots` for the carrier on each outgoing attempt. Register `rcp.PluginWithTLS(provider, serverCertificate)` to select a listener key pair from memory, by local link ID, on each full WSS handshake. The existing file-backed plugin remains available. Noise KK still authenticates the end devices on direct and relayed paths.

Use RCP when both devices pin each other’s public keys and session traffic must stay encrypted across a forwarding relay. One row owns one device session. A WebSocket link handles ordinary WSS endpoints, and the gRPC link supports cloud registration and routing. Android apps can own a link in a Kotlin coroutine and iOS apps in a Swift task. On rutis 0.25, pass the admitted channel to `RutisApp` with Kotlin `RcpHostLink` or Swift `RCPHostLink` to host services. [RCP configuration, credential refresh and failure behavior](../../link/rcp/README.md)

## Go native QUIC

Download the archive for your platform and `SHA256SUMS` from [QUIC v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/quic/v0.1.0). Verify the SHA-256 digest and place the executable from `plugins/go/` in the `runtimes.go.dir` configured for rutis-host 0.23.0. One binary provides both roles.

Use `go:link-quic-listen` and `go:link-quic-dial` to establish a bidirectional QUIC v1 stream at a UDP address. Both endpoints verify the certificate chain, and the dialer checks the server name. Provide `ca`, `cert` and `key` files or inject PEM bytes through an isolated `credentialService.acquire(role)`. Each admitted stream opens its own session through the TCP frame bridge. The adapter handles reconnection and uses certificates only for admission. [Configuration, controls and real host tests](../../link/quic/README.md)

## Android USB and ADB

[go:link-adb](../../link/adb/README.md) selects an authorized USB device from `adb devices -l`. Set the serial, `forward` or `reverse`, device port and mTLS files. Each row allocates a loopback port, confirms TCP OPEN admission and reconnects when the device returns. Unload removes only a matching mapping owned by that row.

## Android Binder

Download the AAR, source archive and `SHA256SUMS` from [Android Binder v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/binder/v0.1.0). Run `shasum -a 256 -c SHA256SUMS`. Place `rutis-binder-android-v0.1.0.aar` in the `libs` directory of each app signed with the same key. Follow the [setup guide](../../link/binder/README.md) to add the Kotlin SDK, coroutines and KSP dependencies. Extract `link-binder-v0.1.0-android.tar.gz` for the examples and instrumentation tests.

Protect the exported service with its own signature permission. Return `BinderEndpoint.binder` from `onBind`. Give each admitted peer a separate services-only `RutisApp` and stop it when the peer closes.

The client declares the permission and package visibility and passes an explicit `ComponentName` to `BinderLink`. The Kotlin SDK chunks large calls across 32 KiB frames. After a disconnect, use the newly provided service handle. Stop the app and close the link to unbind.

## Rust E2B sandbox

`rutis-link-e2b` launches a newline-framed stdio rutis endpoint inside an E2B-compatible sandbox, manages sandbox creation, periodic timeout renewal and cleanup over the E2B control API, and bridges `envd` ConnectRPC `process.Process/Start` + `SendInput` into a bounded `rutis_bridge::Channel` and `Session` (`rutis 0.25`). All endpoints and API keys are supplied by the caller. [Configuration, renewal and tests](../../link/e2b/README.md)

## Go WebSocket

Configure `credentialService` for WSS. The dialer calls `acquire(address)` per attempt. The listener reserves capacity and validates the Upgrade before `redeem(path, token)`. The issuer atomically redeems any single-use proof in this call and returns a public `grant` and optional `onlineUntil`. File-backed bearer uses the row-local grant `bearer`. Close anonymous WS by connection handle. [Local controls and cursors](../../link/lifecycle/README.md)

To supply TLS material from the host, set `tlsService` to a local service name. Declare the name in the link row's `inject` and give the link and provider the same `isolate` label for that name. The provider implements `material(role, address)` and returns PEM bytes. A WSS listener requests `{cert, key}` for its configured URL on each handshake. A WSS dialer requests `{ca}` for the destination URL on each attempt. Certificate chain and hostname verification still apply. Choose either this service or TLS files. The bearer service and the TLS service may share a name.

For an anonymous plaintext endpoint, configure both rows with `{"address":"ws://127.0.0.1:7443/rutis","anonymous":true}`. Any reachable peer offering `rutis.5` can compete for the listener's single slot. The dialer sends no bearer. Ping/Pong and session framing still apply. Set the address and host service isolation for the intended audience.

Install the independent Go plugin at both ends. One row listens for WSS and the other verifies its certificate and dials using the pair’s token. The built-in host transport is a wire interoperability reference. [WSS configuration and bidirectional RPC test](../../link/websocket/README.md)

## Go Tailscale

A standalone `tsnet` row obtains the join key from `credentialService.acquire(hostname, stateDir)` and keeps state in its configured store. Named and tagged sessions use the verified `StableNodeID` as the grant. Revocation targets that node. A known node key expiry bounds its connection. [Local controls and cursors](../../link/lifecycle/README.md)

An embedding host can register `tailscale.NewPlugin(enroll)`. For each tsnet row startup the callback receives its hostname, state directory and startup context and returns its enrollment key and optional `ipn.StateStore`. Keep each instance's state separate. System-daemon rows keep their existing login. Peer admission still checks the daemon's network map and WhoIs.

`go:link-tailscale` discovers tagged workers on the local tailnet and opens a TCP session to each. It also supports a single pinned peer. Both modes work with system tailscaled or an embedded tsnet node. A management plugin can create, reload and remove a row through `rutis/loader`. [Configure and manage a Tailscale link](../design/04-link-tailscale.en.md)

For independent terminal handoffs from one node, set `connectionPolicy: "independent"` on the listener. Configure `readinessService` to query the actual listening node’s readiness.

## Go SSH plugins

In SSH dial and reverse-listen profiles, `inner` accepts the TCP stream policy. Use `"inner":{"security":{"mode":"plain"}}` on both ends for gateway-only authentication. Status reports `endpointAuth: none`. For an invitation, put the TCP listener TLS identity and its invite admission policy in the reverse listener’s `inner`. Put the trusted server pin and the matching invite proof in the dialer’s `inner`. The forwarded stream completes the same TLS and admission exchange before either endpoint opens a session. Legacy `ca`, `cert` and `key` profiles continue to use inner mTLS.

Configure `signerService` in a profile to provide `publicKey(profile)` and `sign(profile, data, algorithm)`. The adapter verifies the returned SSH signature (`format`, `blob`) before use. Revoke the profile to end its gateway leg and forwards. Revoke an individual reverse mTLS client by `spki:<hex SHA-256>`, or close a forwarding stream by handle. [Local controls and cursors](../../link/lifecycle/README.md)

A profile may select `hostKeySHA256` with the complete OpenSSH `SHA256:…` fingerprint obtained from its trusted gateway administrator. Choose one of `knownHosts` and `hostKeySHA256`. All three roles verify that gateway before forwarding. A changed key yields `ssh-host-key-rejected` and stops redial. User key or agent authentication and the inner endpoint policy still apply.

`go:link-ssh-dial` reaches a target listener through SSH. To use a VPS relay, the receiving host can run `go:link-ssh-listen` to accept rutis sessions on a remote loopback bind or `go:link-ssh-tunnel` to forward incoming streams to an existing TCP service. Both endpoints dial the existing SSH port on the VPS. Each row provides its own configuration, start, stop, status and reconnect controls. [Host configuration, controls and tests](../design/03-link-ssh.en.md)

## Page endpoints and MessagePort

Download the two `.tgz` files and `SHA256SUMS` from [MessagePort v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/messageport/v0.1.0). Verify the digests and run the command below in the download directory. Applications with their own `sessions.open` provider can install just the transport archive.

```sh
npm install ./arcships-rutis-page-endpoint-0.1.0.tgz ./arcships-rutis-link-messageport-0.1.0.tgz
```

The [Electron main process](../../link/messageport/README.md) accepts `MessagePortMain` directly. Keep sandboxing and context isolation enabled in the renderer. For [Android WebView](../../link/messageport/android/README.md), also download and verify the AAR from the same release. Enable `servicesOnly` in both the Kotlin 0.25.2 app and the page endpoint.

For a Worker or iframe, attach a fresh, admitted port with `attachMessagePort(port, endpoint.sessions)`. Create one endpoint per session with `createPageEndpoint(id)` from `@arcships/rutis-page-endpoint`. The host checks the destination and closes the old link on navigation or teardown. WebRTC callers can keep importing the same function from `@arcships/rutis-link-webrtc`. [Build and install from source](../../link/page/README.md) · [Port protocol and browser tests](../../link/messageport/README.md)

## iOS USB and usbmuxd

[go:link-usbmuxd](../../link/usbmuxd/README.md) selects a trusted USB device by UDID on macOS. Each row manages its own loopback `iproxy`, mTLS and TCP OPEN. Device loss or child exit triggers fresh pairing validation and admission. Unload reaps only the row’s child.

## WKWebView

Download both npm packages, the Swift source archive and `SHA256SUMS` from [WebKit v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/webkit/v0.1.0). Run the following commands in the download directory, then add `link-webkit-v0.1.0/link/webkit` as a local Swift package.

```sh
shasum -a 256 -c SHA256SUMS
tar -xzf link-webkit-v0.1.0-swift.tar.gz
npm install ./arcships-rutis-page-endpoint-0.1.0.tgz ./arcships-rutis-link-webkit-0.1.0.tgz
```

Install one [Swift bridge](../../link/webkit/README.md) per view before loading the trusted page. Reserve the `rutis` handler and a dedicated user content controller. Configure the exact origin and the expected page ID. Only the main frame at that origin can open a session.

Import the modules as shown in the [page adapter example](../../link/webkit/web/README.md). Register services on `createPageEndpoint('page', { servicesOnly: true })` and pass its `sessions` to `attachWebKit`. Swift can publish updates before the page makes a call. Navigation closes that document's session. Await `bridge.close()` before discarding the view.

## WebRTC browser and native connections

Revoke the public `pairId` to interrupt negotiation or an active pairing. Use the Go row service or the browser's `link.lifecycle`. Call `link.unload()` when disposing the browser row. TURN renewal and route changes retain the current grant. Reauthorize and start the row to connect again. [Local controls and cursors](../../link/lifecycle/README.md)

A trusted signaling provider can add an RFC 3339 `onlineUntil` timestamp to the initial pairing grant. Both Pion and the browser stop the attempt with `online-expired` at expiry and check the deadline before application delivery. A signaling refusal produces `pairing-denied`. `expiresAt` keeps its negotiation meaning. A TURN renewal can omit `onlineUntil` or repeat the original value. Grant a new attempt to establish a new session authorization.

Pages can call rutis services on another page or a native host in both directions. The `go:link-webrtc` plugin and browser adapter support automatic connection, runtime controls, direct ICE paths and forced TURN. Pairing can use the application’s existing login. The example includes HTTP signaling and renews temporary TURN credentials on the existing session. [Build, configure, run and manage a link](../design/08-link-webrtc.en.md)

## Go libp2p

Standalone rows can use `credentialService.identity()` to obtain a marshaled libp2p private key in place of `keyFile`. The grant is the verified final Peer ID. Revocation closes its stream and rejects subsequent v2 streams before the positive acknowledgement. [Local controls and cursors](../../link/lifecycle/README.md)

Set `"confirmAdmission":true` on both rows to require `/rutis/link/2`. The listener checks the final Peer ID and reserves its slot before sending the `01` acknowledgement byte. The dialer waits up to ten seconds for it before `sessions.open`. Old rows keep `/rutis/link/1`. A confirmed row offers only v2, including on a circuit relay.

`go:link-libp2p` connects to one pinned peer over direct QUIC or a configured Circuit Relay v2 and mounts its stream as a session. Use Go 1.26 and rutis-host 0.23.0. [Build, configure and control the plugin](../design/09-p2p-plugins.en.md)

## Install the Go plugins

Each Go plugin has its own release tag. For the current releases, choose a `.tar.gz` for Linux or macOS (`amd64` or `arm64`), or a `.zip` for Windows (`amd64`). macOS archives use `darwin` in the filename. The Windows mDNS plugin supports browsing. DNS-SD publishing and interface-bound description HTTP require macOS or Linux. [Plugin releases](https://github.com/arcships/rutis-network/releases)

Download the archive for your host and the matching release’s `SHA256SUMS`. For example, to install TCP v0.1.0 on Linux/amd64, run the commands below in a new directory.

```sh
mkdir tcp-v0.1.0 && cd tcp-v0.1.0
gh release download link/tcp/v0.1.0 --repo arcships/rutis-network \
  --pattern 'link-tcp-v0.1.0-linux-amd64.tar.gz' --pattern SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf link-tcp-v0.1.0-linux-amd64.tar.gz
```

Place `plugins/go/link-tcp` in each host’s `runtimes.go.dir`. The archive includes a minimal dialer `rutis.json`. Set the address and mTLS file paths, then run `rutis-host run rutis.json`. For an existing host, merge the example row into its configuration.

With Go 1.24 or newer, install the same version outside the checkout. To use the bridge library, run `go get github.com/arcships/rutis-network/link/tcp@v0.1.0` inside your own Go module.

```sh
mkdir -p plugins/go
GOWORK=off GOBIN="$PWD/plugins/go" go install github.com/arcships/rutis-network/link/tcp/cmd/link-tcp@v0.1.0
```

To build from a checkout, run `go -C link/tcp build -o ../../plugins/go/link-tcp ./cmd/link-tcp` from the repository root.

To release a plugin, push its next module tag (for example, `link/tcp/v0.1.1`) on a tested commit from `main`. Only that tag triggers packaging. The Ubuntu runner cross-compiles the tagged plugin for all five targets and publishes the archives and a single `SHA256SUMS` file together. TCP archives include a sample `rutis.json`. gRPC archives include the host plugin under `plugins/go/` and the standalone directory and relay command under `bin/`. WebRTC archives include the browser module and type declarations under `browser/`. [Release workflow](../../.github/workflows/release.yml)

For a persistent Go connection, configure the listener’s port, trusted CA and client identity as below. With `reconnect: true`, this static row retries if the listener starts later, without a control service. A static Go dialer with the option omitted and the Node reference dialer each make one attempt. Managed Go dialers retry by default.

```json
{
  "runtimes": { "go": { "dir": "plugins/go" } },
  "rows": [{
    "id": "wire",
    "name": "go:link-tcp-dial",
    "config": {
      "port": 7443,
      "reconnect": true,
      "ca": "/path/to/peer-ca.pem",
      "cert": "/path/to/client.pem",
      "key": "/path/to/client.key"
    }
  }]
}
```

## Use connection controls from any rutis plugin language

Set `controlService` on the TCP row, for example `"office-tcp"`. To control the connection, add that name to the existing caller’s `inject` and map it to the same `isolate` label on both rows. The caller uses its own SDK to configure an endpoint, start or stop the transport, and read or wait for status changes. The TCP row can also start on its own with a configured port.

Managed dialers connect and retry by default. Changing a live endpoint closes the old transport before the dialer tries the new target. After an explicit stop, edits apply on the next start. The same plugin can mount a row with `rutis/loader`. A separate `go:link-tcp-attach` row delivers its control handle when the manager starts or restarts. To move `wire:<plugin>` rows to another peer, wait for the TCP row to unload, then create the new connection under the same row ID. [Host configuration, dynamic mounting and control API](../design/06-link-tcp-integration.en.md)

## TCP byte-stream bridge

Go and Node support `admission.mode` values `open`, `invite` and `enroll`. Enable `rutis-admit/1` at both ends and provision the server pin independently for first contact. In the issuer's private `grantDir`, name each grant `<lowercase SHA-256 of the high-entropy proof>.json`. Set `id`, `audience`, `operation`, RFC3339 `expiresAt` and optional `onlineUntil`. Match the listener's `audience`. The dialer's `proofFile` contains the original bytes. The listener commits `<digest>.spent` before replying. Processes serving the same issuer share a durable directory supporting hard links.

Set `issuerCert` and `issuerKey` on the issuer. Set an independently trusted `issuerCert`, the local `enrollmentKey` and a new `certificateOut` path on the enrollment client. Node enrollment invokes OpenSSL. Reconnect with the issued certificate to an mTLS `open` row configured with the same `grantDir` and `audience`. To withdraw enrollment permanently, remove its grant file and push the public `id` to active rows. The Go `credentialService.acquire(role)` returns `{ca, cert, key}` PEM bytes. The Node same-runtime `credentialService.acquire(host, signal)` returns the same fields and `lifecycleReceiver.attach(control)` receives row controls. Close anonymous connections by handle. [Local controls and cursors](../../link/lifecycle/README.md)

For TLS encryption without peer verification, explicitly set `"security":{"mode":"tls","verifyServer":"none"}` on the dialer. This mode accepts only ordinary session framing. Invitations and enrollment require authenticated TLS. mDNS advertises plain listeners as `rutis.tcp/v2`. To use one, enable discovery version 2, set `securityMode` to `plain` on the offer dial adapter, omit `serverName`, and point it at a plain TCP row. Version 1 remains legacy mTLS.

Go listeners accept `bindHost` as an IP literal and default to loopback. To admit any reachable peer, give both the Go or Node dialer and the Go listener `"security":{"mode":"plain"}` and a port. Go control status reports `securityMode`. For first contact with a trusted server fingerprint, configure the listener with `"security":{"mode":"tls","clientAuth":"none","cert":"server.pem","key":"server.key"}` and the dialer with `"security":{"mode":"tls","pin":{"algorithm":"sha256-spki","hex":"<trusted hex digest>"}}`. This TLS 1.3 listener accepts anonymous clients. Both dialers also support `dim-ed25519-sha256-160` for Dim fingerprints. Pin mismatch stops dialing. The plain segment carries plaintext and has no peer authentication. Place management services in a local isolate and expose only the intended services to anonymous sessions. Omit `security` and configure `ca`, `cert` and `key` for the existing mTLS mode.

After enrollment, reload the same listener row on the same port with `"clientAuth":"require"` and `"ca":"client-issuer.pem"` inside `security`. Only clients with a certificate trusted by that CA can open a session. For host-managed credentials, set the isolated `credentialService` on the row and put only `mode` and `clientAuth` inside `security`. At each handshake the listener calls `acquire("listen")` for PEM bytes: `cert` and `key` for first contact, plus `ca` to verify client certificates when required. Reloading with a new server key requires distributing its new pin before clients reconnect.

On the accepting host, use the same runtime configuration and a row named `go:link-tcp-listen`. Supply the server certificate and key and a CA dedicated to admitted clients. The listener binds to IPv4 loopback. The dialer accepts a DNS name, IPv4 address or IPv6 address in `host`. Port zero lets the listener choose and report a free port as `link/tcp listening 127.0.0.1:<port>`. Each verified client gets a separate session. Unloading the row closes the listener, pending TLS handshakes and admitted sockets. [Go adapters](../../link/tcp/adapter.go) · [Go bridge](../../link/tcp/bridge.go)

To discover the port automatically, use `go:tcp-offer-source` to observe the listener control and `go:tcp-offer-dial` to select a matching `rutis.tcp` v1 offer and configure a dedicated local dialer. Each TCP row holds its own CA, certificate and key. The receiving adapter supplies the locally expected server identity. [mDNS configuration and two-host example](../../discovery/mdns/README.md)

For multiple members, inject the local mDNS observation service into `go:peer-group` and point each TCP offer adapter at the group’s output. The topology selects outbound descriptions and the TCP row verifies the expected peer. [Topology configuration and three-host ring](../../group/peer/README.md)

Run the checks below from the repository root. Integration tests use Node ≥22.18, npm, OpenSSL and a Unix host with control-socket support. They build the Go binary, start real rutis hosts and call a remote service through both the Go dialer and the single-dial TypeScript reference. The Rust example uses Cargo. [TypeScript reference](../../link/tcp/dial.ts) · [Host tests](../../link/tcp/node/test/hosts.test.mjs)

```sh
go -C link/tcp test -race ./...
npm ci --prefix link/tcp/node
npm --prefix link/tcp/node run typecheck
npm --prefix link/tcp/node test
cargo test --locked --manifest-path examples/rust-listen/Cargo.toml
```

Set `"reconnect": true` in the dial config for a persistent row. A port-only dialer verifies `localhost`. An explicit `host` defaults to verifying that name or IP. Set `servername` to the expected DNS name on the peer certificate when forwarding a different service to loopback. Each attempt rereads the key and certificates, including after rotation. A disconnect starts a fresh session and a fresh frame stream. A temporary failure prints, for example, `link/tcp 127.0.0.1:7443 ECONNREFUSED (retry in 500ms)`. Certificate rejection waits 30 seconds. Removing the row cancels the retry and releases its socket. See the [TCP design](../design/06-link-tcp.en.md) for the state and framing rules.

TCP accepts empty frames and carries up to 16 MiB per frame. On 0.23.0, applications can send a large value in successive chunks on one session and reassemble them in order. Leave room for encoding and metadata in each message. The integration example transfers 17 MiB using chunks of up to 4 MiB. Transparent chunking of a single large call depends on `sessions.open` exposing the frame limit. [Chunked echo example](../../link/tcp/node/test/fixtures/large.mjs) · [Upstream issue](https://github.com/arcships/rutis/issues/1411)

## Reverse tunnels

The service machine runs the rutis listener and the forwarding client. The relay runs the forwarding server and exposes a loopback port to the rutis dialer. Point the dial row at that forwarded port and keep verifying the service machine's TLS certificate. A tunnel credential controls tunnel creation. The application listener verifies each incoming client's certificate even when another local process reaches the forwarded port.

| Route | How to use it |
| --- | --- |
| frp | Run `frps -c link/tcp/tunnels/frps.toml` on the relay and `frpc -c link/tcp/tunnels/frpc.toml` on the service machine. Both configurations are runnable on one machine. Both processes need `FRP_CONTROL_PORT`, `LINK_FORWARD_PORT` and `FRP_TOKEN_FILE` (a private file containing the same random token on both sides). frps needs `FRP_CERT_FILE` and `FRP_KEY_FILE`; frpc needs `FRP_CA_FILE` and `LINK_LISTEN_PORT`. These examples bind the control and forwarded ports to loopback. For a separate relay, set the control bind address, client server address and expected TLS server name to the intended private route. Keep `proxyBindAddr` on loopback for a dialer on the relay. [frps](../../link/tcp/tunnels/frps.toml) · [frpc](../../link/tcp/tunnels/frpc.toml) |
| SSH remote forwarding | On the service machine run `link/tcp/tunnels/ssh-reverse.sh ~/.ssh/config relay 17443 7443`. Configure the relay alias, authorized user key and trusted SSH host key first. Leave `GatewayPorts no` on the SSH server. The dialer on the relay connects to port 17443, which forwards to the local listener on port 7443. Port zero requests a relay-assigned port. [OpenSSH wrapper](../../link/tcp/tunnels/ssh-reverse.sh) |
| rathole / ngrok | A rathole service maps its server bind address to the client listener using a service token and protected transport. An ngrok TCP endpoint uses an account token and provider access policy. A public endpoint makes the forwarded port reachable by external clients. Retain application-level mutual TLS and restrict the ingress. |

To run both real tunnel tests, put `frpc`, `frps` (tested with 0.72.0), `ssh` and `ssh-keygen` on PATH. The tests use `/usr/sbin/sshd` by default, or the executable in `SSHD`. The local user must be able to run a test daemon. No external accounts are required. Each test creates temporary keys and a loopback relay, starts two rutis hosts and verifies the reply to a remote service call. From the repository root:

```sh
npm --prefix link/tcp/node run test:tunnels
```

## Handoff in TypeScript and Python

Declare `rutis/sessions` in the plugin's `inject`. Calling `open(far)` mounts a child session and returns `near`. Messages can flow at this point. The handshake can still fail. Python uses the same callbacks. [Service implementation](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/session/plugin/open.rs)

| Direction | Call and completion |
| --- | --- |
| Session to network | The session waits for `far.send(bytes)` before sending again. `far.close(why)` releases the connection. |
| Network to session | Await `near.receive(bytes)` for each complete message to enter the queue. Call `near.end(why)` once when the network ends. |

Once the adapter has verified the socket, its plugin can attach it in `apply`:

```ts
ctx.effect(() => { socket.destroy() })
const link = await openTcp(socket, ctx.use('rutis/sessions'))
link.done.catch(reportTransportError)
```

The Node SDK invokes the cleanup function passed to `effect` directly at unload. Register it once. Cleanups run sequentially in reverse order. In 0.21 remote callbacks default to asynchronous. Await the write and the receive queue. The reference writes one frame at a time up to 16 MiB, including valid frames larger than 4 MiB. This bounds the bridge's in-flight write. The 0.23 `open(far)` service uses an unbounded session outbound queue. Deployments requiring an end-to-end memory bound should use the Rust API to set `outbound_limit`. [TCP bridge](../../link/tcp/bridge.ts)

## Rust listener and replacement

```rust
let view = ctx.plugin(Session::new(admitted_channel));
(&view).await?;
```

For replacement, call `Session::handshake(&ctx, admitted_channel).await?` and read `greeted.id()`. The example keeps the mounted handle by ID. After a successful greeting it marks the old connection for replacement and waits for the old session and its children to unload. The old channel closes with `Close::Replaced` before the new session mounts. A failed handshake leaves the previous session live. The example handles admitted channels serially. Concurrent listeners can handshake in parallel and serialize replacement by ID. To set an explicit outbound bound, use `Session::new(channel).options(options)` or `Session::handshake_with`. [Listener implementation](../../examples/rust-listen/src/lib.rs) · [WebSocket admission and dial example](../../examples/rust-listen/tests/loopback.rs)

The non-Rust 0.23 service returns only receive and end. The first session under a connection row registers its addressing handle. Listeners requiring same-ID replacement use Rust. Keep SSH principals, certificate subjects and session payloads out of the bridge's identity handling.

## Transport and failure conformance

| Condition | Observable behavior |
| --- | --- |
| Short reads, coalesced messages, empty frames | Read a 4-byte big-endian length and exactly that many bytes. Deliver complete messages in order. A newline-framed pipe uses the format agreed with its peer. |
| Oversize or truncated input | Reject lengths over 16 MiB with `frame-too-large` before allocating the payload. EOF within a frame fails with `truncated-frame`. Both close the connection and release the session. |
| Slow peer | The send promise settles when the socket write finishes. The reader awaits receive before handing over the next message. A new connection starts a fresh frame stream without replay. |
| End or unload | EOF at a frame boundary calls `end({kind:'done'})`. Ending either direction closes the entire channel. Session or parent unload closes the socket. Repeated cleanup has no side effects. |
| Admission, naming and replacement | Denied admission creates zero sessions. The session names remote plugins by Hello ID. An admitted connection with a failed handshake leaves the old session live. Same-ID replacement affects only the old session for that ID. |
| Reconnect | The adapter retries from 0.5 seconds, doubling up to 30 seconds and resetting after 60 seconds connected. A known admission rejection retries every 30 seconds. A known protocol mismatch stops. Non-Rust adapters lack a structured session handshake result and use transport backoff for unknown disconnects. |

The rutis close reasons are `done`, `replaced` and `rejected` with a reason. TCP carries EOF. WebSocket can carry 4002 or 4003. Diagnostics identify the connection row, address and error code. Credentials stay in the adapter. Match rutis errors by `code` and `data`, for example `not-declared` with `data.service`. The single-dial example prints transport errors as `link/tcp 127.0.0.1:<port> <code>`. The cross-language suite is tracked in [issue #10](https://github.com/arcships/rutis-network/issues/10).

## Cloudflare Tunnel for rutis 0.23

The standalone row accepts a `credentialService`. Connectors call `tunnelToken(ref)` and Access calls `accessToken(ref, hostname)` for `{id, secret}`. Revoke a `credentialRef` to interrupt its child processes. File-backed roles use `connector` or the target hostname. The outer row tracks children and the inner row tracks its sessions. [Local controls and cursors](../../link/lifecycle/README.md)

Embedders register `cloudflared.NewPlugin(CredentialProviders{…})`. A connector row can specify `credentialRef` for `TunnelToken(ctx, ref)`. An Access profile can specify its own `credentialRef` for `AccessToken(ctx, ref, hostname)`. Choose the reference or credential files for each source. The next child acquires current values and receives only its role's environment variables. To rotate an already-running child, stop and start its row.

Build `go:link-cloudflared` with Go 1.24 or later and install the official `cloudflared` executable on each host. One connector row uses a named tunnel token file, and one dial row runs a local Access TCP forwarder with service token files. The built-in WebSocket rows can connect across that forwarder. The optional #16 TCP rows add end-to-end mTLS. Isolate each management service on its row and its local caller. [Two-host configuration and Go service example](../design/05-cloudflare-plugin-control.en.md)

From the repository root run `go -C link/cloudflared test -race ./...`. For the account-free integration test on Linux or macOS, set `RUTIS_HOST` to the absolute path of rutis-host 0.23.0 and put `cloudflared` on PATH. Set `RUTIS_TCP_PLUGIN` to the absolute path of the compiled #16 binary to test mTLS and verify that after a forced Cloudflared manager exit, its replacement reclaims the running TCP row and restores RPC. Run `go -C link/cloudflared test -race -count=1 ./...`.

## A device plugin and a plugin embedded in a Go cloud service

Use `RegisterBearer(server, verifier)` on a server-authenticated TLS ingress. The verifier returns a public grant and online deadline before the admission header is sent. The client reads its scoped bearer through `credentialService.acquire(address)` and verifies the server with its configured TLS trust roots. `Endpoint.BindManaged(row, name)` publishes server-side controls. Close an anonymous h2c stream by handle. [Local controls and cursors](../../link/lifecycle/README.md)

For host-provided TLS, set `tlsService` and declare it in the row's `inject` with a matching `isolate` on the provider. The client calls `material("dial", address)` for each direct, directory or regional connection. Return `{ca, cert, key}` PEM bytes for mTLS, or `{ca}` for server-authenticated TLS with a bearer. A bearer provider implements `credentialService.acquire(address)`; cloud clients request it for the directory on resolution and registration refresh. Regional probes and tunnels receive their own TLS material. The directory bearer stays at the directory. Directory bearers support up to 16384 bytes and direct bearers up to 4096 bytes. A host can withdraw a token by returning an empty string or an RPC error with code `credential-revoked`. On one temporary acquisition failure, an admitted cloud client presents its last confirmed bearer to the directory for identity and expiry verification. Directory denial, host withdrawal, two consecutive acquisition failures, or failure to confirm the previous bearer with the directory ends the stream.

For an anonymous h2c ingress, create `server, endpoint := grpclink.NewPlainServer()`, bind the endpoint to its row and serve it on a dedicated listener. This server registers only `Tunnel`. Configure the matching client with `{"address":"127.0.0.1:7443","plaintext":true}`. Any reachable client may occupy the slot and access services exported to that session. The dialer waits for the admission header. Cloud directory settings and TLS credentials are rejected for plaintext.

The device calls `jobs.submitJob` on the cloud plugin. That plugin submits the job to the application's in-process scheduler and calls the device's progress callback over the same gRPC stream. The cloud service also serves its ordinary gRPC health RPC on the same port. Unloading just the embedded plugin withdraws the rutis service while the scheduler and health RPC keep running. [Cloud application and embedded plugin](../../link/grpc/example/cloud/main.go) · [Device plugin](../../link/grpc/example/device/main.go)

For an existing Go service, call `grpclink.Register(server, clientDNSName)` before starting the application's gRPC server. Configure mTLS and set both gRPC message size limits to `grpclink.MaxWireSize`. The plugin declares `rutis/sessions` in `Inject` and calls `endpoint.Bind(row)` in `Apply`. The application owns its listener and certificates. One bound endpoint admits one active device whose verified certificate matches the configured name. The device can mount the `go:link-grpc` row or embed `MountClient` and call the returned client's `Start`, `Stop` and `Status` locally.

When shutting down the cloud service, call `endpoint.Drain(ctx)` before `server.GracefulStop()`. Drain permanently closes that endpoint to new devices, closes the active tunnel, and waits for rutis session cleanup. If the wait times out, call Drain again to wait for completion. Other RPCs on the server remain available during the drain. Routine plugin unloads unbind the endpoint automatically and allow the plugin to bind again.

Build the examples from this repository with Go 1.26 or later. Each example has its own rutis 0.23.0 project. Set the PEM paths in the [cloud configuration](../../link/grpc/example/cloud/rutis.json) and [device configuration](../../link/grpc/example/device/rutis.json) to a trusted CA and the respective certificate/key pair. The example uses the certificate DNS names `cloud.test` and `device.test` and a loopback listener. For separate machines, select a reachable cloud bind address and device destination.

```sh
go -C link/grpc build -o example/cloud/plugins/go/cloud-service ./example/cloud
go -C link/grpc build -o example/device/plugins/go/device ./example/device
go -C link/grpc build -o example/device/plugins/go/link-grpc ./cmd/link-grpc
```

Run `rutis-host run link/grpc/example/cloud/rutis.json` and `rutis-host run link/grpc/example/device/rutis.json` in separate terminals. Run `rutis-host call --config link/grpc/example/device/rutis.json device.submit '"build"'` on the device. On a fresh service the reply contains `{"id":"job-1","progress":"job-1 queued"}`. To exercise the two hosts with generated certificates on macOS or Linux, set `RUTIS_HOST` to the absolute path of rutis-host and run `go -C link/grpc test -race -count=1 ./...`.

Each admitted stream carries one session, with one rutis message per protobuf frame (up to 16 MiB). The device retries a disconnect with 0.5–30 s backoff. If the cloud returns `PermissionDenied` or `Unauthenticated`, including on an established tunnel, the device records that code and retries after 30 s. Each reconnect rereads the device's CA, certificate and private key. If a rotation temporarily leaves the certificate and key out of sync, retries continue with backoff. An interrupted job call may already have reached the scheduler. The link reconnects without replaying it. The Go 0.23 session API does not expose peer IDs to the listener or a total outbound queue limit. [Wire contract](../../link/grpc/wire/link.proto)


## Cloud links for outbound-only hosts

Mount a `go:link-grpc` row at each end and configure the same tenant-scoped pair with reciprocal targets. A directory authenticates both hosts, assigns an allowed region and issues admission tickets. The relay forwards the two streams. A worker can run a plugin mounted remotely with `wire:go:worker-jobs`. [Deploy a two-region relay and run the worker example](grpc-cloud.en.md)
