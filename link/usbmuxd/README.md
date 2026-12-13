# iOS USB and usbmuxd

[中文](README.zh-CN.md)

The Mac initiates a connection to an iPhone or iPad TCP service. Use the local system usbmuxd and [libimobiledevice](https://libimobiledevice.org/) tools. Attach and unlock the device and confirm the OS trust prompt on a trusted workstation. The plugin only validates existing pairing. Keep the device app running and listening on a known port.

## Both endpoints

Build from the repository root. Save the desktop configuration as `rutis.json`, use the exact UDID from `idevice_id -l`, update the certificate paths and run `rutis-host run rutis.json` in the project directory. Put all three tools on the host's PATH. Use the local system daemon and leave remote `USBMUXD_SOCKET_ADDRESS` overrides unset.

```sh
brew install libimobiledevice
idevice_id -l
idevicepair -u DEVICE_UDID validate
iproxy --version
mkdir -p plugins/go
sh scripts/in-go-module.sh link/usbmuxd go build -o ../../plugins/go/link-usbmuxd ./cmd/link-usbmuxd
```

```json
{
  "id": "desk",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [
    {
      "id": "tablet", "name": "go:link-usbmuxd",
      "config": {
        "udid": "00008110-0000000000000001", "devicePort": 7443,
        "ca": "/keys/tablet-ca.pem", "cert": "/keys/desk.pem", "key": "/keys/desk.key",
        "servername": "tablet.test"
      }
    }
  ]
}
```

The app must embed a [compatible TCP endpoint](../../docs/design/48-tcp-admission.en.md). Here is an equivalent reference row for the device. Its server certificate must cover `tablet.test`. The device and desktop keep separate private keys. The example targets rutis 0.23.0 and session protocol 5. This module supplies the desktop adapter.

```json
{
  "id": "wire", "name": "go:link-tcp-listen",
  "config": {
    "port": 7443, "ca": "/keys/desk-ca.pem",
    "cert": "/keys/phone.pem", "key": "/keys/phone.key",
    "admission": { "mode": "open" }
  }
}
```

Each row launches `iproxy -l -u UDID -s 127.0.0.1 LOCAL:DEVICE` with a dynamic local port. OS pairing allows access to the device. The TCP layer separately verifies mTLS and `rutis-admit/1` OPEN and READY before `sessions.open`. The peer registers its identity in Hello. The UDID stays out of the session. Each row supports one stream at a time without same-ID replacement.

## Status and cleanup

A typical log line is `link/usbmuxd devicePort=7443 connected localPort=53120`. Optional `statusService` and `lifecycleService` each require a local `isolate` label shared with a manager that injects the service. `status()` returns `phase` and, when available, `localPort` and `lastError`. The phases `forwarding`, `handshaking` and `connected` indicate child startup, TCP admission and local attachment. Verify remote readiness with an application RPC. [Lifecycle events](../lifecycle/README.md) identify individual connections.

| Code | Check |
| --- | --- |
| `idevice-id-missing`, `idevicepair-missing`, `iproxy-missing` | Host PATH |
| `usbmuxd-unavailable`, `device-unavailable` | Local daemon, cable, USB device list and UDID |
| `pairing-unconfirmed`, `pairing-timeout` | Unlock the device and check the trust prompt and `idevicepair -u UDID validate` |
| `port-unavailable` | App state, listener port or early closure during handshake |
| `iproxy-exited`, `iproxy-not-ready` | Tool version or loopback bind conflicts |
| `certificate-rejected`, `admission-denied` | Hostname, chain, client authorization and OPEN policy |

When the child exits or the stream closes, the row ends its session, reaps its own process and waits two seconds before repeating the device check. The numeric port reservation must be released before `iproxy` can bind it, so conflicts can occur. TLS verification is always required. An unplug appears as forwarding loss. App suspension can also break the stream.

## Acceptance

The tests run real `idevice_id` and `iproxy` against a local usbmuxd fixture with simulated pairing decisions. Two test devices use different UDIDs on the same port. Coverage includes late arrival, failed trust checks, unavailable app ports, plugin mounting and bidirectional RPC, child exit and restart, simulated unplug and per-row cleanup.

```sh
make go-check GO_MODULES=link/usbmuxd
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh link/usbmuxd node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

[Physical device acceptance #101](https://github.com/arcships/rutis-network/issues/101) is pending. With no IP path, start the desktop row first, then plug in a trusted iPhone or iPad and start the app. Record device model, OS, tool and host versions, redacted configurations and remote service mounting. Record the result of `rutis-host call --config rutis.json witness.echo 37` for the app’s example service. Unplug and confirm the old session ends. Reconnect and verify RPC on a new connection. With two devices attached, unload one row, check its process and port are gone and repeat RPC on the other.
