# IPv4 UDP 数据报服务

[English](README.md)

用 `go:protocol-udp` 接收局域网仪表的原始单播和组播报文。每行独占一个 UDP socket，向同一宿主中获准的插件提供一个服务。设备无需运行 rutis。载荷解码、设备身份、序号和业务回执由使用方处理。

## 安装发布包

从 [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/udp/v0.1.0) 下载对应系统和架构的归档与 `SHA256SUMS`，校验 SHA-256 后把归档内的 `plugins/go/` 解压到宿主项目。Linux 和 macOS 提供 amd64、arm64，Windows 提供 amd64。也可用 `go install github.com/arcships/rutis-network/protocol/udp/cmd/protocol-udp@v0.1.0`，再将生成的可执行文件放入 `plugins/go/`。已安装时可跳过下面的构建命令。

## 配置

从仓库根目录构建，将配置保存为 `rutis.json`，运行 `rutis-host run rutis.json`。示例使用 rutis 0.23.0。Linux 回环接口用 `lo`，macOS 改为 `lo0`，实际部署请填接入设备网络的接口名。

```sh
mkdir -p plugins/go
sh scripts/in-go-module.sh protocol/udp go build -o ../../plugins/go/protocol-udp ./cmd/protocol-udp
```

```json
{
  "id": "collector",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [{
    "id": "datagrams", "name": "go:protocol-udp",
    "isolate": { "meter": "instruments" },
    "config": {
      "service": "meter", "bind": "0.0.0.0:7444",
      "interface": "lo", "groups": ["239.255.82.73"],
      "maxBytes": 1472, "queue": 64, "sendPerSecond": 100
    }
  }]
}
```

`bind` 使用 IPv4 字面地址和端口，`0` 端口由系统分配。仅用本机单播可改用 `127.0.0.1:7444` 并去掉 `interface`、`groups`。指定接口时只接收来自该接口的报文，具体绑定地址须属于该接口。单播出站路由由系统选择。组播要求显式接口和 `0.0.0.0` 绑定，出站组播使用该接口。`groups` 指定启动时加入的组，卸载时关闭 socket 并释放全部成员资格。

## 使用

消费行设置 `"inject":["meter"]` 和相同的 `"isolate":{"meter":"instruments"}`。只有受信任的调用方应持有该服务，它可以向指定地址发包。以下示例在消费插件中调用。

```js
const meter = ctx.use('meter')
const { from, receivedAt, payload } = await meter.receive()
const submitted = await meter.send('127.0.0.1:7555', Uint8Array.of(0, 255))
```

- `receive()` 等待下一个完整报文，返回来源 `IP:端口`、UTC 接收时间和二进制载荷。保留零长度报文。多个调用者竞争同一队列。来源地址仅表示本次观察到的路径。
- `send(to, payload)` 返回本机提交的字节数。到达、去重和重传由设备协议规定。发送间隔至少为一秒除以 `sendPerSecond`，过快返回 `rate-limited`。
- `join(group)` 和 `leave(group)` 按 IPv4 组地址幂等操作。退组后已入队的报文仍可读取。
- `status()` 返回 `local`、`groups`、`queued`、`closed` 以及累计计数 `oversized`、`queueFull`、`filtered`、`rateLimited`。超长或截断报文整包丢弃，队列满时丢弃新报文。这些计数只覆盖插件观察到的本地情况。用设备序号检查端到端缺失。
- 示例使用默认限制。`maxBytes` 可设为 1–65507，`queue` 为 1–4096，`sendPerSecond` 为 1–100000。根据实际网络和内存调整。

## 验收

[宿主回归](test/hosts.test.mjs) 在回环上启动真实宿主和两个独立的 UDP 对端。用 `1、3、3、2` 序列验证缺号、重复和乱序，检查二进制内容、来源、超限丢弃、组播双向收发、退组、重新加入和卸载后的端口复用。单测另测队列满、限速、空包和取消。

```sh
make go-check GO_MODULES=protocol/udp
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh protocol/udp node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

在 Linux 或 macOS 安装上述测试依赖后，从仓库根目录运行 `scripts/test-protocol-archive.sh protocol/udp --candidate` 可构建、解压并验收本机候选包。将 `--candidate` 换成 `/path/to/assets v0.1.0` 可验证下载的归档与摘要，宿主直接加载解包后的二进制。
