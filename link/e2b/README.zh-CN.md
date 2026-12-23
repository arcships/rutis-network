# 通过 E2B 沙箱连接 rutis 宿主

[English](README.md)

`rutis-link-e2b` 是一个 Rust 连接插件 crate（`rutis 0.26`），用于在 E2B 兼容沙箱内启动远端 rutis 端点，并将其按行分帧的 stdio 流桥接为标准的 `rutis_bridge::Channel` 与 `Session`。

## 工作方式

连接 E2B 沙箱无需对外暴露入站端口：

1. **适配器（`client.rs`）**：使用 `X-API-KEY` 调用配置的控制面地址（`api_url`）创建或连接沙箱，可选上传可执行文件到 `envd`（`sandbox_url`），通过 `envd` ConnectRPC（`process.Process/Start`，开启 `stdin: true` 与 `Keepalive-Ping-Interval`）启动远端端点进程，周期调用 `POST /sandboxes/{id}/timeout` 续期，并在卸载时销毁沙箱。
2. **桥接层（`channel.rs`）**：将 `envd` 的 `Data.stdout` 流和 `process.Process/SendInput` 写入封装为有序、有界背压的 `rutis_bridge::Channel`，使用与 `rutis_bridge::pipe::framed` 一致的换行分帧与 16 MiB 单消息上限。大消息在写入 `stdin` 时按块顺序发送以避免网关请求体限制；远端 `stderr` 路由到独立的诊断回调，不污染协议流。
3. **插件层（`plugin.rs`）**：`E2bLinkPlugin` 在宿主 `Ctx` 上挂载带 `outbound_limit` 的 `Session`，管理周期续期，并在卸载时关闭远端进程与销毁沙箱。需要自行处理握手与按 `PeerId` 替换的宿主可直接调用 `E2bConnection::open(config)`。

## 配置说明

所有端点地址与 API Key 均由调用方配置，crate 内不内置任何特定供应商域名或密钥。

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

## 验证

运行本地 mock 控制面与 `envd` 的测试套件：

```sh
cargo test --locked --manifest-path link/e2b/Cargo.toml
cargo clippy --locked --manifest-path link/e2b/Cargo.toml --all-targets -- -D warnings
```

如需针对真实 E2B 兼容服务运行冒烟测试：

```sh
E2B_API_KEY=... \
E2B_API_URL=https://api.e2b.example \
E2B_SANDBOX_URL=https://envd.e2b.example \
cargo test --locked --manifest-path link/e2b/Cargo.toml -- --ignored --nocapture
```
