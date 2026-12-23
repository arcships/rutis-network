# ![rutis-network](assets/network.svg)

[![最新发布](https://img.shields.io/github/v/release/arcships/rutis-network?display_name=release&label=release)](https://github.com/arcships/rutis-network/releases/latest)
[![快速检查](https://github.com/arcships/rutis-network/actions/workflows/checks.yml/badge.svg?branch=main)](https://github.com/arcships/rutis-network/actions/workflows/checks.yml)
[![传输集成测试](https://github.com/arcships/rutis-network/actions/workflows/integration.yml/badge.svg?branch=main)](https://github.com/arcships/rutis-network/actions/workflows/integration.yml)
[![MIT 许可证](https://img.shields.io/github/license/arcships/rutis-network)](LICENSE)

[开始使用](#开始使用) · [选择连接方式](#选择连接方式) · [SDK 兼容清单](#sdk-兼容清单) · [版本标签](https://github.com/arcships/rutis-network/tags) · [English](README.md)

软件上线时，很难预先列出它以后要和哪些程序一起工作。有些程序必须留在数据产生的现场，有些只在用户打开浏览器时运行，还有些要等到下一次功能迭代才会出现。如果每增加一种能力，都要人先改好几处配置，软件能怎样协作，就受限于部署时已经接好的那几条线。

rutis-network 是 [rutis](https://github.com/arcships/rutis) 的连接插件集合，让软件可以在运行中建立、管理和撤下这些连接。一个应用可以先在单个进程里运行，等任务需要时，再把同一容器里的另一个进程、远端的计算服务或浏览器里的程序接入进来。各部分仍在适合自己的环境里运行，应用可以改变它们的组合。这样，一个程序就有了演进为集群的余地。

版本基线：rutis 0.26.0（会话协议 5，插件 API 3，`rutis.json` format 1）。0.19.3 把服务改名为 `rutis/sessions`；0.20 改了卸载顺序，并让会话有自己的写线程；0.21 把收到的函数改为默认异步，并改了错误文本；0.23 把会话协议升到 5（所有端一起升级，WebSocket 子协议 `rutis.5`）；0.25 加了 `rutis/sessions.open(far, { maxMessage })` 与移动 custom link；0.26 都是 additive（Rust 最低 1.98）。

## 软件怎样组织这些连接

开发者选择连接插件，配置对端身份和准入规则。应用可以随启动加载插件，也可以在运行中通过 `rutis/loader` 创建或移除连接插件。插件按所选网络的方式接入对端，rutis 将连接建立为会话。会话建立后，应用就能按服务名使用对端提供的能力。[rutis 会话](https://github.com/arcships/rutis/blob/v0.23.0/docs/guide/nodes.md) · [连接插件指南](docs/guide/link-plugins.md)

以 Tailscale 为例。假设一组计算节点会陆续上线，部署时可以只约定谁有资格加入。宿主配置为发现带 `tag:rutis-worker` 标签的节点，每个工作节点配置为只接受带 `tag:rutis-controller` 标签的宿主。双方安装插件、放行相应的网络访问后，新节点上线，宿主就会为它建立独立会话。节点改名，连接会保留。撤掉工作节点的标签，对应会话就会关闭。

这样，部署者维护一条接入规则，应用便能用上之后加入的节点。把哪项任务交给哪个服务，由应用决定。应用也可以在一项任务开始时启用发现，结束时移除这组连接。[Tailscale 双端配置与运行时管理](docs/design/04-link-tailscale.md)

## 选择连接方式

| 你的环境 | 可以怎样接入 |
| --- | --- |
| 两个宿主通过 WSS 入口互连 | 安装独立 Go 拨号插件和监听插件。[WebSocket](link/websocket/README.zh-CN.md) |
| Rust 宿主无需暴露入站端口接入 E2B 沙箱 | 使用 `rutis-link-e2b` 通过 `envd` ConnectRPC 桥接远端端点 stdio 流。[E2B](link/e2b/README.zh-CN.md) |
| 两台设备需要在直连或中继上端到端加密 | 每台设备配置一行 Go 插件。[RCP 设备连接](link/rcp/README.zh-CN.md) |
| 同一设备上的两个 Android 应用使用相同签名 | 通过 [Android Binder](link/binder/README.zh-CN.md) 绑定服务，双向调用。 |
| 节点已经在同一个 Tailscale 网络里 | 按标签自动发现一组节点，或按名称连接指定节点。[Tailscale](docs/design/04-link-tailscale.md) |
| 已有 SSH 入口，或两端都能登录同一台 VPS | 沿用 SSH 入口，或通过 VPS 反向接入。[SSH](docs/design/03-link-ssh.md) |
| 宿主可向已准入的文档或 Worker 交付端口 | 通过 [MessagePort](link/messageport/README.zh-CN.md) 在 Worker、iframe、Electron 渲染进程和 Android WebView 中共用页面端点。 |
| Swift 应用内嵌可信页面 | 通过 [WKWebView](link/webkit/README.zh-CN.md) 接入主 frame，从 Swift 主动调用页面服务。 |
| 一部分程序运行在浏览器里 | 让网页与原生宿主或另一个网页双向调用服务。[WebRTC](docs/design/08-link-webrtc.md) |
| 两个宿主都只能出站，可以访问云中继 | 两端主动连接同一区域的 gRPC 中继。[部署和故障切换](docs/guide/grpc-cloud.md) |
| 设备通过现有 MQTT broker 收发消息 | 用 [MQTT 5 服务](protocol/mqtt/README.zh-CN.md) 订阅设备读数、发布命令并接收执行回复。 |
| Go 云服务已经提供 gRPC 接口 | 将插件嵌入云服务，复用已有的监听端口。[gRPC](docs/design/07-link-grpc.md) |
| 内网服务已经使用 Cloudflare Tunnel | 通过已有的命名隧道和 Cloudflare Access 接入。[Cloudflare Tunnel](docs/design/05-cloudflare-plugin-control.md) |
| 原生应用使用标准 QUIC 库 | 用双向 TLS 和可靠流连接。[原生 QUIC 与独立对端示例](link/quic/README.zh-CN.md) |
| 两端通过 Peer ID 识别对方 | 使用 Go 版 libp2p，通过 QUIC 直连或指定中继。[libp2p](docs/design/09-p2p-plugins.md) |
| 在本机连接两个宿主，或已有 TCP 转发通道 | 使用双向 TLS 认证建立连接。[TCP](docs/design/06-link-tcp-integration.md) |
| 局域网仪表通过单播或组播上报 | 用 [UDP 数据报服务](protocol/udp/README.zh-CN.md) 收发原始载荷，保留来源和接收时间。 |
| 多个局域网成员需要组成环、树或网状网络 | 从 mDNS 连接说明中选邻居，并为每条边指定唯一拨号方。[Go 组网插件与环形示例](group/peer/README.zh-CN.md) |

在局域网里还不知道对端地址时，可以用 DNS-SD/mDNS 插件发现已就绪的服务入口，再由连接插件验证对端并建立会话。[通过服务发现建立 mTLS 连接](discovery/mdns/README.zh-CN.md) · [发现与组网的服务边界](docs/research/network-groups.md)

## 开始使用

第一次接触 rutis，可以先在本机启动两个宿主，让一个进程调用另一个进程提供的服务。已经有 Tailscale 网络，可以直接试节点自动加入和退出。要接入其他环境，可以按连接插件契约实现自己的适配器。[本机双宿主示例](docs/design/06-link-tcp-integration.md#开发运行和打包加载) · [节点自动发现](docs/design/04-link-tailscale.md#按标签自动发现) · [连接插件契约](docs/design/01-link-plugin-contract.md)

按宿主的操作系统和 CPU 架构选择安装包，两端宿主和语言运行时使用匹配版本。[安装 Go 插件](docs/guide/link-plugins.md#安装-go-插件)

### SDK 兼容清单

各模块独立发布。表中各版本均使用会话协议 5、插件 API 3。

| 模块 | 模块版本 | rutis SDK | 宿主与验收环境 |
| --- | --- | --- | --- |
| RCP | v0.2.2 | 0.26.0 | 基于 0.26.0 SDK 重新构建：Go 宿主插件用 Go 模块，Kotlin/Swift 宿主适配器在发布工作流里构建。各模块的 vet 与测试在 CI 运行。 |
| TCP、WSS、gRPC | v0.3.1、v0.3.1、v0.4.1 | 0.26.0 | TCP 在签名前拒绝已消费的 grant；三者都基于 0.26.0 Go SDK 重新构建。集成测试在 main 上运行。 |
| SSH、Tailscale、Cloudflared、libp2p | v0.2.2、v0.3.1、v0.2.2、v0.2.2 | 0.26.0 | 基于 0.26.0 Go SDK 重新构建；SSH 补充按设备撤权与中继丢失测试。 |
| WebRTC | v0.3.0 | 0.26.0 | 新增与 MessagePort 共用的独立 page endpoint；Chromium 与 Pion 的到期事件在两条活动连接上验证。 |
| MessagePort | v0.2.0 | JS 0.26.0、Kotlin 0.26.0 | page endpoint 接入可回包的 WebKit handler；发布工作流验证两份 npm tarball 与 Android AAR。 |
| WebKit | v0.1.1 | JS 0.26.0、Swift 0.26.0 | 基于 0.26.0 SDK 重新构建。 |
| Android Binder | v0.1.1 | Kotlin 0.26.0 | 正式 AAR 从隔离源码包验证。 |
| E2B | v0.2.0 | Rust 0.26.0 | CI 运行 fmt、clippy 与测试；发布工作流把 crate 发布到 crates.io。 |
| UDP、MQTT 5 | 各 v0.1.1 | 0.26.0 | 发布工作流在 Linux amd64 上重跑宿主集成测试验证归档。 |
| mDNS、peer group | 各 v0.1.3 | 0.26.0 | peer group 新增直连 ring RPC 隔离测试；两者基于 0.26.0 Go SDK 重新构建。 |
| 共享 lifecycle 库 | v0.2.1 | 0.26.0 | 基于 0.26.0 Go SDK 重新构建。 |
| ADB、usbmuxd | 各 v0.1.0 | 0.26.0 | 首次发布：Android（adb）与 iOS（usbmuxd）的按设备 USB 转发管理，经 link/tcp 接入；发布工作流补齐支持。 |
| RCP | [v0.2.0](https://github.com/arcships/rutis-network/releases/tag/link/rcp/v0.2.0) | 0.25.1 | Go、Kotlin、Swift 三组配对，桌面及 Android/iOS 模拟器均通过直连、中继双向 RPC。 |
| RCP | [v0.2.1](https://github.com/arcships/rutis-network/releases/tag/link/rcp/v0.2.1) | 0.25.2 | Go、Kotlin、Swift 在桌面和 Android/iOS 模拟器上通过 12 个直连或中继双向 RPC 场景，以及 8 个撤权与进程重启场景。[验收记录](https://github.com/arcships/rutis-network/pull/112) |
| TCP、WSS、gRPC | v0.3.0、v0.3.0、v0.4.0 | 0.23.0 | Linux 原生 rutis 宿主加载 Go 插件。[集成测试](https://github.com/arcships/rutis-network/actions/workflows/integration.yml) |
| 原生 QUIC | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/quic/v0.1.0) | 0.23.0 | rutis-host 与独立 quic-go 对端互换拨号和监听角色。Linux 和 macOS 的 arm64、amd64 归档通过安装和 RPC 验收。macOS amd64 使用 Rosetta。Windows amd64 仅检查归档和二进制。[验收记录](https://github.com/arcships/rutis-network/issues/105) |
| WebRTC | v0.2.1 | 0.23.0 | Linux 上的 Go/Pion、Chromium 和 Firefox 浏览器端点。[集成测试](link/webrtc/web) |
| SSH、Tailscale、Cloudflared、libp2p | v0.2.1、v0.3.0、v0.2.1、v0.2.1 | 0.23.0 | Go 适配器，各角色及外部服务的验证范围见[逐项验收记录](https://github.com/arcships/rutis-network/issues/47#issuecomment-7301167221)。 |
| MessagePort | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/messageport/v0.1.0) | JS 0.23.0、Kotlin 0.25.2 | 正式 npm 包和 Android AAR 在 Chromium Worker 与 iframe、Electron 45.7.0、Android 16 模拟器的 WebView 134 上完成互通验收。[验收记录](https://github.com/arcships/rutis-network/issues/106) |
| WebKit | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/webkit/v0.1.0) | JS 0.23.0、Swift 0.25.2 | 正式 npm 包和 SwiftPM 源码包在 macOS 及 iOS 26.5 模拟器的 WKWebView 上通过验收。[验收记录](https://github.com/arcships/rutis-network/issues/107) |
| Android Binder | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/binder/v0.1.0) | Kotlin 0.25.2 | 两个独立应用使用正式 AAR，在 Android 16 模拟器上验证双向调用、权限拒绝及进程死亡后重连。[验收记录](https://github.com/arcships/rutis-network/issues/108) |
| E2B | [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/e2b/v0.1.0) | Rust 0.25.0+ | Rust `rutis-link-e2b` crate，通过本地 mock E2B/envd 集成测试（双向 RPC、分块上传、超时续期、取消与清理）。[PR #134](https://github.com/arcships/rutis-network/pull/134) |
| UDP、MQTT 5 | [UDP v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/udp/v0.1.0) · [MQTT v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/mqtt/v0.1.0) | 0.23.0 | 发布前使用 Linux amd64 归档运行 [UDP 单播与组播](protocol/udp/README.zh-CN.md)和 [Mosquitto 消息收发与恢复](protocol/mqtt/README.zh-CN.md)测试。 |
| mDNS、peer group | 均为 v0.1.2 | 0.23.0 | macOS 上的三个原生宿主，通过 mDNS 和 TCP/mTLS 组网。[环形组网测试](group/peer/test/ring.test.mjs) |
| 共享生命周期库 | v0.2.0 | 0.23.0 | Go 库，由模块测试和使用它的适配器覆盖。[生命周期测试](link/lifecycle) |

参与仓库开发时，在根目录运行 `make setup` 安装开发依赖，再运行 `make check` 完成格式检查、静态检查和快速测试。

<details>
<summary>开发检查</summary>

推送指向 `main` 历史提交的 `protocol/udp/vX.Y.Z` 或 `protocol/mqtt/vX.Y.Z` 标签会触发[设备协议插件发布](.github/workflows/release.yml)。每个版本生成五个归档，检查模块版本、目标平台和摘要，并在 Linux amd64 宿主内验收解包后的插件。

按 [WebKit](link/webkit/README.zh-CN.md) 或 [Binder](link/binder/README.zh-CN.md) 的要求准备环境。在 macOS 上运行 `scripts/package-mobile-link.sh link/webkit/v0.0.0-ci.1 /tmp/webkit-assets`，或在已连接干净 Android 模拟器的环境运行 `scripts/package-mobile-link.sh link/binder/v0.0.0-ci.1 /tmp/binder-assets`，即可预演发布。输出目录必须尚未创建。脚本从 `HEAD` 提取已提交的文件，解压后运行验收。向远端推送指向 `main` 历史中某个提交的 `link/webkit/vX.Y.Z` 或 `link/binder/vX.Y.Z` 标签，会触发[自动发布](.github/workflows/release.yml)。带 `-rc.1` 等后缀的版本标为预发布。重跑时校验已有正式附件，摘要不一致则停止。

在仓库根目录使用 Git、Make、支持自动选择工具链的 Go，以及受支持的 Node.js 版本（`^22.18.0 || ^24.11.0 || >=26.0.0`）。首次检出或锁文件变更后运行 `make setup`，按锁文件安装格式化工具、各 TypeScript 工程的开发依赖，以及 RCP 集成测试使用的宿主。

| 命令 | 检查内容 |
| --- | --- |
| `make fmt` | 用 gofmt 格式化 Git 跟踪的 Go 文件，用 Prettier 格式化 Git 跟踪的 `.ts`、`.mts` 和 `.mjs` 文件。 |
| `make fmt-check` | 列出需要格式化的文件，有差异时以非零状态退出，源文件保持原样。 |
| `make test` | 逐模块运行 Go 短测试，逐 TypeScript 工程运行 Vitest 单测。 |
| `make check` | 依次执行格式检查、Go vet、严格 TypeScript 类型检查和快速测试。 |
| `make integration` | 运行 TCP、QUIC、WebSocket、RCP、gRPC 真实宿主测试、MessagePort 浏览器测试以及 WebRTC 浏览器和 TURN 测试。设置 `MDNS_TEST_INTERFACE` 会一起运行三宿主 mTLS 环网。在 macOS 上可用 `MDNS_TEST_INTERFACE=lo0 make integration-peer-group` 单独运行环网。 |

根命令和 Linux PR 任务都使用 [.go-version](.go-version) 指定的 Go 1.27.4，包括该版本的 gofmt。在仓库根运行 `export GOTOOLCHAIN="go$(cat .go-version)"`，可让当前终端中单独执行的 Go 命令也使用相同版本。各模块的 `go.mod` 声明面向使用者的最低 Go 版本。依赖 TCP bridge 的模块通过临时 Go 工作区使用当前检出的源码。可用 `make go-check GO_MODULES=link/ssh` 或 `make typecheck ts-test TS_PACKAGES=link/webrtc/web` 单独复现一项任务。两个包均可用 `npm run test:delivery` 验证开发重载和打包安装。

在 Linux 上执行 `make setup` 后，运行 `link/webrtc/web/node_modules/.bin/playwright install --with-deps chromium firefox` 安装浏览器和系统依赖。TCP 使用 OpenSSL 和锁文件指定的 rutis 宿主。WebRTC 测试会启动带认证的回环 TURN 服务器，验证 ICE 直连与强制中继下的双向 RPC、中继断开后的恢复，以及凭据轮换期间的在途调用。

PR 改动 TCP 或 WebRTC 时运行对应套件。改动共享的 Go TCP 包或 WebRTC 引用的宿主夹具时也运行 WebRTC 套件。改动 gRPC、其 TCP 依赖或宿主 npm 包时运行 gRPC 套件。改动组网、mDNS 或 TCP 时，在 macOS 回环接口运行三宿主环网。改动 WebSocket 或 RCP 时运行相应的宿主套件，改动 TCP 时两者都运行。公共工具链或 CI 配置变更，以及推送到 `main` 时，运行全部套件。纯文档 PR 跳过集成任务。[集成测试工作流](.github/workflows/integration.yml)

</details>
