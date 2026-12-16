# 开发连接插件

[English](link-plugins.en.md)

TCP 的默认策略为 mTLS。显式裸 TCP 的双端配置、外层隧道的信任边界，以及各适配器的认证和轮换方案见[九种连接插件的 #47 设计提案](../design/47-link-admission.md)。

安装前按[模块兼容清单](../../README.zh-CN.md#sdk-兼容清单)匹配两端宿主和语言运行时。已发布模块使用会话协议 5、插件 API 3。使用协议 4 的端点会在握手时被拒绝。[版本迁移](https://github.com/arcships/rutis/blob/v0.23.0/docs/migration-0.23.md)

| 组件 | 职责 |
| --- | --- |
| adapter | 通过 CLI、SDK 或 sidecar 到达对端，验证准入，管理心跳与重连，每次成功交出一条新连接。 |
| bridge | 保持二进制消息边界与顺序，施加背压，把一条已准入的连接交给一个会话，处理断开与卸载。 |
| rutis 会话 | 握手、挂载远端插件、传播服务与事件。对端在 Hello 中注册自己的 ID，导入的插件名为 `<远端 ID>:<插件>`。 |
| 应用插件 | 使用服务。配置行 `<连接行>:<插件>` 指定要在对端运行的插件。 |

准入成功等于信任对端注册的身份。adapter 必须在交接前完成验证；失败即关闭连接。证书和 token 只在 adapter 内使用。随机端口只参与寻址。Rust 的 Channel 收发有边界的不透明字节，Greeted 在握手完成后提供身份。[Channel](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/channel/mod.rs) · [Session 与 Greeted](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/session/plugin/mod.rs)

## 准备服务依赖

在仓库根目录运行 `node scripts/prepare-link-config.mjs --check rutis.json`，可按行和配置字段查找 `inject` 中缺少的服务。也可以只写服务名，再运行 `node scripts/prepare-link-config.mjs --expand source.json > rutis.json`，用生成的清单启动或重载宿主。两个文件放在同一目录，以便相对路径保持有效。工具保留已有依赖与隔离标签，支持嵌套行组。提供方可以排在消费方之后。省略顶层 `rows` 或使用空数组都能直接通过检查，展开时会保留原写法。

对受管 SSH，在 `isolate` 中为控制服务和每个签名服务指定与对应提供方一致的字符串标签。展开工具为每个签名服务生成独立的 `go:link-ssh-signer` 行，并移除传输行对它的依赖。备用签名服务离线时，主 profile 和控制入口仍可启动。切换到备用 profile 后使用对应的隔离签名服务，服务晚到时会自动连接。移除未选用的签名服务不会中断当前会话。

## Go RCP

Go 独立行可用 `credentialService.acquire(linkId)` 返回每次连接的 Noise 凭据及可选 `wssRootsPEM`、`grantId`、`onlineUntil`。授权标识缺省为 `linkId`。WSS 监听可用 `tlsService.certificate(linkId)` 获取 `{cert, key}` PEM 字节。Kotlin 通过 `RcpRow` 的 `run` / `serve` 管理单设备，Swift 可向 `RCPLink.run` / `serve` 传入 `RCPRow`。两者均支持按版本撤销、关闭、游标历史及卸载。Kotlin `Grant` 可传入 `wssSocketFactory`、`onlineUntilMillis`，Swift `RCPGrant` 可传入 DER `wssRoots` 和 `onlineUntil`。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

Go 嵌入方的 `Provider` 可通过 `Credentials.WSSRoots` 为每次出站 WSS 尝试指定信任根。注册 `rcp.PluginWithTLS(provider, serverCertificate)` 后，每次完整 WSS 握手可按本地 link ID 从内存取得监听端密钥对。原有文件模式仍可用，直连及经中继时均由 Noise KK 认证最终设备。

设备双方持有已验证的对端公钥，并要求转发中继只能看到会话密文时，可使用 RCP。每台设备对应一行及一个 session。WebSocket 插件用于通用 WSS 端点，gRPC 插件提供云端注册与路由。Android 的 Kotlin 协程和 iOS 的 Swift Task 均可持有一条 RCP 连接，在双方确认准入后逐条收发消息。使用 rutis 0.25 的 `RcpHostLink`（Kotlin）或 `RCPHostLink`（Swift）可将通道交给 `RutisApp` 并挂载服务。[RCP 配置、凭证刷新及故障行为](../../link/rcp/README.zh-CN.md)

## Go 原生 QUIC

从 [QUIC v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/quic/v0.1.0) 下载与宿主平台匹配的归档及 `SHA256SUMS`。核对 SHA-256 后，将 `plugins/go/` 中的可执行文件放入 rutis-host 0.23.0 配置的 `runtimes.go.dir`。同一个程序提供拨号和监听两种角色。

用 `go:link-quic-listen` 和 `go:link-quic-dial` 在 UDP 地址上建立 QUIC v1 双向流。两端都验证证书链，拨号端另行验证主机名。可指定 `ca`、`cert`、`key` 文件，或通过隔离的 `credentialService.acquire(role)` 提供 PEM 字节。通过准入后，每条流使用 TCP 分帧桥打开独立会话。连接行负责断线重拨，证书仅用于连接准入。[双端配置、控制和真实宿主测试](../../link/quic/README.zh-CN.md)

## Android USB 与 ADB

[go:link-adb](../../link/adb/README.zh-CN.md) 从 `adb devices -l` 选择已授权的设备。配置序列号、`forward` 或 `reverse`、设备端口和 mTLS 文件。插件分配回环端口，以 TCP OPEN 确认准入，设备重连后重新建立会话。卸载时仅移除本行仍持有的映射。

## Android Binder

从 [Android Binder v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/binder/v0.1.0) 下载 AAR、源码包和 `SHA256SUMS`，运行 `shasum -a 256 -c SHA256SUMS`。将 `rutis-binder-android-v0.1.0.aar` 放入两个同签名应用的 `libs` 目录，按[接入说明](../../link/binder/README.zh-CN.md)添加 Kotlin SDK、协程和 KSP 依赖。解压 `link-binder-v0.1.0-android.tar.gz` 可运行示例和仪器测试。

服务应用用自己声明的签名权限保护导出服务，从 `onBind` 返回 `BinderEndpoint.binder`。给每个准入的客户端单独创建启用 `servicesOnly` 的 `RutisApp`，在连接关闭时停止。

客户端声明权限和目标包可见性，向 `BinderLink` 传入显式 `ComponentName`。Kotlin SDK 将大载荷拆成不超过 32 KiB 的帧。重连后使用新提供的服务句柄，退出时停止应用运行时并关闭连接以解除绑定。

## Rust 版 E2B 沙箱

`rutis-link-e2b` 在 E2B 兼容沙箱内启动基于 stdio 换行分帧的远端 rutis 端点，通过控制面 REST API 管理沙箱创建、周期续期与销毁，并通过 `envd` ConnectRPC 的 `process.Process/Start` 与 `SendInput` 将远端进程流桥接为 `rutis_bridge::Channel` 与 `Session`（`rutis 0.25`）。所有端点与密钥由调用方配置。[配置、续期与测试](../../link/e2b/README.zh-CN.md)

## Go WebSocket

WSS 可配置 `credentialService`。拨号端每次调用 `acquire(address)`，监听端预留名额并检查 Upgrade 后调用 `redeem(path, token)`。签发方在此方法内完成单次兑换，返回公开的 `grant` 和可选在线期限 `onlineUntil`。文件 bearer 的授权名为 `bearer`，匿名 WS 用连接句柄关闭。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

宿主可以通过 `tlsService` 注入 TLS 材料。在连接行的 `inject` 声明服务名，并在连接行与提供方的 `isolate` 中为该服务名设置相同标签。服务实现 `material(role, address)`，返回 PEM 字节。WSS 监听端每次 TLS 握手按配置的 URL 请求 `{cert, key}`，拨号端每次尝试按目标 URL 请求 `{ca}`，继续校验证书链和主机名。TLS 文件与 `tlsService` 二选一。TLS 和 bearer 可由同一服务提供。

匿名明文模式在两端都配置 `{"address":"ws://127.0.0.1:7443/rutis","anonymous":true}`。任何可达且协商 `rutis.5` 的客户端都可申请监听端的独占槽。拨号端省略 bearer，仍使用 Ping/Pong 和原有会话分帧。按开放范围配置监听地址和宿主服务隔离。

两端均可安装独立的 Go 插件，一端监听 WSS，另一端验证证书并使用配对 token 拨号。宿主自带的 WebSocket 行可用作互通测试对端。[WSS 配置与双向 RPC 测试](../../link/websocket/README.zh-CN.md)

## Go 版 Tailscale

`tsnet` 独立行可通过 `credentialService.acquire(hostname, stateDir)` 获取入网密钥，按原配置保存节点状态。已验证的 `StableNodeID` 是命名连接和标签连接的授权标识；撤销只影响该节点。节点密钥有到期时间时，连接受该期限约束。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

Go 嵌入方可以注册 `tailscale.NewPlugin(enroll)`。每个 tsnet 行启动时，回调取得主机名、状态目录和启动上下文，返回入网密钥和可选的 `ipn.StateStore`。为每个实例分别保存状态。系统守护进程继续使用已有登录身份，对端准入仍检查网络映射及 WhoIs。

`go:link-tailscale` 通过本机 tailnet 按标签发现 worker，为每台建立独立连接，也支持指定单个节点。两种配置都可使用系统 tailscaled 或独立 tsnet 节点。管理插件通过 `rutis/loader` 创建、重载和移除连接行。[配置双端与管理连接](../design/04-link-tailscale.md)

同节点终端需要独立交接时，监听行可设 `connectionPolicy: "independent"`。宿主可用 `readinessService` 查询该行绑定的实际监听节点是否就绪。

## Go SSH 插件

SSH 拨号和反向监听 profile 的 `inner` 接受 TCP 流策略。仅认证网关时，两端均配置 `"inner":{"security":{"mode":"plain"}}`，状态报告 `endpointAuth: none`。使用邀请时，在反向监听的 `inner` 中配置 TCP 监听端的 TLS 身份及邀请策略，在拨号端的 `inner` 中配置可信服务端指纹和对应的邀请凭据。转发流完成 TLS 和准入交换后才挂载会话。原有 `ca`、`cert`、`key` profile 继续使用内层 mTLS。

SSH profile 可配置 `signerService`，提供 `publicKey(profile)` 及 `sign(profile, data, algorithm)`，返回 SSH 签名的 `format` 和 `blob`。签名在本地验证。撤销 profile 会关闭该跳板连接及其转发；反向监听的独立 mTLS 连接可按 `spki:<SHA-256 十六进制>` 撤销。纯转发可按流句柄关闭。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

三个 SSH 角色都支持在 profile 中用 `hostKeySHA256` 固定跳板机密钥，填入从可信管理员取得的完整 OpenSSH `SHA256:…` 指纹。`knownHosts` 与 `hostKeySHA256` 二选一。跳板密钥变化时返回 `ssh-host-key-rejected` 并停止重拨。用户密钥或 agent 登录和内层端点策略继续生效。

`go:link-ssh-dial` 通过 SSH 连接目标 listener。使用 VPS 中继时，接收端的 `go:link-ssh-listen` 申请远端回环端口并直接接入 rutis 会话，`go:link-ssh-tunnel` 则将入站流转发给现有 TCP 服务。两端都拨入 VPS 原有的 SSH 端口。每个行实例独立提供配置、启停、状态和重连控制。[两端配置、控制接口与测试](../design/03-link-ssh.md)

## 页面端点与 MessagePort

从 [MessagePort v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/messageport/v0.1.0) 下载两个 `.tgz` 和 `SHA256SUMS`，核对摘要后在下载目录安装。已有 `sessions.open` 提供方的应用可单独安装端口包。

```sh
npm install ./arcships-rutis-page-endpoint-0.1.0.tgz ./arcships-rutis-link-messageport-0.1.0.tgz
```

[Electron 主进程](../../link/messageport/README.zh-CN.md) 直接接入 `MessagePortMain`，渲染进程保留沙箱和上下文隔离。[Android WebView](../../link/messageport/android/README.zh-CN.md) 还需下载并校验同版本的 AAR，在 Kotlin 0.25.2 应用和页面端点上都启用 `servicesOnly`。

Worker 或 iframe 通过 `attachMessagePort(port, endpoint.sessions)` 挂接新的已准入端口。每个会话调用 `@arcships/rutis-page-endpoint` 中的 `createPageEndpoint(id)` 创建独立端点。宿主核对交付目标，在导航或销毁时关闭旧连接。已有 WebRTC 调用方可继续从 `@arcships/rutis-link-webrtc` 导入同名函数。[源码构建和安装](../../link/page/README.zh-CN.md) · [端口协议和浏览器验收](../../link/messageport/README.zh-CN.md)

## iOS USB 与 usbmuxd

[go:link-usbmuxd](../../link/usbmuxd/README.zh-CN.md) 在 macOS 上通过 UDID 选择已信任的 USB 设备。每行管理独立的 `iproxy` 回环转发、mTLS 和 TCP OPEN。设备掉线或进程退出后重新验证配对和准入，卸载只回收本行进程。

## WKWebView

下载 [WebKit v0.1.0](https://github.com/arcships/rutis-network/releases/tag/link/webkit/v0.1.0) 的两个 npm 包、Swift 源码包和 `SHA256SUMS`。在下载目录执行以下命令，然后将 `link-webkit-v0.1.0/link/webkit` 作为本地 Swift 包添加到应用。

```sh
shasum -a 256 -c SHA256SUMS
tar -xzf link-webkit-v0.1.0-swift.tar.gz
npm install ./arcships-rutis-page-endpoint-0.1.0.tgz ./arcships-rutis-link-webkit-0.1.0.tgz
```

首次加载可信页面前，为每个视图安装一个 [Swift 桥接器](../../link/webkit/README.zh-CN.md)，使用独立的内容控制器并预留 `rutis` 处理器名。配置准确的来源和预期页面 ID，仅允许该来源的主 frame 打开会话。

按[页面适配器示例](../../link/webkit/web/README.zh-CN.md)导入模块。用 `createPageEndpoint('page', { servicesOnly: true })` 创建端点，注册服务后将 `sessions` 传给 `attachWebKit`。页面发起首次调用前，Swift 就能主动推送更新。导航会关闭旧文档的会话，销毁视图前执行 `await bridge.close()`。

## WebRTC 浏览器与原生连接

使用 `pairId` 主动撤销在线或协商中的配对。Go 使用行服务，浏览器使用 `link.lifecycle`，销毁浏览器实例时调用 `link.unload()`。网络路由改变和 TURN 续期沿用本次授权，撤销后重新授权并显式启动可发起新连接。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

可信信令方可在首次配对授权中提供 RFC 3339 时间 `onlineUntil`。Pion 和浏览器到期以 `online-expired` 终止，并在交付业务数据前复核期限。信令拒绝配对时记录 `pairing-denied`。`expiresAt` 继续约束协商。TURN 续期可省略 `onlineUntil` 或重复原值。新的在线授权通过一次新配对接入。

网页可与另一网页或原生宿主双向调用 rutis 服务。`go:link-webrtc` 和页面适配器都支持自动连接、动态改配、直连和强制 TURN 中继。配对信令可复用应用现有登录，示例提供 HTTP 信令，支持在同一会话内续签临时 TURN 凭据。[构建、配置、运行示例和管理接口](../design/08-link-webrtc.md)

## Go 版 libp2p

独立行可用 `credentialService.identity()` 返回序列化的 libp2p 私钥，代替 `keyFile`。授权标识为通过安全传输验证的最终 Peer ID。撤销后关闭该流；以后使用同一 Peer ID 的 v2 流会在确认应答前被拒绝。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

两端配置 `"confirmAdmission":true` 后使用 `/rutis/link/2`。监听端验证最终 Peer ID、取得槽位后才发送单字节 `01`。拨号端最多等待十秒，读到确认后才调用 `sessions.open`。原有行沿用 `/rutis/link/1`，开启确认的行在直连和中继上都只协商 v2。

`go:link-libp2p` 使用 QUIC 直连或指定的 Circuit Relay v2，将一个通过 Peer ID 校验的对端挂为会话。需要 Go 1.26 和 rutis-host 0.23.0。[构建、配置和管理接口](../design/09-p2p-plugins.md)

## 安装 Go 插件

每个 Go 插件都有自己的版本标签。当前发布中，Linux 和 macOS 提供 amd64、arm64 两种 `.tar.gz` 包，Windows 提供 amd64 的 `.zip` 包。macOS 的文件名中写作 `darwin`。Windows 上的 mDNS 插件可以浏览服务，广播 DNS-SD 服务和绑定指定网卡的描述文档 HTTP 服务需要 macOS 或 Linux。[插件下载](https://github.com/arcships/rutis-network/releases)

下载与宿主匹配的安装包和同一版本的 `SHA256SUMS`。以在 Linux/amd64 上安装 TCP v0.1.0 为例：

```sh
mkdir tcp-v0.1.0 && cd tcp-v0.1.0
gh release download link/tcp/v0.1.0 --repo arcships/rutis-network \
  --pattern 'link-tcp-v0.1.0-linux-amd64.tar.gz' --pattern SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
tar -xzf link-tcp-v0.1.0-linux-amd64.tar.gz
```

将 `plugins/go/link-tcp` 放入两端宿主的 `runtimes.go.dir`。归档中的 `rutis.json` 是最小拨号示例，将对端和 mTLS 文件路径改为实际值，再执行 `rutis-host run rutis.json`。已有宿主可以将示例行并入现有配置。

使用 Go 1.24 或更高版本时，可以在仓库外按版本安装到同一插件目录。在自己的 Go 模块中执行 `go get github.com/arcships/rutis-network/link/tcp@v0.1.0` 即可导入 bridge。

```sh
mkdir -p plugins/go
GOWORK=off GOBIN="$PWD/plugins/go" go install github.com/arcships/rutis-network/link/tcp/cmd/link-tcp@v0.1.0
```

从源码构建时，可在仓库根目录执行 `go -C link/tcp build -o ../../plugins/go/link-tcp ./cmd/link-tcp`。

发布某个插件时，在已通过 CI 的 `main` 提交上推送该模块的新版本标签，例如 `link/tcp/v0.1.1`。只有版本标签会触发打包。Ubuntu runner 交叉编译该插件，一次发布五个平台包和一份 `SHA256SUMS`。TCP 包内附带示例 `rutis.json`。gRPC 包的 `plugins/go/` 中是宿主插件，`bin/` 中是独立运行目录或中继的命令。WebRTC 包内的 `browser/` 包含浏览器模块和类型声明。[发布工作流](../../.github/workflows/release.yml)

Go 常驻拨号可以直接使用下面的静态行。配置监听端口、CA 和本机证书，再设置 `reconnect: true`，即使监听端晚启动也会自动重连，无需配置控制服务。Go 静态行省略该选项时只拨一次，Node 参考拨号器也只拨一次。Go 受管拨号默认重试。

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

## 从任意 rutis 插件语言控制连接

在 TCP 行配置 `controlService`，例如 `"office-tcp"`。需要控制连接时，把该服务名加入已有调用方的 `inject`，并在两行中为它设置相同的 `isolate` 标签。调用方用自身语言的 SDK 配置目标、启停传输、查询或等待状态变化。只需自动连接时，也可直接给 TCP 行配置端口，由宿主独立启动。

托管拨号默认自动连接并重试。运行中改址会结束旧连接，再尝试新目标，显式停止后改址则等待下次启动。重载后使用部署配置。同一插件可通过 `rutis/loader` 挂载实例，由单独的 `go:link-tcp-attach` 行在管理插件启动或重启时交付已有连接的句柄。若要将 `wire:<plugin>` 行迁到另一端，先等待 TCP 行卸载，再以同一行 ID 创建新连接。[宿主配置、动态挂载与控制接口](../design/06-link-tcp-integration.md)

## TCP 字节流 bridge

Go 和 Node 均可配置 `admission.mode` 为 `open`、`invite` 或 `enroll`。两端必须显式启用 `rutis-admit/1`；首次连接使用独立分发的服务端 pin。监听端的 `grantDir` 为签发方私有目录，`audience` 对应本监听入口。将高熵 proof 的 SHA-256 小写十六进制摘要作为文件名 `<摘要>.json`，内容包含 `id`、`audience`、`operation` 和 RFC3339 `expiresAt`，可选 `onlineUntil`。客户端 `proofFile` 保存原始字节。监听端在回复前原子写入 `<摘要>.spent`；同一签发方的监听进程共享支持硬链接和持久写入的目录。

签发端配置 `issuerCert`、`issuerKey`。注册客户端配置独立的 `issuerCert`、本地 `enrollmentKey` 和新的 `certificateOut` 路径。Node 注册需要 OpenSSL；成功后用新证书连接配置了相同 `grantDir`、`audience` 和 `open` 的 mTLS 行。永久撤销可删除对应授权文件，并向在线的行推送同一 `id`。Go 的 `credentialService.acquire(role)` 可返回内存中的 `{ca, cert, key}` PEM 字节。Node 的同进程 `credentialService.acquire(host, signal)` 使用同一结构，`lifecycleReceiver.attach(control)` 接收控制对象。匿名连接可用句柄关闭。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

需要仅加密的 TLS 连接时，在拨号行显式设置 `"security":{"mode":"tls","verifyServer":"none"}`。该模式直接使用会话帧；邀请和注册要求验证服务端。mDNS 将裸 TCP 监听发布为 `rutis.tcp/v2`。使用时在发现配置中启用版本 2，将 offer 拨号适配器的 `securityMode` 设为 `plain`，省略 `serverName`，并绑定到裸 TCP 拨号行。版本 1 继续表示原有 mTLS。

Go 监听端的 `bindHost` 接受 IP 地址，默认回环。若允许所有可达客户端接入，在 Go 或 Node 拨号行和 Go 监听行都配置 `"security":{"mode":"plain"}` 与端口。Go 控制状态返回 `securityMode`。首次连接若已有可信服务端指纹，监听端配置 `"security":{"mode":"tls","clientAuth":"none","cert":"server.pem","key":"server.key"}`，拨号端配置 `"security":{"mode":"tls","pin":{"algorithm":"sha256-spki","hex":"<受信十六进制摘要>"}}`。此 TLS 1.3 监听端接受匿名客户端。两个拨号端也支持 Dim 的 `dim-ed25519-sha256-160` 指纹，pin 不符停止拨号。裸 TCP 段传输明文且无对端认证，管理服务应放在本地 isolate，只向匿名会话导出所需服务。原有 mTLS 行省略 `security` 并提供 `ca`、`cert`、`key`。

注册完成后，在同一监听行的 `security` 中设置 `"clientAuth":"require"` 和 `"ca":"client-issuer.pem"`，以原端口重载。持有该 CA 签发证书的客户端才能打开会话。宿主也可以在行上指定隔离的 `credentialService`，在 `security` 内只写 `mode` 和 `clientAuth`。监听器每次握手调用 `acquire("listen")` 取得 PEM 字节；首连只需 `cert`、`key`，要求客户端证书时还需返回 `ca`。更换服务端密钥时，应在客户端重连前分发新指纹。

监听宿主采用相同的运行时配置，行名使用 `go:link-tcp-listen`。配置服务端证书、私钥和专用于获准客户端的 CA。监听端绑定 IPv4 回环，拨号端可用 `host` 指向 DNS、IPv4 或 IPv6 地址。监听端口填 0 时由系统选择，启动后输出 `link/tcp listening 127.0.0.1:<port>`。每个通过准入的客户端独立挂载会话。卸载行会关闭监听器、进行中的 TLS 握手和已接入的连接。[Go 适配器](../../link/tcp/adapter.go) · [Go bridge](../../link/tcp/bridge.go)

需要自动发现端口时，发布端的 `go:tcp-offer-source` 订阅监听控制服务，接收端的 `go:tcp-offer-dial` 从发现服务选择一个匹配的 `rutis.tcp` v1 入口，配置本机的专属拨号器。CA、证书和私钥放在各自的 TCP 行中，预期服务端身份由接收端配置。[mDNS 配置与双端示例](../../discovery/mdns/README.zh-CN.md)

多成员组网时，把 mDNS 浏览服务注入 `go:peer-group`，再将各 TCP 说明适配器的发现来源改为组网行输出的服务。拓扑决定交付哪些出站说明，TCP 行验证预期对端。[拓扑配置与三节点环形示例](../../group/peer/README.zh-CN.md)

在仓库根目录运行以下检查。集成测试使用 Node ≥22.18、npm、OpenSSL 和支持控制 socket 的 Unix 宿主。测试编译 Go 二进制，启动真实 rutis 宿主，通过 Go 拨号插件和单次拨号的 TypeScript 参考实现调用远端服务。Rust 示例使用 Cargo。[TypeScript 参考实现](../../link/tcp/dial.ts) · [宿主测试](../../link/tcp/node/test/hosts.test.mjs)

```sh
go -C link/tcp test -race ./...
npm ci --prefix link/tcp/node
npm --prefix link/tcp/node run typecheck
npm --prefix link/tcp/node test
cargo test --locked --manifest-path examples/rust-listen/Cargo.toml
```

在拨号配置中设置 `"reconnect": true` 即可常驻重拨。只给端口时校验 `localhost`，显式指定 `host` 时默认按该名称或 IP 校验证书。通过回环转发其他服务时，用 `servername` 指定对端证书上的预期 DNS 名称。每次尝试会重新读取证书和私钥，可在轮换后恢复连接。每次连接创建新的会话和帧流。临时错误的输出形如 `link/tcp 127.0.0.1:7443 ECONNREFUSED (retry in 500ms)`。证书拒绝等待 30 秒，移除行会取消重试并关闭 socket。完整的帧格式和状态约定见 [TCP 设计](../design/06-link-tcp.md)。

TCP 允许空帧，每帧最多 16 MiB。在 0.23.0 上传大数据时，应用可以在同一会话上逐块发送，接收方按顺序重组。每块须为编码和元数据留出空间。集成示例用最多 4 MiB 的块完整传输了 17 MiB。单次大调用的自动分块等待 `sessions.open` 支持声明帧上限。[分块回显示例](../../link/tcp/node/test/fixtures/large.mjs) · [上游进展](https://github.com/arcships/rutis/issues/1411)

## 反向隧道

服务端机器运行 rutis 监听行和隧道客户端。中继机器运行隧道服务端，提供本地转发端口给 rutis 拨号行。拨号行连接转发端口，仍验证服务端机器的 TLS 证书。隧道凭据控制谁能建立转发；其他本地进程若能接触转发端口，应用监听器仍需验证该进程出示的客户端证书。

| 路由 | 使用方法 |
| --- | --- |
| frp | 中继运行 `frps -c link/tcp/tunnels/frps.toml`，服务端机器运行 `frpc -c link/tcp/tunnels/frpc.toml`。两份配置可在同一台机器直接配合使用。双方设置 `FRP_CONTROL_PORT`、`LINK_FORWARD_PORT` 和 `FRP_TOKEN_FILE`（只允许所属用户读取的文件，双方使用相同随机 token）。frps 还需 `FRP_CERT_FILE` 和 `FRP_KEY_FILE`，frpc 还需 `FRP_CA_FILE` 和 `LINK_LISTEN_PORT`。示例将控制和转发端口都绑定回环。跨机器时，把控制面的绑定地址、客户端连接地址和校验的服务端名称改为预期的私网路由。若拨号行位于中继机器，`proxyBindAddr` 保持回环。[frps](../../link/tcp/tunnels/frps.toml) · [frpc](../../link/tcp/tunnels/frpc.toml) |
| SSH 反向转发 | 在服务端机器执行 `link/tcp/tunnels/ssh-reverse.sh ~/.ssh/config relay 17443 7443`。先配置中继别名、授权用户密钥和受信任的 SSH 宿主密钥，SSH 服务端保留 `GatewayPorts no`。中继上的拨号行连接 17443，经隧道到达服务端本机的 7443。转发端口填 0 可让中继分配端口。[OpenSSH wrapper](../../link/tcp/tunnels/ssh-reverse.sh) |
| rathole / ngrok | rathole 将服务绑定地址转发到客户端监听端口，使用服务 token 和受保护的传输。ngrok TCP 通过账号凭据和供应商访问策略建立入口。绑定公网会让外部客户端接触转发端口，应保留应用双向 TLS 并限制入口范围。 |

运行真实隧道验收时，PATH 需要包含 `frpc`、`frps`（实测 0.72.0）、`ssh` 和 `ssh-keygen`。默认使用 `/usr/sbin/sshd`，也可用 `SSHD` 指定测试守护进程的路径。当前用户须能启动测试守护进程。两项测试都在回环上生成临时密钥、启动中继与两个宿主，并校验远端服务调用返回值。无需外部账号。在仓库根目录执行：

```sh
npm --prefix link/tcp/node run test:tunnels
```

## TypeScript 与 Python 的交接

在插件的 `inject` 声明 `rutis/sessions`。服务的 `open(far)` 挂载一个子会话并返回 `near`。该返回值表示可以收发消息；此时握手仍可能失败。Python 使用同样的回调形状。[open 实现](https://github.com/arcships/rutis/blob/v0.23.0/crates/rutis-bridge/src/session/plugin/open.rs)

| 方向 | 调用与完成条件 |
| --- | --- |
| 会话 → 网络 | `far.send(bytes)` 完成后才发送下一条；`far.close(why)` 释放连接。 |
| 网络 → 会话 | 每条完整消息依次等待 `near.receive(bytes)` 入队；网络结束时调用一次 `near.end(why)`。 |

在 `apply` 中，取得已验证的 socket 后可写成：

```ts
ctx.effect(() => { socket.destroy() })
const link = await openTcp(socket, ctx.use('rutis/sessions'))
link.done.catch(reportTransportError)
```

Node SDK 在卸载时直接调用传给 `effect` 的清理函数。清理只注册一次，依次逆序执行。0.21 的远程回调默认异步，需要等待写完成和接收入队。参考实现一次只写一帧，最大 16 MiB，大于 4 MiB 的合法帧同样能取得进展。这个界限仅覆盖 bridge 的在途写入。0.23 的 `open(far)` 使用默认无界的会话出站队列；要求端到端内存上限的部署应选择能设置 `outbound_limit` 的 Rust 接口。[TCP bridge](../../link/tcp/bridge.ts)

## Rust 监听和替换

```rust
let view = ctx.plugin(Session::new(admitted_channel));
(&view).await?;
```

需要按 ID 替换时，先调用 `Session::handshake(&ctx, admitted_channel).await?`，读取 `greeted.id()`。完整示例按 ID 保存挂载句柄：新连接握手成功后，给对应旧连接标记替换，等待旧会话及子插件卸载；旧通道以 `Close::Replaced` 关闭，随后挂载新会话。握手失败保留原会话。示例串行处理已准入连接；需要并发的监听器可并发握手，并按 ID 串行替换。需要显式出站上限时用 `Session::new(channel).options(options)` 或 `Session::handshake_with`。[监听实现](../../examples/rust-listen/src/lib.rs) · [已有 WebSocket 准入与拨号示例](../../examples/rust-listen/tests/loopback.rs)

0.23 的非 Rust 接口只返回 receive 和 end；同一连接行只有第一个会话注册寻址句柄。需要同 ID 替换的监听端应使用 Rust。SSH 用户名、证书主体和会话载荷都不应被 bridge 用于推断该 ID。

## 传输与故障的一致性要求

| 条件 | 可观察行为 |
| --- | --- |
| 短读、粘包、空帧 | TCP bridge 读取 4 字节大端长度和指定字节数，按发送顺序交付完整消息。基于换行的 pipe 使用对端约定的原有格式。 |
| 超限、截断 | 长度超过 16 MiB 时，在分配载荷前以 `frame-too-large` 失败。帧内 EOF 以 `truncated-frame` 失败。两者均关闭连接，释放会话。 |
| 慢端 | 写 Promise 随 socket 写入完成而完成；读端等待 receive，然后再交付下一条。新连接重新分帧，旧消息不重放。 |
| 结束与卸载 | 帧边界 EOF 对应 `end({kind:'done'})`。任一方向结束都关闭整个通道。会话或父插件卸载会关闭 socket，重复清理无副作用。 |
| 准入、命名与替换 | 准入失败时创建的会话数为零。会话以 Hello ID 命名远端插件。已准入的新连接握手失败时原会话继续工作；同 ID 替换仅影响对应旧会话。 |
| 断线重试 | 由 adapter 决定重连。约定为 0.5 秒起指数退避至 30 秒，稳定连接 60 秒后重置。已知准入拒绝每 30 秒重试，已知协议不兼容停止。非 Rust 无结构化会话握手结果，未知断开按传输错误处理。 |

`done`、`replaced`、`rejected`（带 reason）是 rutis 的关闭原因。TCP 字节流只能传达断开，WebSocket 可以传输 4002 或 4003。诊断记录连接地址、连接行和错误 code，凭据留在适配器。按 rutis 错误的 `code` 和 `data` 匹配，例如 `not-declared` 带 `data.service`。单次拨号示例把传输错误输出为 `link/tcp 127.0.0.1:<port> <code>`。跨语言测试套件在 [issue #10](https://github.com/arcships/rutis-network/issues/10) 跟踪。

## rutis 0.23 的 Cloudflare Tunnel

独立运行可指定 `credentialService`。connector 调用 `tunnelToken(ref)`，Access 调用 `accessToken(ref, hostname)` 获取 `{id, secret}`。按 `credentialRef` 撤销会中断对应子进程；文件模式的公开标识为 `connector` 或目标 hostname。外层进程退出与内层会话分别记录。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

Go 嵌入方可注册 `cloudflared.NewPlugin(CredentialProviders{…})`。connector 行可用 `credentialRef` 调用 `TunnelToken(ctx, ref)`；Access profile 可用自己的 `credentialRef` 调用 `AccessToken(ctx, ref, hostname)`。每个来源选择引用或文件。每个新子进程从宿主取得当时的值，只接收本角色的环境变量。停止再启动对应行，可轮换已运行子进程的凭据。

用 Go 1.24 或更新版本构建 `go:link-cloudflared`，在两端安装官方 `cloudflared`。源站 connector 行从文件读取命名隧道 token，拨号行用服务令牌文件建立本地 Access TCP 转发。可以使用宿主内置 WebSocket 行互连，或接入 #16 的 TCP 行使用端到端 mTLS。在管理服务及本地调用方所在行设置相同的隔离作用域。[两端配置与 Go 服务调用示例](../design/05-cloudflare-plugin-control.md)

在仓库根目录运行 `go -C link/cloudflared test -race ./...`。Linux 或 macOS 上可用 `RUTIS_HOST` 指定 rutis-host 0.23.0 的绝对路径，并将 `cloudflared` 放入 PATH，以运行无需云账号的集成测试。再用 `RUTIS_TCP_PLUGIN` 指定 #16 二进制的绝对路径，可测试 mTLS 互通，并验证 Cloudflared 管理进程被强制终止后，同一配置行能自动接管仍在运行的 TCP 行、恢复 RPC。执行 `go -C link/cloudflared test -race -count=1 ./...`。

## 设备插件连接 Go 云服务内的插件

可在服务端认证的独立 TLS 入口调用 `RegisterBearer(server, verifier)`。校验器返回公开授权 ID 和在线期限；凭据通过认证后才发送响应头。客户端可用 `credentialService.acquire(address)` 获取 scoped bearer，并使用配置的 TLS 信任根验证服务端。`Endpoint.BindManaged(row, name)` 提供服务端本地控制；明文 h2c 按句柄关闭。 [本地控制与游标](../../link/lifecycle/README.zh-CN.md)

使用宿主 TLS 凭据时设置 `tlsService`，在行的 `inject` 声明该服务，并与提供方配置相同的 `isolate` 标签。每次连接直连端点、目录或区域节点时，客户端调用 `material("dial", address)`。mTLS 返回 `{ca, cert, key}` PEM 字节，使用 bearer 的单向 TLS 返回 `{ca}`。宿主可通过 `credentialService.acquire(address)` 提供 bearer。云模式在解析和刷新注册时按目录地址获取 bearer，区域探测和隧道独立取得各自的 TLS 材料，目录 bearer 只发给目录。目录 bearer 最长 16384 字节，直连 bearer 最长 4096 字节。宿主撤权时可返回空 token，或返回带有 `credential-revoked` 错误码的 RPC 错误。已连接的云客户端遇到一次临时取证失败时，会把上次验证通过的 bearer 再交给目录验证身份和有效期。目录拒绝、宿主撤权、连续两次取证失败，或临时取证失败时目录也无法确认授权，都会结束当前流。

匿名 h2c 使用 `server, endpoint := grpclink.NewPlainServer()`；将端点绑定到对应行，在独立端口启动该 server。它只注册 `Tunnel`。客户端配置 `{"address":"127.0.0.1:7443","plaintext":true}`。所有可达客户端都可占用槽并访问宿主向该会话导出的服务。拨号方等到准入响应头才挂接。明文行拒绝云目录配置和 TLS 凭据。

设备插件调用云端插件的 `jobs.submitJob`。云端插件把任务交给同一进程里的调度器，再通过同一条 gRPC 流回调设备插件，报告排队进度。云服务使用同一端口提供普通 gRPC 健康检查。单独卸载云端插件时，rutis 服务撤下，调度器和健康检查继续工作。[云应用和内嵌插件](../../link/grpc/example/cloud/main.go) · [设备插件](../../link/grpc/example/device/main.go)

接入已有 Go 服务时，在启动应用自己的 gRPC server 前调用 `grpclink.Register(server, clientDNSName)`。配置双向 TLS，把 gRPC 收发消息上限都设为 `grpclink.MaxWireSize`。云端插件在 `Inject` 声明 `rutis/sessions`，在 `Apply` 中调用 `endpoint.Bind(row)`。监听端口和证书由云服务管理。每个已绑定的 endpoint 同时接纳一台设备，设备证书须经受信 CA 签发并匹配配置的名称。设备可以挂载 `go:link-grpc` 行，也可以在插件里调用 `MountClient`，通过返回对象在本地执行 `Start`、`Stop` 和 `Status`。

云服务停机时，先调用 `endpoint.Drain(ctx)`，再调用 `server.GracefulStop()`。Drain 永久停止该端点接纳设备，关闭当前隧道，并等待 rutis 会话清理完成。等待超时后可再次调用。清理期间，同一服务器上的其他 RPC 仍可用。日常单独卸载插件时，rutis 会自动解绑，之后可以重新挂载。

在仓库根目录使用 Go 1.26 或更新版本构建。两端各有一份 rutis 0.23.0 项目配置。把[云端配置](../../link/grpc/example/cloud/rutis.json)和[设备配置](../../link/grpc/example/device/rutis.json)里的 PEM 路径改为受信 CA 和各自的证书、私钥。示例在回环地址监听，证书 DNS 名分别为 `cloud.test` 和 `device.test`。分开部署时，填写云端可达的监听地址和设备的拨号目标。

```sh
go -C link/grpc build -o example/cloud/plugins/go/cloud-service ./example/cloud
go -C link/grpc build -o example/device/plugins/go/device ./example/device
go -C link/grpc build -o example/device/plugins/go/link-grpc ./cmd/link-grpc
```

在两个终端分别执行 `rutis-host run link/grpc/example/cloud/rutis.json` 和 `rutis-host run link/grpc/example/device/rutis.json`。在设备上执行 `rutis-host call --config link/grpc/example/device/rutis.json device.submit '"build"'`。刚启动的服务返回 `{"id":"job-1","progress":"job-1 queued"}`。在 macOS 或 Linux 上把 `RUTIS_HOST` 设为 rutis-host 的绝对路径，执行 `go -C link/grpc test -race -count=1 ./...`，即可使用临时证书验证两端和重连。

一条获准的流承载一个会话，每个 protobuf 帧携带一条 rutis 消息，上限 16 MiB。设备断线后按 0.5–30 秒退避重连。若云端返回 `PermissionDenied` 或 `Unauthenticated`，即使隧道已建立，设备也会记录该状态码，等待 30 秒再重试。设备每次重连都会重新读取 CA、证书和私钥。如果轮换中的证书与私钥暂不匹配，设备会继续退避重试。中断时请求可能已进入调度器，重新连接不会自动重放。Go 0.23 会话接口尚未向监听端暴露远端 ID，也没有配置会话总出站队列上限的接口。[传输协议](../../link/grpc/wire/link.proto)


## 只允许出站的宿主通过云中继连接

两端各挂载一行 `go:link-grpc`，配置租户内相同的配对名并互填对方为目标。目录认证两端、分配允许的区域并签发准入票据。两端向区域中继拨号后即可互相调用。设备还可以通过 `wire:go:worker-jobs` 在云宿主上运行插件。[部署双区域中继并运行 worker 示例](grpc-cloud.md)
