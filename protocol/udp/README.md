# IPv4 UDP datagram service

[简体中文](README.zh-CN.md)

Use `go:protocol-udp` with instruments that send unicast or multicast datagrams. Each row owns one socket and provides a service to trusted plugins on the same host. Devices need no rutis software. Consumers own decoding, device identity, sequence numbers and application acknowledgments.

## Install a release

Download the archive for your system and CPU and `SHA256SUMS` from [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/udp/v0.1.0). Verify the SHA-256 digest and extract `plugins/go/` into the host project. Linux and macOS have amd64 and arm64 builds. Windows has an amd64 build. Alternatively, run `go install github.com/arcships/rutis-network/protocol/udp/cmd/protocol-udp@v0.1.0` and copy the executable into `plugins/go/`. Skip the build commands below if already installed.

## Configuration

Build at the repository root, save the configuration as `rutis.json` and run `rutis-host run rutis.json`. The example uses rutis 0.23.0. Select `lo` on Linux or `lo0` on macOS for loopback. Use the instrument network's interface name for deployment.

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

Use a literal IPv4 address and port in `bind`. Port zero requests an ephemeral port. For local unicast alone use `127.0.0.1:7444` and omit `interface` and `groups`. The optional interface filters incoming packets. A specific bind address must belong to that interface. The OS selects the unicast route. Multicast requires an explicit interface and a `0.0.0.0` bind. Outbound multicast uses that interface. The row joins `groups` at startup and closes its socket and memberships on unload.

## Calling the service

Give the consuming row `"inject":["meter"]` and the same `"isolate":{"meter":"instruments"}`. Only trusted callers should have access since they can send packets to specified destinations. Inside a consumer plugin use the following calls.

```js
const meter = ctx.use('meter')
const { from, receivedAt, payload } = await meter.receive()
const submitted = await meter.send('127.0.0.1:7555', Uint8Array.of(0, 255))
```

- `receive()` waits for one complete datagram including empty datagrams. It returns the observed source `IP:port`, UTC receipt time and binary payload. Concurrent consumers share one queue. An address describes the path observed for this packet.
- `send(to, payload)` returns bytes submitted locally. The device protocol determines delivery, deduplication and retries. Calls spaced less than one second divided by `sendPerSecond` fail with `rate-limited`.
- `join(group)` and `leave(group)` are idempotent for IPv4 multicast addresses. Already queued packets remain available after leaving.
- `status()` reports `local`, `groups`, `queued`, `closed` and cumulative counts `oversized`, `queueFull`, `filtered` and `rateLimited`. Oversized or truncated datagrams are discarded entirely. When full, the queue drops new arrivals. These counts cover only local observations. Check device sequence numbers for end-to-end gaps.
- The example shows the default limits. Adjust `maxBytes` (1–65507), `queue` (1–4096) and `sendPerSecond` (1–100000) for the network and memory budget.

## Acceptance

The [host test](test/hosts.test.mjs) runs a real host and two UDP peers on loopback. It preserves gaps, duplicates and reordering in the sequence `1, 3, 3, 2`, checks binary content, sources, oversized packets, bidirectional multicast, leaving and rejoining, and rebinds the port after unload. Unit tests also cover queue saturation, rate limiting, empty packets and cancellation.

```sh
make go-check GO_MODULES=protocol/udp
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh protocol/udp node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

With the test dependencies above installed on Linux or macOS, run `scripts/test-protocol-archive.sh protocol/udp --candidate` at the repository root to build and test a native archive. Replace `--candidate` with `/path/to/assets v0.1.0` to verify the downloaded archive against the checksum file and run the host with the extracted executable.
