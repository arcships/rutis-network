# 原生 QUIC 连接

Go 拨号与监听插件通过 UDP 和双向 TLS 连接两个 rutis 宿主。每条连接通过[共享分帧桥](../tcp/bridge.go)承载一个会话。使用 Go 1.26 及以上版本和 rutis-host 0.23.0。[English](README.md)

## 本机双宿主

在 `link/quic` 中构建。以下示例使用两个独立宿主配置、一份私有 CA 和两套 PEM 密钥及证书，分别用于服务端和客户端认证。服务端证书的 DNS 名需包含 `localhost`。在证书及 `plugins/go` 所在目录启动两个宿主。

```sh
go build -o ./plugins/go/link-quic ./cmd/link-quic
```

将监听端配置保存为 `server.json`。端口填 0 时自动选择可用 UDP 端口，监听端会输出实际绑定地址。

```json
{
  "id": "server",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [
    {
      "id": "in", "name": "go:link-quic-listen",
      "config": { "address": "127.0.0.1:7443", "ca": "ca.pem", "cert": "server.pem", "key": "server.key" }
    }
  ]
}
```

将拨号端配置保存为 `client.json`。省略 `serverName` 时，拨号端校验 `address` 中的主机名或 IP。

```json
{
  "id": "client",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [
    {
      "id": "out", "name": "go:link-quic-dial",
      "config": {
        "address": "127.0.0.1:7443", "serverName": "localhost",
        "ca": "ca.pem", "cert": "client.pem", "key": "client.key"
      }
    }
  ]
}
```

分别在两个终端运行 `rutis-host run server.json` 和 `rutis-host run client.json`。在宿主中增加自己的服务行即可使用。[宿主测试](test/hosts.test.mjs)会生成临时凭据并验证双向服务调用。安装 Node.js、Go 和 OpenSSL 后，在仓库根目录依次运行 `npm ci --prefix link/tcp/node` 和 `make integration-quic` 可复现。

## 凭据与生命周期

- 如需宿主注入，移除三个文件路径，设置 `credentialService` 为本地服务名，在连接行的 `inject` 声明该服务，并在连接行和提供方的 `isolate` 中为它指定相同的私有标签。每次拨号调用 `acquire("dial")`，每次收到 TLS 握手调用 `acquire("listen")`，均返回 `{ca, cert, key}` PEM 字节。文件模式的监听器在每次绑定时读取凭据，轮换文件后需重载该行。
- 文件尚未就绪、监听端晚启动或断连后，在 500 毫秒至 30 秒之间退避重试。出现 `invalid-credentials` 时检查本地 PEM 和凭据提供方，出现 `certificate-rejected` 时核对服务端证书链和名称，超时时检查 UDP 路径。卸载连接行会取消该行的尝试并关闭所属连接。
- 可以在私有作用域内用 `lifecycleService` 提供[本地控制](../lifecycle/README.zh-CN.md)。对端授权标识为 `spki:` 加已验证的叶证书 SubjectPublicKeyInfo 的 SHA-256 小写十六进制摘要。会话身份由对端在 Hello 中注册。每个监听行最多同时处理 32 个客户端，含等待建流的连接。Go SDK 对每行只暴露一个可寻址的会话句柄，不支持同 ID 顶替。

## 调用独立 quic-go 程序

[独立对端示例](example/peer/main.go)直接使用 quic-go 完成 TLS 握手、建流和分帧，再将消息按行交给 Go SDK 的 `advanced.ServeConn`。该程序只服务一条连接，提供 `quic-echo` 插件。把它编译到宿主插件目录以外。

```sh
go build -o ./peer ./example/peer
```

沿用上面的 PEM 文件。每次运行一组，分别在两个终端启动宿主和独立对端，先启动负责监听的一方。启动前，在宿主配置的 `rows` 数组追加表中对应的一行。

| 宿主命令 | 追加的宿主配置行 | 独立对端命令 |
| --- | --- | --- |
| `rutis-host run server.json` | `{"id":"remote","name":"in:quic-echo"}` | `./peer -cert client.pem -key client.key` |
| `rutis-host run client.json` | `{"id":"remote","name":"out:quic-echo"}` | `./peer -listen -cert server.pem -key server.key` |

执行 `rutis-host call --config server.json echo.reply '"hello"'`，第二组改用 `client.json`。返回值包含消息和独立对端的进程 ID。程序默认使用 `127.0.0.1:7443`、`ca.pem` 和服务端名称 `localhost`，可分别用 `-address`、`-ca`、`-server-name` 覆盖。

## 互通与安装验收

在仓库根目录先运行 `npm ci --prefix link/tcp/node`，再执行以下检查。

- `make integration-quic` 验证独立对端互换拨号和监听角色后均可完成 RPC。[撤权测试](test/revoke.mjs)还让两个持有不同密钥的客户端接入同一个监听行。撤销 A 后，验证旧凭据重试被拒，原行更换密钥和证书后能重新连接。B 始终保持原连接实例并可双向调用服务。
- 在 macOS 或 Linux 运行 `scripts/test-quic-archive.sh --candidate` 可构建当前平台候选包、校验摘要，并在两个真实宿主中运行解包后的插件。已下载平台归档与 `SHA256SUMS` 时，运行 `scripts/test-quic-archive.sh /path/to/assets v0.1.0`，版本替换为实际标签版本。
- `link/quic/v*` 发布工作流构建 Linux 和 macOS 的 amd64、arm64 归档以及 Windows 的 amd64 归档，在 Linux/amd64 上运行安装验收后发布。

## 独立对端的线协议

1. 使用 UDP 地址和端口、QUIC v1、TLS 1.3、ALPN `rutis-quic/1`。两端验证对方的证书链，拨号端还验证监听端名称。调用 `Listen` 前须提供用于校验客户端的信任根。凭据晚到时，在信任根就绪后重新调用。握手通过后才能挂接会话，每条会话使用独立 QUIC 连接。
2. 拨号端开启客户端双向流 0，写入一个字节 `01`（十六进制）。监听端读到后回复同一字节。第一次写入使对端能发现新流，应答确认双向准入已完成。每条已接收连接的建流等待上限为十秒。禁用单向流和 0-RTT。
3. 此后两个方向按相同规则分帧。四字节无符号大端整数表示随后的有效负载字节数，上限 16 MiB，允许空帧。接收方每次读取并处理一个完整帧。长度超限或帧截断均结束会话。Hello 和 RPC 由 rutis 会话处理。
4. EOF、流重置、QUIC 连接关闭都会结束本会话的双向收发。主动关闭使用 QUIC 应用错误码 0，流前导字节错误使用码 1。

在本目录运行 `go test -race ./...`。独立对端直接使用 quic-go 构造流和帧，分别作为拨号端、监听端交换数据。回归还覆盖 ALPN 错误、缺少客户端证书、不受信的服务端证书、连续帧顺序、超限拒绝和 4 KiB QUIC 接收窗口下的发送背压。[QUIC v1](https://www.rfc-editor.org/rfc/rfc9000.html) · [QUIC 的 TLS 握手](https://www.rfc-editor.org/rfc/rfc9001.html) · [分帧桥](../tcp/bridge.go)
