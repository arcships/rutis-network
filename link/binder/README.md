# Android Binder

[简体中文](README.zh-CN.md)

Use a bound Android service when two independently installed apps on the same device share a signing key. The [service](server/src/main/kotlin/arcships/binder/server/EchoService.kt) sends a ready event before the [client](client/src/main/kotlin/arcships/binder/client/Client.kt) makes its first call. Calling `echo.roundTrip` from the client invokes `feedback.identify` in the reverse direction. Both runtimes use `servicesOnly = true`. Business events are calls to registered services.

## Run the example

Use JDK 17, Android SDK platform 34 with build tools 35.0.0, `adb` on PATH and a clean emulator (minimum API 29). Set `RUTIS_SDK` to the root of a [rutis v0.25.2 checkout](https://github.com/arcships/rutis/tree/v0.25.2). Gradle includes its `kotlin/rutis` build. From the repository root, select the serial shown by `adb devices`.

```sh
export RUTIS_SDK=/path/to/rutis
export ANDROID_SERIAL=emulator-5554
scripts/test-binder.sh
```

The script builds the release AAR, installs the service APK, runs instrumentation and removes the demo packages. It refuses to overwrite an existing demo installation. To keep the example on the emulator, run these commands after testing.

```sh
cd link/binder
../rcp/kotlin/gradlew :server:installDebug :client:installDebug
adb shell am start -n arcships.binder.demo.client/arcships.binder.client.ClientActivity
```

The client displays `Ready` with the session ID and `panel/hello`. The service has no launcher. Replace the example IDs, service names and permission together when integrating your own apps.

## Use the library

- Build `:library:assembleRelease` with the same wrapper. Depend on `:library` or copy `library/build/outputs/aar/library-release.aar` into both projects. A local AAR requires explicit dependencies on `io.github.arcships:rutis:0.25.2` and Kotlin coroutines 1.10.2. Use `io.github.arcships:rutis-ksp:0.25.2` with KSP for the annotated services and clients, as in the [client build](client/build.gradle.kts).
- In the [server manifest](server/src/main/AndroidManifest.xml), declare a `signature` permission owned by the server package and require it on the exported service. Construct one `BinderEndpoint(context, permission) { peer -> … }` in `onCreate`. Return `endpoint.binder` from `onBind` and call `endpoint.close()` in `onDestroy`. Start one `RutisApp(link = peer, …)` per admitted peer and register `peer.onClose { app.stop() }`. A peer can be claimed only once.
- In the [client manifest](client/src/main/AndroidManifest.xml), request that permission and declare the service package in `<queries>`. Use `BinderLink(context, ComponentName(packageName, className), permission)` as the app's link. The adapter checks the explicit component, export flag, permission owner, protection level and grant before binding. An untrusted configuration is refused. An unavailable service or a lost binding allows the SDK to retry. Observe `app.state` and reacquire the service handle after reconnecting. Stop the app and close its link to unbind permanently.
- The service checks Android's `Message.sendingUid` and the permission grant. The client pins the service UID resolved from the component. Each attempt has a fresh return Binder. Closing one client leaves other bindings intact. There is no same-ID replacement, network transport or support for callers signed with an unrelated key.

## Messenger protocol

`Message.arg2` is version 1. `replyTo` carries the sender's private Messenger. Control packets have `arg1 = 0`. Only DATA uses a Bundle. Leave `obj` empty.

| `what` | Delivery |
| --- | --- |
| OPEN (1) | Client sends its endpoint to the public service Binder. |
| OFFER (2) | Service replies with a new private endpoint after checking the UID and permission. |
| CONFIRM (3) | Client replies on that endpoint. Only a matching UID and return Binder can activate the server peer. |
| DATA (4) | `arg1` is a sequence number starting at 1 in each direction. `frame` is a single byte array of at most 32 KiB. |
| ACK (5) | Return the matching sequence after the SDK reader takes the frame. |
| CLOSE (6) | Release this peer, wake blocked reads and writes and remove death notifications. |

The service accepts up to 16 pending or active peers. Handshakes time out after 10 seconds. Each direction permits one unacknowledged frame, so a slow reader suspends that writer independently. Malformed, repeated or oversized frames end the affected channel. The 32 KiB limit is the adapter's advertised `maxMessage`. The SDK handles chunking and reassembly of larger calls.

## Regression coverage

Tested on an Android 16 arm64 emulator (API 36). The [client tests](client/src/androidTest/kotlin/arcships/binder/client/ServiceTest.kt) verify different process IDs and UIDs across apps, unsolicited notification, nested RPC, a 512 KiB echo, a late second client in the same client APK, independent teardown and invalid configuration. The recovery test terminates only the debuggable example service process and checks automatic rebind with a new PID, fresh event and invalidated old handle.

A [third APK](denied/src/androidTest/kotlin/arcships/binder/denied/PermissionTest.kt) omits the required permission and checks that Android refuses a direct bind. The [channel tests](library/src/androidTest/kotlin/arcships/binder/BinderChannelTest.kt) cover UID mismatch, a simulated permission change, independent flow control, ordering, malformed frames, size limits and close during blocked I/O.
