# Native QUIC stream

The transport in `internal/transport` implements the stream setup for #105. A native rutis link can pass the returned `net.Conn` to the shared length-prefixed session bridge. The standalone rutis plugin and installation package are tracked in [#105](https://github.com/arcships/rutis-network/issues/105). [中文](README.zh-CN.md)

## Wire agreement for an independent peer

1. Connect to a UDP host and port using QUIC v1, TLS 1.3 and ALPN `rutis-quic/1`. Both endpoints verify the other’s certificate chain. Supply the listener’s client trust roots before calling `Listen`. If credentials arrive later, call `Listen` once the roots are available. The dialer verifies the listener’s name. Complete the handshake before opening a session. The transport uses a dedicated QUIC connection for each session.
2. The dialer opens client-initiated bidirectional stream 0 and writes one byte `01` (hex). The listener reads it and replies with the same byte. This first write makes the new QUIC stream visible to the listener. The response confirms mutual admission before the dialer hands the stream to its session. The setup timeout is ten seconds per accepted connection. The transport disables unidirectional streams and 0-RTT.
3. After the response, both directions carry the same frames. A four-byte unsigned big-endian payload length precedes exactly that many bytes, up to 16 MiB. Empty payloads are valid. A reader waits for a complete frame and processes it before reading the next. An oversized length or truncated frame terminates the session. The rutis session provides Hello and RPC.
4. EOF, stream reset and QUIC connection closure end this session in both directions. A local close ends its dedicated connection with QUIC application code 0. An invalid stream introduction closes it with code 1.

Run `go test -race ./...` from this directory. A separate quic-go endpoint constructs its stream and bytes directly, exchanging data in each role. Tests also cover ALPN mismatch, missing client certificate and an untrusted server. [QUIC v1](https://www.rfc-editor.org/rfc/rfc9000.html) · [TLS for QUIC](https://www.rfc-editor.org/rfc/rfc9001.html) · [Frame bridge](../tcp/bridge.go)
