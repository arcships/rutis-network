# MQTT 5 设备消息服务

[English](README.md)

`go:protocol-mqtt` 作为 MQTT 5 客户端，把现有 broker 上的主题交给本地应用插件。每行管理一个 Client ID、一组普通订阅和一个有界队列。首版支持 TCP、TLS、QoS 0/1、保留消息和请求关联。共享订阅、QoS 2、WebSocket 和本地持久化不在首版范围内。

## 安装发布包

从 [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/mqtt/v0.1.0) 下载对应系统和架构的归档与 `SHA256SUMS`，校验 SHA-256 后把归档内的 `plugins/go/` 解压到宿主项目。Linux 和 macOS 提供 amd64、arm64，Windows 提供 amd64。也可用 `go install github.com/arcships/rutis-network/protocol/mqtt/cmd/protocol-mqtt@v0.1.0`，再将生成的可执行文件放入 `plugins/go/`。已安装时可跳过下面的构建命令。

## 配置

从仓库根目录构建。替换 broker 地址、账号和文件路径，将下列配置保存为 `rutis.json`，运行 `rutis-host run rutis.json`。宿主版本为 0.23.0。

```sh
mkdir -p plugins/go
sh scripts/in-go-module.sh protocol/mqtt go build -o ../../plugins/go/protocol-mqtt ./cmd/protocol-mqtt
```

```json
{
  "id": "collector",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [{
    "id": "meter", "name": "go:protocol-mqtt",
    "isolate": { "topics": "instruments" },
    "config": {
      "service": "topics", "broker": "mqtts://broker.example.org:8883",
      "clientID": "collector-01", "username": "collector",
      "passwordFile": "/keys/mqtt.password",
      "subscriptions": [
        { "filter": "lab/+/reading", "qos": 1 },
        { "filter": "result/collector-01", "qos": 1 }
      ],
      "publishTopics": ["command/sample"],
      "sessionExpirySeconds": 120, "resumeOnStart": true,
      "clearOnUnload": false, "queue": 32
    }
  }]
}
```

- 地址需要显式端口。`mqtts://` 校验主机名和系统信任链，私有 CA 可用 `ca` 指定 PEM 文件。`mqtt://` 为明文，仅在可信的隔离环境中使用。`passwordFile` 要求同时设置 `username`，按原始字节读取，包含文件末尾的换行。更新凭据后重新加载该行。
- 每个活跃客户端使用独立的 `clientID`。至少配置一个订阅或发布主题。`subscriptions` 最多 256 个普通过滤器，支持 `+` 和 `#`。`publishTopics` 只允许逐一列出的完整主题。建议同时设置 broker ACL。
- `sessionExpirySeconds` 默认 0。正值请求 broker 在断线后保留会话。首次加载默认 Clean Start，`resumeOnStart: true` 尝试恢复同一 ID 的会话。首次接入会核对当前过滤器并发送订阅，已有订阅不重复请求保留值。更换过滤器时可用一次 Clean Start 清除 broker 里的旧订阅，插件也会过滤掉当前配置未授权的旧主题。
- 断线后一秒重连。若 broker 报告会话仍在且本行之前已成功订阅，继续使用该会话。会话丢失则重建订阅。卸载停止重连并发送 DISCONNECT。`clearOnUnload: true` 在可用连接上请求会话立即过期，否则沿用配置的过期时间。离线卸载或异常退出时以 broker 的实际过期策略为准。

## 调用

消费行使用 `"inject":["topics"]` 和同样的 `"isolate":{"topics":"instruments"}`。在 `status().phase` 为 `ready` 后发布。以下片段展示一次发布和一次读取。

```js
const topics = ctx.use('topics')
const receipt = await topics.publish({
  topic: 'command/sample', qos: 1, retain: false,
  payload: Uint8Array.of(1), responseTopic: 'result/collector-01',
  correlationData: Uint8Array.of(0, 42)
})
const message = await topics.receive()
```

- `publish` 接受最长 1 MiB 的二进制载荷。QoS 0 成功写入后返回 `brokerAck: false`，QoS 1 收到成功 PUBACK 后返回 `brokerAck: true` 及 `reasonCode`。离线调用立即失败。超时后投递结果可能未知，设备应根据请求 ID 处理重试。
- `receive()` 等待队列中的下一条消息。消费者共享队列，需按 `topic` 和 `correlationData` 分派回复并自行设置业务超时。其他字段有 `payload`、`qos`、`retained`、`duplicate`、`packetID`、`receivedAt` 和可选 `responseTopic`。保留值的新鲜度依据设备载荷中的采集时间判断。DUP 反映协议重投，插件原样交付。
- `queue` 为 1–256，默认 32。队列满时丢弃新到的 QoS 0 消息。QoS 1 满队列时在确认前断开，持久会话可重投。正常入队后 MQTT 客户端即可确认。应用需要可靠执行时应另行发送携带请求 ID 的结果。重启会丢失本地内存中的未消费消息和在途状态。
- `status()` 提供 `phase`、`lastError`、`connections`、`sessionPresent`、`subscribeCount`、`queued`、`queueFull`、`filtered`。可据此区分拨号、TLS、认证、订阅错误和恢复状态。

## 验收

准备 Docker、Go 和 Node。运行[回归测试](test/hosts.test.mjs)会按镜像摘要启动 Mosquitto 2.1.4 和 `mosquitto_pub`，端口只发布到本机回环。测试覆盖错误凭据、双订阅扇出、晚订阅、保留值、命令回执、连接中断、阻断 PUBACK 后的真实重投、会话清除与恢复、队列满和卸载。测试结束自动回收容器。

```sh
make go-check GO_MODULES=protocol/mqtt
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh protocol/mqtt node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

在 Linux 或 macOS 安装上述测试依赖后，从仓库根目录运行 `scripts/test-protocol-archive.sh protocol/mqtt --candidate` 可构建、解压并验收本机候选包。将 `--candidate` 换成 `/path/to/assets v0.1.0` 可验证下载的归档与摘要，宿主直接加载解包后的二进制。

[MQTT 5 标准](https://docs.oasis-open.org/mqtt/mqtt/v5.0/os/mqtt-v5.0-os.html) · [接入设计](../../docs/research/communication-protocols.md)
