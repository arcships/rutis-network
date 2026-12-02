# 原生 QUIC 流

`internal/transport` 实现 #105 的流建立过程。原生 rutis 插件可以把返回的 `net.Conn` 交给共用的长度前缀会话桥。独立宿主插件及安装包由 [#105](https://github.com/arcships/rutis-network/issues/105) 跟踪。[English](README.md)

## 独立对端的线协议

1. 使用 UDP 地址和端口、QUIC v1、TLS 1.3、ALPN `rutis-quic/1`。两端验证对方的证书链，拨号端还验证监听端名称。调用 `Listen` 前须提供用于校验客户端的信任根。凭据晚到时，在信任根就绪后重新调用。握手通过后才能挂接会话，每条会话使用独立 QUIC 连接。
2. 拨号端开启客户端双向流 0，写入一个字节 `01`（十六进制）。监听端读到后回复同一字节。第一次写入使对端能发现新流，应答确认双向准入已完成。每条已接收连接的建流等待上限为十秒。禁用单向流和 0-RTT。
3. 此后两个方向按相同规则分帧。四字节无符号大端整数表示随后的有效负载字节数，上限 16 MiB，允许空帧。接收方每次读取并处理一个完整帧。长度超限或帧截断均结束会话。Hello 和 RPC 由 rutis 会话处理。
4. EOF、流重置、QUIC 连接关闭都会结束本会话的双向收发。主动关闭使用 QUIC 应用错误码 0，流前导字节错误使用码 1。

在本目录运行 `go test -race ./...`。独立对端直接使用 quic-go 构造流和帧，分别作为拨号端、监听端交换数据。回归还覆盖 ALPN 错误、缺少客户端证书以及不受信的服务端证书。[QUIC v1](https://www.rfc-editor.org/rfc/rfc9000.html) · [QUIC 的 TLS 握手](https://www.rfc-editor.org/rfc/rfc9001.html) · [分帧桥](../tcp/bridge.go)
