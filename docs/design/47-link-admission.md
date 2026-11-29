# 连接插件的首次准入、凭据轮换与断开通知

[English](47-link-admission.en.md) · [现有连接契约](01-link-plugin-contract.md) · [生命周期与覆盖评估](47-link-lifecycle.md) · [#47](https://github.com/arcships/rutis-network/issues/47) · [TCP #48](https://github.com/arcships/rutis-network/issues/48)

设计提案。盘点基线为 2026-11-29 的 [rutis-network main，b6c0ec1](https://github.com/arcships/rutis-network/tree/b6c0ec112c103af12c75ae7b78ca2daca578652c/link)，共 9 个插件目录。下文的接口与验收项用于后续实现。

**连接行决定谁可以使用这条通道，也向宿主说明这条通道提供什么保护。** 宿主可以允许所有能连到端口的客户端，也可以要求认证节点、服务端或双方实例。适配器执行选定的策略后，bridge 才调用 `open(far)`。在开放行上，任何获准连接的进程都可以自报 `Hello.endpoint`，使用宿主向该会话导出的服务。需要确认具体设备时，证明来自连接层。

## 部署可以选择哪些保护

每行分别说明**哪一段受加密和完整性保护、哪一方证明了什么身份、依据什么放行连接**。同样是 TCP，可能部署在受控机房、同机其他进程也能访问的回环接口，或 SSH 转发的末端。这些部署可以使用相同的帧格式，实际取得的保证不同。

| 策略 | 连接层能向本地宿主报告的事实 | 准入依据 |
| --- | --- | --- |
| 裸 TCP | 本段明文，双方均未证明身份。在路径上的一方可以读取或篡改消息。[TCP 规范](https://www.rfc-editor.org/rfc/rfc9293.html#name-security-and-privacy-consid) | 监听行显式接纳可达客户端，可选来源地址或网段限制。地址只参与过滤。 |
| 由外层保护 | 内层 TCP 仍是明文。只有外层适配器实际验证的区段和主体有证据，例如 SSH 跳板、Tailscale 节点或 Access 入口。 | 若行策略接受该边界，可以直接在内层建会话。若只取得一个转发端口，宿主看见的是端口，无法据此确认最终进程。 |
| 加密，未核实预期对端 | 显式选择只加密的 TLS 可以防被动读取，主动中间人仍可冒充目标。 | 适用于接受匿名对端的行。连接插件在此模式下不投递邀请 secret 或 bearer。 |
| 验证服务端 | 客户端通过 CA 与预期名称、预置 pin 或等效校验器认证服务端。服务端可以接纳匿名客户端。 | 若另需邀请或注册，客户端须先验证服务端，再提交证明。首次信任（TOFU）若启用，要单独标明首次观测，持久记录密钥，后续变化中止并请求重新授权。 |
| 双方认证或按授权配对 | 各端记录实际验证的主体，例如 mTLS 证书、libp2p Peer ID 或 RCP 静态公钥。bearer 能证明持有授权，只有绑定并验证实例密钥时才能证明特定实例。 | 按行配置的身份、授权或配对范围放行，可对该主体执行撤销。 |

状态和事件随连接报告所选模式，以及本端观察到的保护范围和对端证据。例如直连裸 TCP 报告 `{mode: "plain", protection: "none", peerAuth: "none"}`；经 SSH 转发时，TCP 行仍报告这个结果，SSH 行可以另报到跳板这段已加密且 host key 已验证。来源是部署声明时标明“已配置”，只有实际验证过才能报“已验证”。每种插件声明自己支持的组合，配置了不支持的组合就返回配置错误。

**开放行的服务范围。** rutis 0.23 会向已建立的会话导出根作用域的普通服务，并可通过宿主的插件目录处理远端挂载请求。连接状态中的 `peerAuth` 仅供观察。需要按信任范围区分访问时，宿主应在 `open` 前配置隔离，例如把凭据 provider 和管理服务放入本地 `isolate` 作用域。如果匿名客户端只能使用少数服务，可给开放入口单独的宿主，只装入其允许使用的服务和插件目录。仅用于注册的连接签发后结束，业务须通过后续获准的连接。[宿主导出规则](https://github.com/arcships/rutis/blob/v0.23.0/docs/guide/nodes.en.md#once-connected)

## 每条连接行的宿主接口

沿用各插件已有的行、嵌入 API 和本地控制服务。TCP 有 `configure` 和带游标的 `waitForChange`，RCP 的 Go、Kotlin 和 Swift 已有每次尝试重新取凭据的 provider，WebRTC 已有按配对注入信令的接口。以下是各语言要表达的语义，字段可按传输扩展。[TCP 行控制](06-link-tcp-integration.md) · [RCP 实现](https://github.com/arcships/rutis-network/tree/b6c0ec1/link/rcp) · [WebRTC 信令](08-link-webrtc.md)

| 输入或输出 | 约定 |
| --- | --- |
| 路由 | 地址、角色、选用的直连或中继、超时和重试策略可序列化。发现结果只提供寻址线索。预期对端、信任锚和策略来自本地配置或可信邀请。 |
| 本端凭据 | 嵌入方直接给内存中的证书链、密钥或协议支持的 signer、token、原生身份句柄。独立插件通过预先声明且隔离在本机的 provider 服务按行取材料或请求签名。配置文件只写服务名或已有文件路径。每次握手取得一致的材料与策略版本。 |
| 对端校验和准入 | 裸 TCP 行直接执行本地入口策略，不调用凭据 provider。需要验证时，可选 CA 和预期名称、公钥 pin、受信节点选择器或本地校验器。适配器把有类型的证据、方向、目标和尝试编号交给回调，并等待允许或拒绝。超时、取消、结果过期均关闭候选连接。 |
| 生命周期输入 | 宿主可更新某行的策略、替换某项凭据、撤销一个授权或停止行。变更带版本与影响范围。文件来源也要有明确的重载或变更通知入口。provider 同时说明凭据是仅在握手前有效，还是在到期时必须关闭在线连接。 |
| 生命周期输出 | 行提供本地订阅或带游标的阻塞等待。每条事件含行、连接实例、递增序号、阶段、原因和可重试性。旧实例结束时交付断开，新实例挂接后交付顶替并关联两个实例 ID。新挂接若失败，分别记录旧实例终止和候选失败。现有 `waitForChange` 返回最新快照，快速断开重连会合并状态。需要保留有界事件历史，游标包含行实例和序号。行重载或游标落后时，返回缺口、当前快照和新游标。事件和诊断只使用公开标识。 |

需要凭据的行可按下面的接口草图接入 provider。匿名行同样提供连接控制和事件。每个 provider 只服务于获准使用它的本地行，跨进程时用有类型的本地调用，配置 JSON 不携带函数或私钥。

```text
provider.acquire(row, attempt, role, target) → { revision, localCredential, peerPolicy }
provider.authorize(attempt, revision, verifiedEvidence) → allow(grantId) | deny(reason)
provider.enroll(attempt, revision, invitationProof, keyProof, requestId) → issued(credential) | deny(reason)
row.start() → rowInstance
row.stop(deadline) → stopped | stopping
row.close(rowInstance, connectionId) → closed | alreadyEnded | staleInstance
row.revoke(grantId, revision) → closed(connectionIds)
row.waitEvents(cursor) → { events, nextCursor, ended } | { gap, snapshot, nextCursor, ended }
```

**一次尝试的顺序。** 取得行策略和所需材料 → 建立路由 → 执行该模式要求的校验 → 确认策略版本仍有效 → 把通道交给 bridge。开放入口可以在 TCP 连通并通过本地入口策略后直接交接。要求远端确认的模式等待肯定应答，注册模式可以只交付新凭据再结束。发现和换路只能在满足本地保护要求的候选中选择。TLS 握手失败、pin 不符、provider 离线或缺少证书，都不能触发明文重试。

**轮换和竞争。** 按授权撤销时，以行实例、授权标识和预期版本为条件。过期变更返回版本冲突，不能撤销同名的新授权。行先校验整份新策略，再原子替换。替换与最终准入在同一行内串行裁决。旧版本在途回调即使稍后成功也不能挂载。撤销生效时阻止新通道和受影响旧通道的继续交付，取消对应握手与重试，关闭在线流，完成后报告事件。再拨时重新获取授权。中继票据或 TURN 凭据的续租若仍保有原来的端点授权，可以保留健康会话。换 pin、撤销设备或重置签发 CA 时，继续信任旧材料的连接必须退出。

**判死、重连和顶替。** 每条本地出站路径只运行一个重拨循环。双方都拨向中继时，各自负责本端这一段。使用协议自己的存活检测、有上限且可取消的退避，每次重连建新通道，旧消息不重放。认证失败等待新凭据或该适配器约定的一次刷新；版本不兼容停止。验证候选期间保留旧通道。按已认证的设备授权顶替时，先释放旧通道再挂接新通道。若挂接失败，槽空出，按策略恢复。按 rutis 的同一 `Hello` ID 顶替则要求宿主能在挂载前取得握手结果。仓库固定的 0.23.0 中，Rust 示例支持这一点，Go 等 `open(far)` 调用方应明确采用独占槽、每设备一行或报告忙。适配器能直接报告自己在 `open` 前做出的准入决定。[Rust 监听示例](../../examples/rust-listen/src/lib.rs)

**给宿主的错误。** 保留底层稳定原因，同时给出阶段和可执行的处理方式。例如 `route/unreachable` 可退避，`verify/no-trust-anchor` 需补本地信任，`verify/pin-mismatch` 停止并让宿主核实身份，`admit/peer-rejected` 等新授权，`admit/busy` 保留旧连接，`active/revoked` 终止当前授权。远端只透露“拒绝”或底层只返回 EOF 时，分别报告对端拒绝或传输结束。详细的本地原因留在作出决定的一侧。

## 九个插件逐项设计

### TCP · Go 拨号和监听、Node 参考拨号器

现有 `LoadTLSCredentials` 从文件读取 CA 和密钥对，`AdmitTLS` 强制双向 TLS，监听时固定一份配置。保留旧行的 mTLS、帧格式和导出的严格校验函数。为新策略增加运行时 TLS 配置入口，支持 CA/名称、明确标注算法和输入的 pin，以及宿主校验器。若同时要求 CA 和 pin，两项都须通过。受信邀请里的 pin 可以单独充当信任锚。使用内存配置时也要完成 TLS 持钥证明。Dim 现有 pin 是原始 Ed25519 公钥的 SHA-256 前 20 字节，与整张证书 DER 的摘要不同；由校验回调适配旧 token，通用插件无需解析 `DIM1`。[Go TLS 准入](../../link/tcp/adapter.go) · [Node 拨号](../../link/tcp/node/src/dial.ts) · [Dim 指纹实现](https://github.com/arcships/dim/blob/6c2cc550f246ca0a2d6de1e69bc3eb601c8f73ff/runtime/native-sharing/identity.go)

| 监听策略 | 拨号方和监听方各做什么 | 何时能开会话 |
| --- | --- | --- |
| 裸 TCP | 双端各自显式配置 `security.mode: plain`。直接拨号或监听，省略证书、pin、token 和 provider。 | TCP 建立并通过各自的本地策略后即可交接。线上第一条消息直接使用现有四字节大端长度前缀和 rutis 载荷，无 TLS、ALPN 或额外准入应答。 |
| TLS 仅加密 | 服务端提供密钥对。客户端显式选择 `security.mode: tls`、`verifyServer: none`；服务端允许匿名。 | TLS 握手完成后按匿名策略交接，报告 TLS 加密、未验证对端。若策略要求提交可复用凭据或证明目标身份，配置阶段即拒绝这一组合。 |
| 显式单向认证 | `clientAuth: none` 允许客户端没有证书。客户端校验服务端 pin 或 CA。监听方必须显式选择允许其入口内的匿名客户端。 | 仅当这就是部署要求的全部准入时，可以直接交接。这覆盖 #48 的单向用例。 |
| 邀请准入或注册 | 同样允许没有客户端证书。客户端先验证服务端，再在加密通道里提交邀请证明。监听端适配器调用宿主授权策略，并返回肯定应答或拒绝。签发方核实客户端新密钥的持有证明，并按当前授权签发。 | 持邀请即可进入时，服务端写完确认、拨号端读完确认后各自交接。要求注册后 mTLS 的策略只返回签发结果，本次两端 `open` 计数均为零，下一条 mTLS 连接才能承载业务。 |
| 已登记设备 | 同一行可切换到 `clientAuth: require`，校验客户端证书、授权和当前版本。拨号方仍校验服务端。 | 新版确认模式收到服务端准入应答后交接。无证书、旧 CA 或被撤销的客户端在交接前结束。 |

邀请交换及肯定应答使用显式协商的版本化 TLS ALPN，在第一条 rutis 帧前完成，设置长度、并发、握手时限，禁用早期数据。拟议标识为 `rutis-admit/1`。OPEN 和 INVITE 需要 READY 确认，证书注册返回 ISSUED。对端不支持所需模式即失败。旧 mTLS 对旧 mTLS 沿用现有字节流；TLS 1.3 的本地握手完成不足以证明远端已接受客户端证书。INVITE 的复用策略由宿主决定，ENROLL 使用一次性授权。提交后丢失签发应答须重新取得邀请。监听切换时废止旧授权的恢复票据并关闭旧流。完整握手与恢复握手都须按当前版本复核 pin、凭据和授权。若恢复时不能取得所需证据，就禁用该模式的会话恢复。使用 TCP keepalive 判死。当前 Go 行只绑定回环，直接服务局域网还需显式监听地址或接收嵌入方已绑定的 listener，回环继续作为默认值。[线协议与提交条件](48-tcp-admission.md) · [Go/Node 向量](vectors/tcp-admission-v1.json) · [TCP 测试](../../link/tcp/adapter_test.go)

裸 TCP 的拟议配置如下。以下回环地址适用于同一台机器上的两个宿主进程。跨机器时，监听方的 `bindHost` 选本机 LAN 地址或通配地址，拨号方的 `host` 填监听机实际可达的地址。

```json
[
  {"id":"incoming","name":"go:link-tcp-listen","config":{"bindHost":"127.0.0.1","port":7443,"security":{"mode":"plain"}}},
  {"id":"outgoing","name":"go:link-tcp-dial","config":{"host":"127.0.0.1","port":7443,"security":{"mode":"plain"}}}
]
```

`security` 省略时沿用旧 mTLS 配置校验，缺材料即配置错误。新策略把 TLS 材料或 provider 引用放在 `security` 内，禁止同时填写旧的顶层 `ca/cert/key`。这样要求额外 pin 或邀请校验的行交给 0.23 基线插件时，会因缺少旧必填字段而拒绝加载，避免旧插件忽略 `security` 后仍以普通 mTLS 接入。[旧版配置 schema](../../link/tcp/config.go) `plain` 与证书、pin、bearer 或 TLS 校验选项混配也报配置错误。同一监听入口固定一种传输模式，若要同时提供裸 TCP 和 TLS，开两行、用不同端口。变更模式会取消旧版本在途连接并关闭旧流，然后使用新策略重建。裸 TCP 仍执行 16 MiB 帧上限、背压、连接数限制、keepalive、EOF 清理和已配置的重连。可以按连接句柄断开，或收紧入口规则并关闭受影响的连接；匿名客户端可重新拨入仍然开放的入口。按设备身份吊销或顶替需要该行具备已验证的身份。

### WebSocket · WS 与 WSS 拨号和监听

当前已有无需客户端证书的首次连接。拨号方验证 WSS 后在 Upgrade 中发送 bearer，监听方验证 token、协商 `rutis.5`，单槽占用返回 503。将系统根、私有 CA、pin/校验器、服务端密钥对和按对端配置的 bearer 接入内存/provider，保留既有 Upgrade 与宿主互通。对一次性邀请，先完成可预检的 Upgrade 和策略检查、预留本地槽，再由签发方原子消费邀请；成功后才可发 HTTP 101。忙或预检失败保留邀请。若消费后写 101 失败，释放槽，邀请保持已用，由签发方重新发邀。并发请求最多一个能进会话。Ping/Pong 判死，撤销 bearer 时关闭由它准入的在线 socket。TLS 在反向代理终止时，代理可读 bearer 和明文；需要验证最终实例时使用透明转发到该实例的 WSS，或选择提供端到端验证的连接模式。[实现与互通](../../link/websocket/README.zh-CN.md) · [准入测试](../../link/websocket/plugin_test.go)

拟议的匿名 `ws://` 模式显式选择明文，通过 HTTP Upgrade、协商 `rutis.5` 并取得连接槽后即可交接。它沿用相同的消息边界和 Ping/Pong，不读取或发送 `Authorization`。现有 `wss://` 配对配置继续要求 TLS 和 bearer。两个入口可以分别部署。

### SSH · dial、listen、tunnel

三种角色先验证 SSH 跳板的 host key，并以用户密钥或 agent 登录。支持注入 host key pin/known-hosts 校验器和 signer/agent。现有 dial 与 reverse listen 在 SSH 转发流内再做 mTLS，这一层可复用 TCP 的首次邀请。如果部署只要求验证跳板，可显式选择在转发流内传裸帧，此时最终进程的身份为未验证。tunnel 只转发到配置的本地目标，目标监听器完成端点准入。SSH keepalive 和远端监听存活由外层管理；跳板密钥变化停止该隧道并关闭其流，内层设备撤销只关闭对应连接。分别报告 host key 拒绝、转发拒绝与最终对端校验失败。[拨号](../../link/ssh/dial.go) · [反向监听与转发](../../link/ssh/reverse.go)

### Tailscale · 系统守护进程、tsnet、指定节点与标签发现

入网由 Tailscale 的登录或节点注册完成。行用受信网络映射选择节点，使用 WhoIs、StableNodeID 和允许的对端/标签校验连接。首次连接到已授权节点无需业务证书。系统模式注入节点选择器和本机策略；tsnet 模式另支持宿主给注册凭据和实例状态存储。标签发现已有变更订阅、成员移除和按节点顶替，将相同的撤销语义扩展到指定节点，发出逐连接事件。监听本机守护进程的运行状态及节点过期事件，并用流的 I/O 错误判定具体连接已断开。每个节点独立退避，直连与 DERP 的切换继承同一节点授权。如果宿主要求认证一台机器上的特定进程，还须在 tailnet 流内使用端点验证，例如复用 TCP pin/邀请后再交给 bridge。这样 LAN 与 tailnet 可以验证同一把实例密钥。[节点校验](../../link/tailscale/network.go) · [成员变化与顶替](../../link/tailscale/discovery.go)

### Cloudflare Tunnel · connector 与 Access 拨号

connector 的 tunnel token 授权运行命名隧道，拨号方的 Access service token 授权访问入口。两者各有独立的 provider、有效期和错误阶段。命令行封装继续支持文件；内存材料只交给对应子进程，通过其支持的专用环境变量注入。若部署接受 Access 的入口准入，可在转发两端使用裸 TCP，并把能访问本地转发端口的进程计入信任范围。若要求认证最终实例，则内层使用 TLS pin、mTLS 或 WSS 策略，验证完成才交接。分别通知 connector 就绪、Access 失败、端点拒绝和业务通道断开。子进程退出后外层负责回收或重启，内层只管理自己的会话。更换隧道凭据重启受影响的子进程；撤销设备授权只关闭该端点通道。[现有子进程与 TCP 组合](../../link/cloudflared/run.go) · [cloudflared 运行参数](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/run-parameters/)

### gRPC · 内嵌服务与区域中继

内嵌端点现按 mTLS 客户端证书名准入，每个绑定端点一个活动槽。保留原有 `Register` 默认值；新增端点级策略，允许在已验证服务端的 TLS 上用受限 metadata 凭据首次准入。若共享 gRPC server 在 TLS 握手即强制客户端证书，应为首次注册配置独立入口，避免放宽同服务器其他 RPC。两端复用现有 admission header 确认后交接，Drain 关闭并等待活动流。证书、pin 和 bearer 均可由 provider 给出。[内嵌端点](../../link/grpc/endpoint.go) · [拨号确认](../../link/grpc/client.go)

拟议的明文 gRPC 由拨号方和服务端同时显式选择 h2c。嵌入方在独立的明文监听器和 gRPC server 上仅注册准备开放的方法，`Tunnel` 再执行匿名入口策略和占槽检查。拨号方只能在收到 admission header 后交接。已有 TLS 监听器上的其他 RPC 继续使用原策略。h2c 客户端拒绝目录 bearer 和区域票据。

云路径已有证书、API key 或 JWT 成员认证、目录授权和区域票据。保留租户、目标、配对和代次检查，按租约及 HTTP/2 keepalive 判死，重拨重新取目录票据。在线撤销复用现有成员刷新和中继代次隔离，只影响相应成员/配对。中继终止 gRPC 并转发消息，属于可读内容的受信方；宿主要求中继不可读时，可选用 RCP 的端到端模式。接入结构化 provider 后，原有 `Unauthenticated`、`PermissionDenied`、容量不足和区域不可用仍须可区分。[中继实现](../../link/grpc/relay.go) · [在线撤销与替换测试](../../link/grpc/cloud_test.go)

### WebRTC · Go/Pion 与浏览器

沿用可信信令 provider 的 `acquire/publish/receive`。首次邀请绑定两个获准成员、角色、`pairId`、有时限的 `attemptId` 和本轮 SDP。DTLS 验证受信 SDP 的证书指纹，双方核对可靠、有序的指定 DataChannel 才交接。宿主可以提供已有的登录/邀请授权和对端校验。ICE、STUN、TURN 决定路径。PeerConnection 进入 failed/closed 或 DataChannel 关闭时结束连接，短暂 disconnected 设恢复期限，超时后用新的 attempt 退避重拨。TURN 续租可通过 ICE restart 保住原通道及在途调用。增加逐配对撤销通知或有截止时间的在线授权，在规定时限内关闭 PeerConnection；协商时限和 TURN 租期各自独立。健康连接继续拒绝并发配对。[原生实现](../../link/webrtc/peer.go) · [浏览器实现](../../link/webrtc/web/src/browser/link.ts) · [WebRTC 安全架构](https://www.rfc-editor.org/rfc/rfc8827)

### libp2p · QUIC 直连与 Circuit Relay v2

拨号方固定最终 multiaddr 中的 Peer ID，监听方用 `allowPeer` 检查已认证的 RemotePeer。双方可通过可信邀请交换公开 Peer ID，无需 CA 或客户端证书。改为支持宿主注入本端私钥和允许的 Peer ID/校验器，跨中继仍验证最终 Peer ID；未获可信 Peer ID 时报告缺少信任锚。现有监听器拒绝额外流，拨号每次启动尝试一次。保留这两个默认行为，托管行可选用自动退避。增加对端准入确认的版本化流协议，避免拨号端在监听端拒绝前乐观 `open`。区分 QUIC 断开和中继预约到期。撤销一个 Peer ID 时关闭它的流；更换本端身份时重建拥有该密钥的 host。[校验与独占槽](../../link/libp2p/plugin.go) · [中继预约](../../link/libp2p/relay.go)

### RCP · Go、Kotlin、Swift，直连与 relay

WebRTC 的 DTLS、当前 libp2p 插件的安全传输和 RCP 的 Noise 均属各自协议。RCP 即使以回环 `ws://` 承载，设备之间仍执行 Noise。

现有 provider 每次尝试给出本地密钥、经独立验证的对端公钥、binding、角色和授权截止时间。首次连接复用 Noise KK 和双方加密 READY；若双方还未取得可信公钥，先经受信邀请或签发方分发公钥，再进入 RCP/1 握手。中继转发密文。沿用每设备一行、加密 PING/PONG、定向关闭和重新取凭据。补齐独立 Go 插件的本地 provider 服务、直连 WSS 的 TLS 材料注入，以及三端一致的在线撤销与事件。现有 `expiresAt` 是握手截止时间；需要在线失效的授权要显式给出撤销信号或在线期限。接收端在撤销后也须拒绝旧凭据重连。[配置与移动 API](https://github.com/arcships/rutis-network/blob/b6c0ec1/link/rcp/README.zh-CN.md) · [协议和共享向量](https://github.com/arcships/rutis-network/blob/b6c0ec1/link/rcp/wire.zh-CN.md)

## 仓库中其他相关入口

frp、rathole、ngrok 和 SSH 反向转发示例提供路由，最终端点按 TCP/WSS 策略准入。mDNS 及 peer-group 分别发布公开连接说明和选择拓扑，发现或换路后仍按本地行策略准入。现有 `rutis.tcp` v1 公告表示 mTLS；若发布裸 TCP，使用新版本并显式声明模式。只有本地允许该开放入口的行才可消费，旧客户端跳过未知版本。Rust listen 是已准入通道的顶替示例。iroh 是历史设计，实际 P2P 插件为 libp2p；若恢复 iroh，按可信 Endpoint ID/ticket 及监听准入验证端到端 QUIC，再打开流。ADB、usbmuxd 是设备链路提案；实现时用已授权 ADB 设备或已配对 iOS 设备建立转发，若需验证具体应用则叠加端点准入，设备拔出或取消信任时释放转发和会话。[TCP 隧道](06-link-tcp.md) · [连接说明](connection-descriptions.md) · [iroh 草案](09-link-iroh.md) · [设备链路 #8](https://github.com/arcships/rutis-network/issues/8)

## 一致性验收与落地顺序

复用 fake `Sessions.Open` 计数、可控时钟和本地对端。认证结果可在两端观察时，分别断言两端的计数和顺序。上线的旧协议只保证本端可观测的拒绝；承诺双端准入确认的新模式必须单独验收。

| 场景 | 可以判定通过的观测 |
| --- | --- |
| 开放行的服务边界 | 使用开放入口的实际宿主配置，匿名对端能调用预期服务，无法发现或调用本地凭据与管理服务，也无法挂载其目录之外的插件。 |
| 恢复握手和并发邀请 | 保存 TLS 恢复状态后换 pin 或撤销授权，再尝试恢复，受影响端 `open = 0`。两个并发 Upgrade 使用同一张一次性邀请，最多一个成功；消费后丢失 HTTP 101 时，旧邀请不能再次使用。 |
| 仅加密及匿名协议入口 | TLS 仅加密时，链路报告已加密、对端未验证。要求邀请证明的策略拒绝与该模式组合。匿名 WS 和内嵌 gRPC 分别完成 Upgrade 和 admission header 确认，线上不出现 bearer 或目录票据。 |
| 裸 TCP 首次连接和重连 | 无文件、无 provider 的 Go/Go 和 Node 拨号至 Go 监听都能双向 RPC。检查首帧、16 MiB 界限、断开事件和重连。两端报告明文、未验证，单次连接只 `open` 一次。按连接句柄关闭后，开放入口仍可接受新连接。 |
| 模式不匹配、策略切换和发现 | TLS 与裸 TCP 交叉连接无成功 RPC，TLS 端不 `open`。错误 pin、伪造的明文公告或缺省配置缺证书均不得触发明文尝试。明文切到 mTLS 要关闭已有裸流，晚到的旧回调不能重开。外层隧道通过验证时，内层状态仍如实报告实际保护。 |
| 首次连接，无预置客户端证书 | 在无凭据文件的进程里，用该适配器支持的可信输入成功建一条会话并双向调用。另测错 pin、过期邀请、未授权节点及无锚；作出拒绝的一端 `open = 0`，要求肯定应答的拨号方也为零。纯转发器始终为零，观察内层端点。 |
| 注册与兼容 | TCP 单向、邀请、已登记 mTLS 分别验收；测试错误 secret、重复提交、签发应答丢失和旧客户端连接新监听器。要求新版确认的连接遇旧端点须明确失败。再将带 pin 的新行交给旧插件，预期加载失败。Go 和 Node 用同一组 pin 向量。 |
| 在线轮换、撤销与竞争 | 同时保持 A、B 两个设备在线，让 A 的另一次握手停在校验回调。撤销 A 后，旧 A 停止交付，迟到结果不能挂载，旧凭据重连失败，新凭据可用，B 的 RPC 持续成功。单独验证 TURN 正常续租保留在途调用。 |
| 判死、顶替与通知 | 制造半断链、忙、授权拒绝和版本不符；核对原因、是否重试和退避取消。候选验证通过前保留原会话。如果释放旧通道后新挂接失败，分别记录旧会话终止和新挂接失败。订阅方即使赶上立即重连也能看到终止原因；历史已过期时取得缺口和快照。 |
| 中继、跨语言与输出 | 覆盖 SSH 反向流、Cloudflare 外层成功而内层拒绝、gRPC 目录与中继、WebRTC 直连/TURN、libp2p 直连/relay、RCP 三端直连/relay。核对各模式声明的信任终点，RCP 中继只能看到密文；事件、状态、日志及发现说明不含秘密。 |

第一批用 Go/Node 的裸 TCP 和旧 mTLS 验证两端兼容性，再落实 #48 的单向认证与邀请准入，并把 WSS 的原生 bearer、Tailscale 的节点授权、RCP 的公钥 provider 一起接入 #10 的同一组用例。这四种模型足以验证契约没有把 TLS 细节强加给其他协议。第二批复用 TCP 准入覆盖 SSH、Cloudflare 组合，接入 gRPC、WebRTC、libp2p 的原生确认和撤销，再完成跨语言与中继矩阵。[一致性测试 #10](https://github.com/arcships/rutis-network/issues/10)
