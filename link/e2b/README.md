# Connect a rutis host to an E2B sandbox

[中文](README.zh-CN.md)

`rutis-link-e2b` is a Rust link crate (`rutis 0.25`) that runs a remote rutis endpoint inside an E2B-compatible sandbox and bridges its newline-framed stdio stream into a `rutis_bridge::Channel` and `Session`.

## How it works

E2B sandboxes do not require exposing an inbound network port for the link:

1. **Adapter (`client.rs`)**: Authenticates with `X-API-KEY` against the configured E2B control API (`api_url`), creates or attaches to a sandbox, optionally uploads executable payloads to `envd` (`sandbox_url`), starts the remote endpoint process over `envd` ConnectRPC (`process.Process/Start` with `stdin: true` and `Keepalive-Ping-Interval`), renews sandbox lifetime via `POST /sandboxes/{id}/timeout`, and kills the sandbox on cleanup.
2. **Bridge (`channel.rs`)**: Converts `envd` `Data.stdout` chunks and unary `process.Process/SendInput` writes into a bounded, ordered `rutis_bridge::Channel` using the same newline framing and 16 MiB message limit as `rutis_bridge::pipe::framed`. Outbound messages are chunked sequentially to avoid proxy body limits while preserving order; remote `stderr` is forwarded to an optional diagnostic sink without polluting the protocol stream.
3. **Plugin (`plugin.rs`)**: `E2bLinkPlugin` mounts the `Session` on the local host `Ctx` with a bounded `outbound_limit`, runs optional periodic timeout renewal, and kills the sandbox on plugin unload. Hosts that manage peer-ID replacement or multiple links directly can call `E2bConnection::open(config)`.

## Configuration

All endpoints and credentials are supplied by the caller; no provider domain or key is hardcoded in the crate.

```rust
use std::time::Duration;
use rutis_link_e2b::{E2bEndpoints, E2bLinkConfig, E2bLinkPlugin, E2bProcessSpec, E2bSandboxSpec};
use url::Url;

let endpoints = E2bEndpoints::new(Url::parse("https://api.e2b.example")?)?
    .with_sandbox_url(Url::parse("https://envd.e2b.example")?)?;

let mut config = E2bLinkConfig::new(
    endpoints,
    std::env::var("E2B_API_KEY")?,
    E2bProcessSpec::new("/usr/local/bin/remote-endpoint", ["--stdio"]),
);
config.sandbox = E2bSandboxSpec {
    template: "base".into(),
    timeout: Duration::from_secs(300),
    renew_interval: Some(Duration::from_secs(180)),
    renew_timeout: Duration::from_secs(600),
    ..E2bSandboxSpec::default()
};

let (plugin, handle) = E2bLinkPlugin::new(config)?;
```

## Verify

Run the local mock-server integration suite:

```sh
cargo test --locked --manifest-path link/e2b/Cargo.toml
cargo clippy --locked --manifest-path link/e2b/Cargo.toml --all-targets -- -D warnings
```

To run the optional live sandbox smoke test against an E2B-compatible endpoint:

```sh
E2B_API_KEY=... \
E2B_API_URL=https://api.e2b.example \
E2B_SANDBOX_URL=https://envd.e2b.example \
cargo test --locked --manifest-path link/e2b/Cargo.toml -- --ignored --nocapture
```
