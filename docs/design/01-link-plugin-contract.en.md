# Link plugin contract: design

This contract was finalized on 2026-11-26 against rutis 0.21.0, session protocol 4, `rutis.json` format 1 and plugin API 3. The Go implementation and interoperability tests now target rutis 0.23.0 and session protocol 5. [TCP design](06-link-tcp.en.md)
Issue: [#1](https://github.com/arcships/rutis-network/issues/1).
Companions: [SKILL.md](../../.agents/skills/rutis-link-plugin/SKILL.md), [link-plugin-api.md](../../.agents/skills/rutis-link-plugin/references/link-plugin-api.md).

See the [#47 proposal](47-link-admission.en.md) for first contact, host-supplied credentials and live revocation across the nine adapters.

## 1. Problem

0.19 moved the link layer out of the session core. The extension point is now an ordinary plugin that gets a bidirectional message stream and hands it to `rutis/sessions`. The docs cover WebSocket, pipe and memory, but not:

- which work belongs to the link layer and which to the session;
- how admission and identity are separated;
- how bytes become messages;
- who owns reconnect, close and listen replacement;
- how the 0.19.3 / 0.20 / 0.21 changes land in a bridge.

Without a contract every language decides these again, and authentication, identity and reconnect creep back into the session.

## 2. Decisions

### D1 The link layer is an ordinary plugin, not a core trait

- Any language; it uses `rutis/sessions` (Rust: `Session::new`).
- No `Transport`, `LinkPlugin` or `ChannelInfo`; no vendor in the core.
- The `Identity` / `Admission` types removed in 0.19 stay out: admission belongs to the link layer.

### D2 Responsibilities

| Layer | Owns | Does not own |
| --- | --- | --- |
| Link layer (adapter + bridge) | Reachability, admission, framing, heartbeat, reconnect, listen replacement, backpressure | The far end's identity, the session protocol, plugin naming |
| Session (`rutis/sessions` / `rutis-bridge/session`) | Handshake, mounting far plugins, services/events, lifecycle | Authentication, tokens, TLS, ACLs, transport details |
| Far end | Its id in `Hello`; its own plugins | How this end reaches it |
| Application plugin | Screen/input, business services | Transport and admission |

### D3 Adapter + bridge

```text
link plugin
  ├─ adapter: SSH / Tailscale / Cloudflare / gRPC / ADB / WebRTC / iroh / frp
  │    reachability + admission, gives a byte or message stream
  └─ bridge: framing + rutis/sessions.open(far) + lifecycle
```

- An adapter may be a CLI (`ssh`, `cloudflared`, `adb`, `iproxy`), an SDK or a sidecar.
- The bridge is written once per language; adapters do not repeat framing, close or backpressure.
- One channel = one session; several connections = several sessions.

### D4 Admission is not identity

- Admission happens **before** `open` / `Session::new`. On failure, close and create no session.
- Each row declares what it admits. An explicitly open plain TCP row can admit on connectivity and local ingress rules alone. It reports plaintext and an unauthenticated peer. The peer still declares its own `Hello` identity. A row requiring cryptographic proof retains that policy across failures. [Admission by mode](47-link-admission.en.md)
- Identity comes from the session `Hello` (`endpoint`); rutis trusts it and names remote plugins `<id>:<plugin>`.
- `open(far)` gets no `peer`, `token`, `credential` or `identity`.
- An SSH user, tailnet node or Access token is not passed to the session and is not a substitute for the `Hello` id.

### D5 Normalize the byte stream

- Prefer a length prefix: a 4-byte big-endian length followed by exactly that many bytes; reject an over-limit length before allocating. Newline framing is also valid for a `pipe::framed`-compatible far end (the session JSON escapes newlines); choose one per far-end contract, never mix.
- The reference bridge's per-message limit is 16 MiB (the WebSocket default); `Channel` itself has no maximum-message contract, and an over-limit message is closed cleanly by the bridge.
- Preserve order and backpressure; the bridge's own send queue is bounded; it cannot bound the session's outbound queue (see D6/O2).
- Read one complete frame at a time and await receive. EOF at a frame boundary ends normally. EOF within a header or payload raises `truncated-frame`. Both end the connection in both directions. The bridge awaits one socket write at a time, including a single 16 MiB message, and keeps no pending send queue.
- Do not parse or rewrite the session protocol; the bridge is transport, not a second session layer.

### D6 Lifecycle

- `Channel` closes → session unloads; session unloads → close the channel.
- Reconnect/backoff lives in the link layer: 0.5 s → 30 s exponential; an auth rejection retries every 30 s; a protocol mismatch stops; the backoff resets after 60 s connected. The session never reconnects.
- Since 0.20, unloading is one reverse stack: register the adapter cleanup once; a cleanup cannot register or wait for another cleanup.
- Since 0.20, a session has its own writer thread and an unbounded outbound queue by default. Rust uses `Session::options(SessionOptions { outbound_limit: Some(bytes) })`; non-Rust `open(far)` has no such option, and a bridge-side queue **cannot** bound the session queue — this is O2 and blocks production use of non-Rust links.
- Since 0.21, received functions are asynchronous by default: `send` may be async, the session awaits it, and transport write blocking applies backpressure.
- Heartbeat belongs to the adapter: SSH keepalive, WebSocket ping, gRPC keepalive, Tailscale's own heartbeat; the bridge does not invent a generic heartbeat frame. A failed heartbeat closes the connection and maps to `near.end`.

### D7 Listen replacement

- Rust: `Session::handshake(&ctx, channel).await` → `Greeted::id()`; unload the old session of that id, then `ctx.plugin(greeted)`, closing the old channel with `Close::Replaced` (4002).
- Other languages: in 0.21.0 `open(far)` returns only `{ receive, end }` and does not expose the far id, so same-id replacement is impossible. Do **not** say "two connections from the same id coexist": `session_key(row)` is first-wins (`crates/rutis-bridge/src/session/plugin/mod.rs`), so a second session under the same row registers no handle and `<row>:<plugin>` only addresses the first. A listener that needs replacement must be Rust; O1 is blocking, not an optional optimization.
- Non-Rust also cannot get structured handshake errors before O1 (handshake result API), so it cannot reliably tell an auth rejection from a protocol mismatch; it falls back to transport backoff.
- Do not parse `Hello` in the bridge and do not substitute the adapter's admission identity.

### D8 Errors

- 0.21 changed almost every error text; match `code` and the keys of `data`.
- `bad-value` has `data.reason`: `non-finite`, `cycle`, `too-deep`, `type`, `tag`, `limit`.
- `bad-result` has `data.service`, `data.method`, `data.expected`.
- Link-layer errors name the row/connection and the adapter address; no secrets.

### D9 Reference implementation and conformance contract

- The reference bridge is #6's TS `link/tcp`; the Rust snippet only shows listen replacement with `Session::handshake`. Language templates belong to #10.
- Conformance contract: boundaries, order, maximum message (an adapter/bridge policy, not a `Channel` contract), async send, backpressure, close; the session has **no half-close**, only `near.end`, and EOF maps to `done` with both directions closed; `<id>:<plugin>` naming, admission failure before `open`, unload closes the connection, Rust listen replacement.

### D10 localhost TCP / WebSocket are first; HTTP is not a link

- The independent [Go WebSocket plugin](../../link/websocket/README.md) owns WSS dialing, listening and admission. The host WebSocket transport serves as a reference for wire interoperability tests.
- The current reference adapter uses mutual TLS on `127.0.0.1`. The bridge can reuse the same framing, backpressure and close semantics for an explicitly open TCP row. The deployment chooses the proposed plain TCP mode. An ephemeral port selects an available address.
- Plain HTTP request/response has no duplex long-lived stream or message boundaries; HTTP only carries a WebSocket upgrade or gRPC.

### D11 Composition is row + session + service name; no cross-link center

- A link plugin mounts a session from a configuration row in `rutis.json`. A row can also provide its own local management service for runtime control. [TCP control API](06-link-tcp-integration.en.md)
- Business plugins do not know link plugins. A `<link row>:<plugin>` row makes the far end run a plugin; once its service is up, business plugins `inject` / `use` it by service name.
- No global `links` manager, global `connect` service, cross-link registry, or central credential store. Each row owns its admission, credentials, retries, listeners and child processes.
- Adding or removing rows goes through `rutis/loader` / `rutis.json`; that is deployment/operations, not a link-layer runtime API. Prefer always-on rows with reconnect.
- Each link may have an optional `status` / `doctor` / CLI as its own external tool; do not build a cross-link central manager.
- The link-layer guide lives in **this repository** at `docs/guide/link-plugins.md`; the rutis repository only links to it from the "Your own connection" sections of `docs/guide/plugin-api.md` / `nodes.md`.

```text
business plugin ── use ──> far service
                             ▲
                        session (rutis/sessions)
                             ▲
link row (link/ssh etc.) ── transport/admission/framing/reconnect ──> far end
```

## 3. Interface

Rust:

```rust
let channel = adapter.connect(&config).await?;   // admission already done
let session = ctx.plugin(Session::new(channel));  // session lifecycle == channel lifecycle
```

TypeScript:

```ts
ctx.effect(() => { socket.destroy() })
const link = await openTcp(socket, ctx.use('rutis/sessions'))
link.done.catch(reportTransportError)
```

## 4. Tests

- Fake `Far` / `Near`: boundaries, order, maximum message, close, backpressure.
- Async `send` returns a promise and is awaited; a slow send does not grow the bridge queue.
- Far `Hello` id → `<id>:<plugin>`.
- Listen: Rust multiple connections plus same-id replacement; non-Rust does not support same-id replacement (`session_key` is first-wins); do not write "coexist".
- Admission fails before `open`; no session is created.
- Session unload closes the adapter connection.
- No token or certificate in output.

## 5. Non-goals

- No new core trait or API.
- No peer/token/credential on `open`.
- No authentication in the session.
- No Rust-only link layer.
- No cross-link `links` manager, global `connect` service or central credential store; composition is row + session + service name.
- No templates, catalogue or CI here (#10).

## 6. Open questions

- **O1 (blocks non-Rust handshake result)**: `rutis/sessions.open` needs a handshake result, for example `ready()` returning `{ id, error? }` with `code` / `data` (auth rejected, protocol mismatch, transport failure). It is the prerequisite for listen replacement, non-Rust reconnect classification, and the row status `Hello` id. Until then: non-Rust listeners do not replace; non-Rust cannot reliably tell an auth rejection from a protocol mismatch and falls back to transport backoff; #10's row status `Hello` id is Rust-only. This is a separate rutis API discussion; parsing `Hello` is not a workaround.
- **O2 (blocks non-Rust outbound bounds)**: `open(far)` cannot set `SessionOptions::outbound_limit`, and the session's outbound queue is unbounded by default; a bridge-side queue cannot bound it. Rust uses `Session::options(...)`. A total session bound requires a host-side outbound limit or a bound imposed at the producer. Socket backpressure alone cannot supply one.
- **O3 (closed)**: `link/tcp` uses a fixed 4-byte big-endian length; 8 bytes is a future extension, not a current choice.

## 7. Version impact

| Version | Impact |
| --- | --- |
| 0.19.3 | Service `sessions` → `rutis/sessions`; the old name is not kept |
| 0.20 | One reverse unload stack; session writer thread; `outbound_limit` unbounded by default |
| 0.21 | Received functions asynchronous by default; error texts changed, match codes |

## Link-owned end-to-end admission

A link can authenticate and encrypt its own application handshake before calling `sessions.open`. The two endpoints hold their keys and pass decrypted, ordered messages to the session. The caller supplies fresh grants on reconnect and unloads the device row on revocation. Session Hello still supplies the remote identity. [RCP wire contract](../../link/rcp/wire.md)

## Links

- [Implementation guide and conformance requirements](../guide/link-plugins.en.md)

- Issue [#1](https://github.com/arcships/rutis-network/issues/1)
- [TCP bridge design](https://github.com/arcships/rutis-network/pull/16)
- [Ecosystem design](https://github.com/arcships/rutis-network/pull/20)
- [SKILL.md](../../.agents/skills/rutis-link-plugin/SKILL.md)
- [link-plugin-api.md](../../.agents/skills/rutis-link-plugin/references/link-plugin-api.md)
- rutis `docs/guide/plugin-api.md#your-own-connection-rutissessionsopen`
- rutis `docs/design-remote-session-2026-10-28.md` §4, §5
- rutis `crates/rutis-bridge/src/session/plugin/open.rs`
