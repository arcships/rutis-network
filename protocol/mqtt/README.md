# MQTT 5 device messaging service

[简体中文](README.zh-CN.md)

`go:protocol-mqtt` is an MQTT 5 client for an existing broker. Each row owns one Client ID, ordinary subscriptions and a bounded inbox for local application plugins. This version supports TCP, TLS, QoS 0/1, retained messages and request correlation. Shared subscriptions, QoS 2, WebSocket and local persistence are outside its scope.

## Install a release

Download the archive for your system and CPU and `SHA256SUMS` from [v0.1.0](https://github.com/arcships/rutis-network/releases/tag/protocol/mqtt/v0.1.0). Verify the SHA-256 digest and extract `plugins/go/` into the host project. Linux and macOS have amd64 and arm64 builds. Windows has an amd64 build. Alternatively, run `go install github.com/arcships/rutis-network/protocol/mqtt/cmd/protocol-mqtt@v0.1.0` and copy the executable into `plugins/go/`. Skip the build commands below if already installed.

## Configuration

Build from the repository root. Replace the broker address, account and file path, save the configuration as `rutis.json` and run `rutis-host run rutis.json` with host version 0.23.0.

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

- Specify an explicit port. `mqtts://` verifies the hostname and uses system roots by default. Set `ca` to a PEM bundle for a private CA. Use plaintext `mqtt://` only in a trusted isolated environment. `passwordFile` requires `username`. File bytes include any trailing newline. Reload the row after rotating credentials.
- Give each active client a unique `clientID`. Provide at least one subscription or publish topic. `subscriptions` supports up to 256 ordinary filters with `+` and `#`. Only exact names in `publishTopics` are allowed for publication. Configure corresponding broker ACLs.
- `sessionExpirySeconds` defaults to 0. Positive values request broker session retention across disconnects. The first connection uses Clean Start by default. Set `resumeOnStart: true` to attempt recovery for the same ID. On first connection the row subscribes to configured filters and requests retained values only for new subscriptions. After a filter change, use Clean Start once to remove stale subscriptions from the broker. The row filters out deliveries outside its current configuration.
- The row retries after one second. It reuses a session when the broker reports Session Present and this row has already subscribed successfully. A lost session triggers resubscription. Unloading stops retries and sends DISCONNECT. `clearOnUnload: true` requests immediate expiry on a live connection. Otherwise the configured expiry applies. The broker governs expiration after a crash or offline unload.

## Calling the service

Give the consuming row `"inject":["topics"]` and the same `"isolate":{"topics":"instruments"}`. Wait for the `ready` phase in `status()` before publishing. This example publishes a command and reads one message.

```js
const topics = ctx.use('topics')
const receipt = await topics.publish({
  topic: 'command/sample', qos: 1, retain: false,
  payload: Uint8Array.of(1), responseTopic: 'result/collector-01',
  correlationData: Uint8Array.of(0, 42)
})
const message = await topics.receive()
```

- `publish` accepts a binary payload up to 1 MiB. A successful QoS 0 write returns `brokerAck: false`. QoS 1 returns `brokerAck: true` and `reasonCode` after successful PUBACK. Offline calls fail immediately. A timeout can leave delivery uncertain. Use a device request ID to handle retries.
- `receive()` waits for the next item in the shared queue. Dispatch replies by `topic` and `correlationData` and set an application deadline. Messages also carry `payload`, `qos`, `retained`, `duplicate`, `packetID`, `receivedAt` and optional `responseTopic`. Check the device timestamp in the payload for retained value freshness. The service preserves retransmissions and their DUP flag.
- `queue` accepts 1–256 entries and defaults to 32. A full inbox drops new QoS 0 arrivals. For QoS 1 it disconnects before acknowledgment so a persistent session can retry. The MQTT client can acknowledge a queued message before consumption. Require a separate device result with a matching request ID for execution confirmation. Local queued and in-flight state are held in memory and lost on restart.
- `status()` returns `phase`, `lastError`, `connections`, `sessionPresent`, `subscribeCount`, `queued`, `queueFull` and `filtered`. Use these to identify dial, TLS, authentication or subscription failures and observe recovery.

## Acceptance

With Docker, Go and Node available, the [host regression](test/hosts.test.mjs) runs Mosquitto 2.1.4 and `mosquitto_pub` from a pinned image. It exposes only a loopback port and removes the container afterward. It checks bad credentials, two-subscriber fanout, retained replay to a late subscriber, command responses, real redelivery after withholding PUBACK, session loss and recovery, queue saturation and unload.

```sh
make go-check GO_MODULES=protocol/mqtt
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh protocol/mqtt node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

With the test dependencies above installed on Linux or macOS, run `scripts/test-protocol-archive.sh protocol/mqtt --candidate` at the repository root to build and test a native archive. Replace `--candidate` with `/path/to/assets v0.1.0` to verify the downloaded archive against the checksum file and run the host with the extracted executable.

[MQTT 5 standard](https://docs.oasis-open.org/mqtt/mqtt/v5.0/os/mqtt-v5.0-os.html) · [Integration design](../../docs/research/communication-protocols.en.md)
