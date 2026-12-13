# Native QUIC link

Use the Go dial and listen plugins to connect two rutis hosts over UDP with mutual TLS. Each connection carries one session through the [shared frame bridge](../tcp/bridge.go). The source targets Go 1.26+ and rutis-host 0.23.0. [中文](README.zh-CN.md)

## Two local hosts

Build in `link/quic`. The following examples use two separate host configurations, a private CA and distinct PEM key pairs issued for server and client authentication. Include `localhost` in the server certificate’s DNS names. Run both commands below the examples from the directory containing the certificates and `plugins/go`.

```sh
go build -o ./plugins/go/link-quic ./cmd/link-quic
```

Save the listener as `server.json`. Port 0 requests an available UDP port and the listener prints the bound address.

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

Save the dialer as `client.json`. Without `serverName` the dialer verifies the host in `address`.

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

Run `rutis-host run server.json` and `rutis-host run client.json` in separate terminals. Add your own service rows to the hosts. The [host test](test/hosts.test.mjs) creates temporary credentials and calls services in both directions. Reproduce it from the repository root with Node.js, Go and OpenSSL using `npm ci --prefix link/tcp/node` and `make integration-quic`.

## Credentials and lifecycle

- Instead of the three files, set `credentialService` to a local service name. Include the name in the link row’s `inject` and give it the same private `isolate` label on the provider and link rows. The service returns `{ca, cert, key}` as PEM bytes from `acquire("dial")` on each dial attempt or `acquire("listen")` on each incoming TLS handshake. File-based listeners read once per bind. Reload that row to rotate files.
- Missing files, a late listener or a dropped connection cause retries from 500 ms to 30 s. Check `invalid-credentials` for local PEM or provider problems and `certificate-rejected` for a failed server chain or name check. Confirm the UDP route on timeouts. A row unload cancels its attempts and closes its connections.
- Optional [local lifecycle controls](../lifecycle/README.md) use `lifecycleService` in a private scope. Each verified peer’s grant is `spki:` followed by the lowercase SHA-256 hex digest of its leaf certificate’s SubjectPublicKeyInfo. The peer supplies its own session identity in Hello. The listener handles up to 32 clients including pending stream introductions. The Go SDK exposes one addressable session handle per row and does not replace peers with the same ID.

## Call a separate quic-go program

The [example runtime](example/peer/main.go) uses quic-go directly for TLS, stream setup and framing. It passes newline-delimited messages to the Go SDK’s `advanced.ServeConn`. The runtime serves one connection and provides a `quic-echo` plugin. Build it outside the host’s plugin directory.

```sh
go build -o ./peer ./example/peer
```

Use the same PEM files as above. Run one pair at a time, starting the listener first. Use separate terminals for the host and peer. Add the indicated second row to the host’s `rows` array before startup.

| Host command | Extra host row | Independent peer command |
| --- | --- | --- |
| `rutis-host run server.json` | `{"id":"remote","name":"in:quic-echo"}` | `./peer -cert client.pem -key client.key` |
| `rutis-host run client.json` | `{"id":"remote","name":"out:quic-echo"}` | `./peer -listen -cert server.pem -key server.key` |

Call `rutis-host call --config server.json echo.reply '"hello"'` or substitute `client.json` for the second pair. The reply contains the message and the peer process ID. The program defaults to `127.0.0.1:7443`, `ca.pem` and server name `localhost`. Override them with `-address`, `-ca` and `-server-name`.

## Verify interoperability and installation

Run `npm ci --prefix link/tcp/node` from the repository root before the following checks.

- `make integration-quic` checks RPC with the standalone program in both roles. The [revocation test](test/revoke.mjs) also connects two clients with different keys to a single listener. It revokes A, observes a rejected retry with the old key, then replaces A’s key pair without reloading the row. B keeps the original connection and continues to call services in both directions.
- `scripts/test-quic-archive.sh --candidate` builds a candidate archive on macOS or Linux, verifies its checksum and runs the installed binary in two real hosts. For downloaded archives and `SHA256SUMS`, use `scripts/test-quic-archive.sh /path/to/assets v0.1.0` with the actual tag version.
- The `link/quic/v*` release workflow builds archives for Linux and macOS on amd64 and arm64, and Windows on amd64. It runs the installed-host test on Linux/amd64 before publication.

## Wire agreement for an independent peer

1. Connect to a UDP host and port using QUIC v1, TLS 1.3 and ALPN `rutis-quic/1`. Both endpoints verify the other’s certificate chain. Supply the listener’s client trust roots before calling `Listen`. If credentials arrive later, call `Listen` once the roots are available. The dialer verifies the listener’s name. Complete the handshake before opening a session. The transport uses a dedicated QUIC connection for each session.
2. The dialer opens client-initiated bidirectional stream 0 and writes one byte `01` (hex). The listener reads it and replies with the same byte. This first write makes the new QUIC stream visible to the listener. The response confirms mutual admission before the dialer hands the stream to its session. The setup timeout is ten seconds per accepted connection. The transport disables unidirectional streams and 0-RTT.
3. After the response, both directions carry the same frames. A four-byte unsigned big-endian payload length precedes exactly that many bytes, up to 16 MiB. Empty payloads are valid. A reader waits for a complete frame and processes it before reading the next. An oversized length or truncated frame terminates the session. The rutis session provides Hello and RPC.
4. EOF, stream reset and QUIC connection closure end this session in both directions. A local close ends its dedicated connection with QUIC application code 0. An invalid stream introduction closes it with code 1.

Run `go test -race ./...` from this directory. A separate quic-go endpoint constructs its stream and bytes directly, exchanging data in each role. Tests also cover ALPN mismatch, missing client certificates, untrusted servers, ordered frames, over-limit lengths and send backpressure with a 4 KiB QUIC receive window. [QUIC v1](https://www.rfc-editor.org/rfc/rfc9000.html) · [TLS for QUIC](https://www.rfc-editor.org/rfc/rfc9001.html) · [Frame bridge](../tcp/bridge.go)
