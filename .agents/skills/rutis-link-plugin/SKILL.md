---
name: rutis-link-plugin
description: Use when extending the rutis link layer — adding a connection plugin or adapter for SSH, Tailscale, Cloudflare Tunnel, gRPC, ADB/usbmuxd, iroh/libp2p/WebRTC, frp/rathole, a cloud relay, or any other way of reaching a far end. Covers the link-layer contract, adapter vs bridge, admission vs identity, framing, `rutis/sessions.open(far)`, lifecycle, tests, and the anti-patterns that would couple authentication or identity into the session layer. Any language; the core does not change.
---

# Adding a link plugin to rutis

rutis (https://github.com/arcships/rutis) is a plugin host with a Rust core and plugins in several languages. A **link plugin** (also called a connection plugin) is how a rutis host reaches a far end: a language runtime, another rutis, a device app, a cloud service.

This skill is written against **rutis 0.26.0** (2026-12-23): session protocol 5, `rutis.json` format 1, plugin API 3. When the host is older, check the version notes below; the extension point itself has not changed since 0.19.

Reference material is in `references/`:

| File | Contents |
| --- | --- |
| `references/link-plugin-api.md` | `rutis/sessions.open(far)` / `Session::new(channel)`, `Far` / `Near`, close, lifecycle |
| `references/scenarios.md` | Which adapters fit which user scenario; candidate landscape and priority |
| `references/checklist.md` | Test matrix and review checklist |

Keep one sentence in mind: **the link layer owns admission, reachability, framing and lifecycle; it does not own identity.** The far end registers its id in the session `Hello`; rutis trusts that registration. The session layer has no credentials and no authentication.

## 0. Version notes that change the contract

| Version | Change | What a link plugin does |
| --- | --- | --- |
| 0.23.0 | The session protocol goes to 5: every end upgrades together, endpoints must match, chunking (`chunked`) arrives, the WebSocket subprotocol is `rutis.5` | Upgrade hosts and all language runtimes together; the link still must not parse the session. If your adapter fixes a WebSocket subprotocol, use `rutis.5`; `rutis.4` is refused as an old dialer. The Go TCP bridge enforces 16 MiB per message |
| 0.19.3 | `sessions` / `loader` renamed to `rutis/sessions` / `rutis/loader`; the old names are not kept | `inject: ['rutis/sessions']`, `ctx.use('rutis/sessions')`; the failure is `declare rutis/sessions in inject` |
| 0.20.0 | Unloading runs one reverse stack, one entry at a time; a cleanup cannot register another cleanup or wait for one | Register the adapter close once in `apply` / `ctx.effect`; do the whole cleanup in that one entry |
| 0.20.0 | A session sends on its own writer thread; `SessionOptions::outbound_limit` is a host option, unbounded by default; `rutis/sessions.open(far)` uses the default | Bound the link plugin's own send queue; do not rely on the session to apply a limit. `far.send` may block its session's writer, not the process |
| 0.21.0 | A received function is asynchronous by default (Promise in TS/Bun, awaitable in Python) | `far.send` / `far.close` may return a promise; the session awaits `send`, so async transport backpressure works. `near.receive` is awaited |
| 0.21.0 | Error texts changed; codes and `data` keys are the contract | Match `error.code`, not the sentence. `bad-value` carries `data.reason` (`non-finite`, `cycle`, `too-deep`, `type`, `tag`, `limit`); a result that does not decode is `bad-result` |
| 0.25.0 | `rutis/sessions.open(far, { maxMessage })` declares the channel's per-message limit; oversized calls ride protocol-5 `chunk` frames when both ends declare `chunked` (all seven runtimes do); the old `open(far)` is unchanged | Declare `maxMessage` for the channel you hand over instead of relying on the transport's own rejection; the session's outbound queue is still not boundable from `open` (O2) |
| 0.26.0 | Additive: optional in-process observability, `rutis-ops` / `rutis-ffi` and embedded Host SDKs; the minimum Rust version is 1.98 | Nothing to change for a link plugin; a Rust link built against this repository needs rustc 1.98 or later |

## 1. Decide whether it is a link plugin

A link plugin produces a **message channel** to a far end. It is not:

- an application plugin that happens to use the network (a remote-control plugin, a screen/input service, an HTTP client);
- a session-layer feature (remote plugin naming, services, events, lifecycle);
- a core trait. 0.19 removed `Transport`, `LinkPlugin` and `ChannelInfo`; do not bring them back. The extension point is a normal plugin calling `rutis/sessions.open(far)` (or Rust `Session::new(channel)`).

Ask: **does this thing give a bidirectional, reliable, ordered message stream (or a byte stream I can frame), and is it responsible for admitting the connection?** If yes, it can be a link plugin. If it gives IP packets, put TCP (and framing) inside the plugin. If it is a remote-control protocol (RDP/VNC/SPICE/RustDesk), it is usually an application plugin, not a link plugin.

## 2. Choose the adapter shape

A link plugin has two parts; keep them separate:

```text
link plugin (any language)
  ├─ adapter: SSH / Tailscale / Cloudflare / gRPC / ADB / WebRTC / frp / iroh / …
  │    reachability + admission, gives a stream
  └─ bridge: framing + rutis/sessions.open(far) + lifecycle
```

| Adapter shape | Examples | What the adapter gives | What the bridge does |
| --- | --- | --- | --- |
| Direct stream | TCP, Unix socket, pipe, WebSocket, QUIC, WebTransport | bytes or messages | frame if bytes; `open(far)` |
| Overlay network | Tailscale/Headscale, ZeroTier, Nebula, NetBird, WireGuard, EasyTier, OpenZiti | TCP over the overlay | frame; `open(far)` |
| Reverse tunnel | SSH `-L`/`-R`, Cloudflare Tunnel, frp, rathole, ngrok, bore, chisel | local or public TCP | frame; `open(far)` |
| P2P library | iroh, libp2p, WebRTC data channel | QUIC stream / data channel | frame if bytes; `open(far)` |
| Cloud link | gRPC bidi stream, cloud relay | messages | `open(far)` per stream |
| Mobile device | ADB `forward`/`reverse`, usbmuxd/`iproxy` | local TCP | frame; `open(far)` |

The independent Go WSS link lives in `link/websocket`. The host WebSocket implementation provides an interoperability reference for its tests. The first reference adapter is localhost TCP (#6), and plain HTTP request/response is not a link — HTTP only carries a WebSocket upgrade or gRPC.

Any language works. Pick the cheapest implementation that fits the target language:

- shell out to the vendor CLI and use stdio or a loopback TCP port;
- use the vendor SDK/library;
- run a small sidecar (for example a Go `tsnet` sidecar) and connect to it over loopback.

This repository’s Go adapters use `tcp.Open` from `link/tcp/bridge.go`. The #11 TypeScript reference uses `openTcp`. Share the bridge within each language. Do not reimplement framing and lifecycle in every adapter.

## 3. Admission is the adapter's job

Decide how the adapter admits a connection **before** any session exists:

| Adapter | Typical admission |
| --- | --- |
| SSH | host key + user key / agent / `authorized_keys` |
| Tailscale | tailnet ACL / device identity |
| Cloudflare Tunnel | Cloudflare Access service token / WARP identity |
| gRPC | mTLS, OAuth/JWT, API key |
| ADB | ADB key + device authorization |
| usbmuxd | iOS trust / pairing |
| frp/rathole/ngrok | tunnel token / TLS / provider auth |
| iroh/libp2p/WebRTC | endpoint key / DTLS identity / app token |

If admission fails, close the connection and do not call `open`. Never pass a token, certificate, Tailscale identity or SSH user into the session layer.

**Identity is not admission.** After the connection is admitted, the far end says who it is in the session `Hello` (`endpoint`). rutis uses that id to name remote plugins (`<id>:<plugin>`) and trusts it. Do not add a `peer` parameter to `open`, and do not try to pass the adapter's identity into session naming.

## 4. Normalize the stream to messages

`Channel` / `Near` carries messages with boundaries. If the adapter gives bytes, frame them in the bridge:

- length-prefixed framing is preferred. Newline framing is also valid: the session JSON codec escapes newlines inside strings and emits none between tokens, so `pipe::framed`-compatible transports use newline framing. Choose one per far-end contract; never mix them.
- set and enforce a maximum message size (the bridge's own policy; the WebSocket transport defaults to 16 MiB).
- preserve order and backpressure; do not buffer without bound;
- map close and EOF to `near.end`; the session has **no half-close**, so EOF in one direction ends the whole connection and closes both directions exactly once;
- do not parse or rewrite the session protocol; the bridge is transport, not a second session layer.

A length-prefixed frame is a **4-byte** big-endian length followed by exactly that many bytes. Reject a length over the limit before allocating it. Do not use a self-describing format: the session already carries JSON values inside the message.

## 5. Mount the session and bind its lifecycle to the channel

Rust:

```rust
let channel = adapter.connect(&config).await?;
let session = ctx.plugin(Session::new(channel));
// The session ends when the channel ends; reconnect is this plugin's decision.
```

Other languages:

```ts
// TCP adapter example. openTcp is the reference in link/tcp/bridge.ts.
export default definePlugin({
  name: 'link-tcp',
  inject: ['rutis/sessions'],
  async apply(ctx, config) {
    const socket = await adapter.connect(config) // admission is complete
    ctx.effect(() => { socket.destroy() })
    const link = await openTcp(socket, ctx.use('rutis/sessions'))
    link.done.catch(reportTransportError)
  },
})
```

- One channel = one session. If the far end has several connections, open one session per connection.
- `Channel` closes → session unloads; session unloads → close the channel. Do not create a second lifecycle for identity or authentication.
- Reconnect/backoff lives in the link plugin, not in the session. The session never reconnects.
- Register the adapter cleanup once, in `apply` / `ctx.effect`. Since 0.20, a cleanup cannot register or wait for another cleanup.
- Since 0.20, a session has its own writer thread and an unbounded outbound queue by default. Rust sets `Session::options(SessionOptions { outbound_limit: Some(bytes) })`; since 0.25 non-Rust `open(far, { maxMessage })` can declare the channel's per-message limit, but the session's outbound queue is still not boundable from `open`, so a bridge-side queue does not bound the session queue. Treat that as a blocking API gap for production non-Rust links (O2).
- Heartbeat belongs to the adapter (SSH keepalive, WebSocket ping, gRPC keepalive, Tailscale's own); the bridge does not invent a generic heartbeat frame. A failed heartbeat closes the connection and maps to `near.end`.

**Listen-side replacement.** In Rust, `Session::handshake(&ctx, channel).await` gives `Greeted::id()` before mounting; this is how `rutis-host/listen` unloads an older session of the same far id first, closes it with `Close::Replaced` (4002), then mounts the new one. In other languages, `rutis/sessions.open(far)` returns only `{ receive, end }` as of 0.26.0 and does **not** expose the far end's id, so a non-Rust listen bridge cannot implement same-id replacement without parsing the session protocol (forbidden).

Do not write "two connections from the same far id coexist": `session_key(row)` is first-wins, so a second session under the same row registers no handle and `<row>:<plugin>` only addresses the first. A listener that needs replacement must be Rust. O1 (handshake result: id plus structured `code`/`data`) and O2 (outbound limit through `open`) are blocking API gaps, not optional optimizations. Without O1, non-Rust also cannot tell an auth rejection from a protocol mismatch; it falls back to transport backoff.

Do not guess the id from the adapter (SSH user, tailnet node, token): that is admission identity, not the far end's `Hello` id.

## 6. Test the contract, not the vendor

Use a fake `Far` / `Near` or a local echo for the bridge:

- [ ] message boundaries and order survive;
- [ ] maximum message is enforced; over-limit closes cleanly;
- [ ] backpressure: a slow receiver does not grow memory without bound; an async `send` is awaited; Rust sets `outbound_limit`;
- [ ] close/EOF: far end closes → `near.end`; near end ends → far end closes; no half-close protocol;
- [ ] remote `Hello` id → `<id>:<plugin>` naming;
- [ ] listen: multiple connections; same-id replacement only in Rust (non-Rust unsupported);
- [ ] admission failure happens before `open`; no session is created;
- [ ] session unload does not leave the adapter connection open;
- [ ] no token/credential appears in session code or output.

Then test the real adapter separately (SSH/Tailscale/Cloudflare/etc.) with a local or fake service; do not make CI depend on a public account.

## 7. Document what the user sees

Write a short section in **this repository's** `docs/guide/link-plugins.md` (and the `.en.md` counterpart):

- what the adapter needs installed/configured (SSH server, Tailscale, `cloudflared`, ADB, relay);
- admission method and what is *not* passed to rutis;
- how to configure the plugin (address, mode, credentials source);
- normal output and error output, using codes where the text is not stable (0.21 changed almost every sentence);
- reconnect/backoff and listen replacement;
- security boundary (public ingress? relay? DERP? token scope?).

## Anti-patterns

- ❌ Adding `peer`, `token`, `credential` or `identity` to `rutis/sessions.open`.
- ❌ Making the session layer authenticate, or know about Tailscale/SSH/Cloudflare.
- ❌ Reintroducing `Transport`, `ChannelInfo.peer`, `Identity` / `Admission` in the core.
- ❌ Making the link plugin Rust-only; it is a normal plugin, any language.
- ❌ Treating RDP/VNC/SPICE as a generic link; they are application protocols. Use RDP DVC / WebRTC data channel / ADB only as the specific exception.
- ❌ Putting reconnect, listen replacement or transport errors into the session.
- ❌ Hard-coding a vendor as a rutis dependency; keep it an adapter.
- ❌ Matching on error text (0.21 changed it); match `error.code` and the keys of `error.data`.
- ❌ Registering a cleanup from a cleanup, or waiting for another cleanup (0.20 unload order).
- ❌ A cross-link `links` manager, global `connect` service, cross-link registry or central credential store; composition is row + session + service name.
- ❌ Presenting a bridge-side queue as a bound on the session's outbound queue; non-Rust `open(far)` cannot set `outbound_limit` (`maxMessage` since 0.25 is a per-message limit, not a queue bound).
- ❌ Treating plain HTTP request/response as a link.

## References

- `references/link-plugin-api.md` — `rutis/sessions.open`, `Session::new`, `Far`/`Near`, close.
- `references/scenarios.md` — scenario → adapter choice; candidate landscape; T1/T2/T3.
- `references/checklist.md` — test and review checklist.
- rutis repository (0.23.0): `docs/guide/plugin-api.md` (your own connection), `docs/guide/nodes.md`, `docs/design-remote-session-2026-10-28.md`, `docs/design-protocol-channel-decoupling-2026-10-03.md`, `crates/rutis-bridge/src/channel/mod.rs`, `crates/rutis-bridge/src/session/plugin/mod.rs`, `crates/rutis-bridge/src/session/plugin/open.rs`.
