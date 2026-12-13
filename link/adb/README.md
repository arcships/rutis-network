# Android USB and ADB

[中文](README.zh-CN.md)

Install [Android SDK Platform-Tools](https://developer.android.com/tools/adb) on the desktop. Put `adb` on PATH and use a local loopback ADB server. Enable USB debugging and confirm the authorization prompt only for a trusted workstation. Choose a USB serial in state `device` from `adb devices -l`. Wireless debugging addresses are outside this adapter’s scope.

## Both endpoints

Build from the repository root. Save the desktop configuration as `rutis.json`, substitute the serial and file paths, and run `rutis-host run rutis.json` from the project directory. The example targets rutis 0.23.0, session protocol 5. Each host reads its own files.

```sh
mkdir -p plugins/go
sh scripts/in-go-module.sh link/adb go build -o ../../plugins/go/link-adb ./cmd/link-adb
```

```json
{
  "id": "desk",
  "runtimes": { "go": { "dir": "./plugins/go" } },
  "rows": [
    {
      "id": "phone", "name": "go:link-adb",
      "config": {
        "serial": "DEVICE_SERIAL", "direction": "forward", "devicePort": 7443,
        "ca": "/keys/phone-ca.pem", "cert": "/keys/desk.pem", "key": "/keys/desk.key",
        "servername": "phone.test"
      }
    }
  ]
}
```

In `forward` the desktop dials. The Android app must supply a [compatible TCP endpoint](../../docs/design/48-tcp-admission.en.md) on loopback. Use this equivalent device row as a reference when embedding it. Its server certificate must cover `phone.test`.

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

In `reverse` the device dials. Set `"direction":"reverse"` on the desktop and omit `servername`. On the device switch to `go:link-tcp-dial`, retain the port, client credentials and OPEN, and add `"host":"127.0.0.1","servername":"desk.test","reconnect":true`. The desktop certificate must cover `desk.test`. The device should retry if the desktop starts late or the mapping goes away.

USB debugging authorizes workstation access. Separately, each end uses its own key and trusted CA for mTLS. Both check OPEN and READY over `rutis-admit/1` before handing off to `sessions.open`. Serial numbers and certificates stay out of the session. The peer registers its identity in Hello. Each row serves one stream at a time without same-ID replacement.

## Status and cleanup

Forward allocates a desktop port using `tcp:0`. Reverse binds `127.0.0.1:0` before publishing the fixed device port. Commands target the selected transport ID with `--no-rebind`. The row checks the device and mapping every two seconds. After a disconnect, missing mapping or session end, it waits one second before attempting a new connection.

A typical log line is `link/adb forward devicePort=7443 connected localPort=53120`. Optional `statusService` and `lifecycleService` each require a local `isolate` label shared with the manager that injects the service. `status()` returns `phase`, and when available, `localPort` and `lastError`. [Lifecycle events](../lifecycle/README.md) record attachments and endings. The `listening` phase waits for a reverse dial. The `connected` phase confirms local attachment. Verify remote readiness with an application RPC.

| Code | Check |
| --- | --- |
| `adb-missing`, `adb-unavailable` | PATH, ADB server and tool versions |
| `device-absent`, `device-offline`, `device-unauthorized` | Serial, cable and device authorization prompt |
| `mapping-conflict`, `mapping-lost` | Occupied device port or externally removed mapping |
| `port-unavailable` | App listener or forwarding closure during handshake |
| `invalid-credentials`, `certificate-rejected`, `admission-denied` | Permissions, certificate chain, hostname and OPEN policy |

Unload closes the session and listener and checks the device, transport ID and port pair before removal. ADB lists and removes mappings in separate operations without atomic ownership tokens. Avoid concurrent edits to the same mapping. If the process was killed or ADB was unavailable, check for leftovers with `adb forward --list` or `adb -s SERIAL reverse --list`.

## Acceptance

Use a dedicated Android 16 emulator, substitute its serial and reserve device ports 17443 and 17444. Two desktop hosts exchange traffic through the real adbd. Tests cover late readiness, conflicts, bidirectional calls, mapping loss, reconnection and per-row cleanup.

```sh
make go-check GO_MODULES=link/adb
npm ci --prefix link/tcp/node
export RUTIS_ADB_EMULATOR=emulator-5554
sh scripts/in-go-module.sh link/adb node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

[Physical device acceptance #100](https://github.com/arcships/rutis-network/issues/100) is pending. Record model, OS, `adb version`, host versions and both configurations with identifiers and keys redacted. Start the desktop row first, then attach, authorize and start the app. For each direction, check that the remote plugin mounts and record a call to the app’s sample service with `rutis-host call --config rutis.json witness.echo 37`. Keep a second device and an external mapping active. Unplug and reconnect the selected device, confirm one end event for the old session, a fresh attachment and successful RPC. Remove one row and recheck the sibling and external mapping.
