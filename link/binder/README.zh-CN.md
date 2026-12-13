# Android Binder

[English](README.md)

同一台设备上，使用同一签名密钥、分别安装的两个应用可以通过绑定服务互通。[服务端](server/src/main/kotlin/arcships/binder/server/EchoService.kt)在[客户端](client/src/main/kotlin/arcships/binder/client/Client.kt)首次调用前主动发出就绪通知。客户端调用 `echo.roundTrip` 时，服务端还会反向调用 `feedback.identify`。两端都启用 `servicesOnly = true`，通过已注册的服务方法传递业务事件。

## 运行示例

准备 JDK 17、Android SDK 平台 34、构建工具 35.0.0、能直接运行的 `adb` 和一台干净的模拟器（最低 API 29）。将 `RUTIS_SDK` 指向 [rutis v0.25.2 源码](https://github.com/arcships/rutis/tree/v0.25.2)的根目录，Gradle 会引入其中的 `kotlin/rutis` 工程。在本仓库根目录执行以下命令，序列号取自 `adb devices`。

```sh
export RUTIS_SDK=/path/to/rutis
export ANDROID_SERIAL=emulator-5554
scripts/test-binder.sh
```

脚本构建 Release AAR，安装服务端 APK，运行仪器测试后卸载示例应用。已有示例安装时脚本会退出。若要在模拟器上保留示例，测试后执行以下命令。

```sh
cd link/binder
../rcp/kotlin/gradlew :server:installDebug :client:installDebug
adb shell am start -n arcships.binder.demo.client/arcships.binder.client.ClientActivity
```

客户端显示 `Ready`、会话 ID 和 `panel/hello`。服务端没有启动图标。接入自己的应用时，同步替换示例的应用 ID、服务名和权限名。

## 接入应用

- 用同一个 Gradle 包装器执行 `:library:assembleRelease`。两端可以直接依赖 `:library`，也可复制 `library/build/outputs/aar/library-release.aar`。本地 AAR 需要显式添加 `io.github.arcships:rutis:0.25.2` 和 Kotlin 协程 1.10.2。带注解的服务及客户端需要通过 KSP 引入 `io.github.arcships:rutis-ksp:0.25.2`，见[客户端构建配置](client/build.gradle.kts)。
- 在[服务端清单](server/src/main/AndroidManifest.xml)中声明服务包自己的 `signature` 权限，并让导出服务要求此权限。在 `onCreate` 创建一个 `BinderEndpoint(context, permission) { peer -> … }`，从 `onBind` 返回 `endpoint.binder`，在 `onDestroy` 调用 `endpoint.close()`。为每个准入的连接各启动一个 `RutisApp(link = peer, …)`，注册 `peer.onClose { app.stop() }`。每个 `peer` 只能接入一次。
- 在[客户端清单](client/src/main/AndroidManifest.xml)中申请权限，在 `<queries>` 声明服务包。将 `BinderLink(context, ComponentName(packageName, className), permission)` 传给应用。绑定前检查显式组件、导出状态、权限所有者、保护级别和实际授权。准入失败时拒绝连接，服务不可用或断线时 SDK 可以重试。观察 `app.state`，重连后重新获取服务句柄。退出时停止运行时并关闭连接，解除绑定。
- 服务端检查 Android 提供的 `Message.sendingUid` 和权限，客户端核对目标组件对应的服务 UID。每次尝试都用新的回传 Binder，关闭一个客户端不影响其他绑定。当前不支持按同名替换、跨网络连接和无关签名密钥的调用方。

## Messenger 协议

`Message.arg2` 为协议版本 1，`replyTo` 携带发送方私有 Messenger。控制包使用 `arg1 = 0`。只有 DATA 带 Bundle。`obj` 留空。

| `what` | 投递约定 |
| --- | --- |
| OPEN (1) | 客户端向服务公共 Binder 交付回传端点。 |
| OFFER (2) | 服务端核对 UID 和权限后，发回新建的私有端点。 |
| CONFIRM (3) | 客户端向私有端点确认。UID 与回传 Binder 均匹配才向服务端交付连接。 |
| DATA (4) | `arg1` 是每个方向从 1 开始的序号。`frame` 只放一个最大 32 KiB 的字节数组。 |
| ACK (5) | SDK 读端取走帧后，返回同一序号。 |
| CLOSE (6) | 释放当前连接，唤醒阻塞读写，移除进程死亡监听。 |

服务端最多容纳 16 个握手中或已连接的端点。握手超时为 10 秒。每个方向独立允许一帧等待确认，慢端只会阻塞该方向的发送。非法帧、重复帧或超限帧会结束对应通道。适配器通过 `maxMessage` 声明 32 KiB 的单帧上限，由 SDK 负责大载荷分块和重组。

## 验收范围

在 Android 16 arm64 模拟器（API 36）上完成验证。[客户端测试](client/src/androidTest/kotlin/arcships/binder/client/ServiceTest.kt)核对两个应用的进程 ID 和 UID 不同，验证主动通知、嵌套 RPC、512 KiB 回显、同一客户端 APK 内第二个客户端晚接入、独立解绑和错误配置。恢复测试只终止可调试示例服务进程，检查自动重绑后的新 PID、新事件和旧句柄失效。

[第三个 APK](denied/src/androidTest/kotlin/arcships/binder/denied/PermissionTest.kt)不申请所需权限，直接绑定时由 Android 拒绝。[通道测试](library/src/androidTest/kotlin/arcships/binder/BinderChannelTest.kt)覆盖 UID 不匹配、模拟授权变化、双向流控、顺序、畸形帧、大小上限和阻塞读写期间关闭。
