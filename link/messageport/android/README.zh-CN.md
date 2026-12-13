# Android WebView 消息端口

[English](README.md)

[WebViewPortLink](src/main/kotlin/arcships/messageport/WebViewPortLink.kt) 把一个已准入的主文档接入 rutis Kotlin SDK 0.25.2。库支持 Android API 29 及以上，使用 AndroidX WebKit 1.12.1。调用 `supported()` 检查设备当前的 WebView 是否支持二进制消息端口。页面还需支持 ES 模块和 `Promise.withResolvers`。

## 交付端口

页面先安装[消息监听器](src/androidTest/assets/index.html)，再通知宿主已就绪。宿主应使用可信 HTTPS 来源，限制页面脚本和导航，在 UI 线程按允许列表核实完整 URL。传入固定的来源，省略路径和末尾斜杠。示例中的 `plugin` 是应用的 rutis 插件。

```kotlin
val origin = Uri.parse("https://appassets.androidplatform.net")
check(view.url == "$origin/index.html")
check(WebViewPortLink.supported())
val link = WebViewPortLink.open(view, origin)
val app = RutisApp(plugins = listOf(plugin), link = link, id = "native", servicesOnly = true)
app.start()
```

适配器核对当前文档来源，调用 [WebViewCompat.postWebMessage](https://developer.android.com/reference/androidx/webkit/WebViewCompat)，向指定来源交付 `rutis-port/1` 和一个端口。页面可通过打包工具引入[两个 JS 包](../../page/README.zh-CN.md)。页面没有发起请求时，状态栏也能收到原生主动推送的更新。

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

function receive(event) {
  if (event.source !== null || event.data !== 'rutis-port/1' || event.ports.length !== 1) return
  window.removeEventListener('message', receive)
  const page = createPageEndpoint('page', { servicesOnly: true })
  page.provide('updates', {
    publish(value) {
      document.querySelector('#status').textContent = value
      return 'delivered'
    },
  })
  const link = attachMessagePort(event.ports[0], page.sessions)
  window.addEventListener('pagehide', () => void link.close(), { once: true })
}
window.addEventListener('message', receive)
```

两端都声明 `app-services`。服务发现后，Kotlin 可通过 `@RutisClient` 代理调用 `updates.publish("connected")`。增加业务方法时照常注册 rutis 服务即可。[设备测试](src/androidTest/kotlin/arcships/messageport/WebViewPortTest.kt) 还会从[共用页面模块](../test/browser/peer.mjs) 调用 Kotlin，与 iframe、Worker 和 Electron 使用相同代码。

## 消息边界和回收

每个 `WebMessageCompat` 字节数组对应一个 JS `ArrayBuffer`，上限 16 MiB。遵循[端口消息约定](../README.zh-CN.md#端口消息)，Kotlin 读取消息后回复 `rutis-port/1:ack`，发送方挂起等待确认，每个方向只允许一条消息在途。重复确认、额外传入的端口和非法消息会结束通道。

页面开始导航、渲染进程退出或销毁 WebView 前，调用 `link.close()` 并停止对应的 `RutisApp`。文档消失时，对端可能收不到关闭通知。显式关闭会唤醒读写双方，可重复调用。新文档通过准入后，重新创建连接和应用实例。

## 在 Android 上验证

准备 JDK 17、Android SDK 平台 34、构建工具 35.0.0、Node.js 22.18+，连接一台装有新版 WebView 的设备或模拟器。设置 `ANDROID_HOME`，将 `RUTIS_SDK` 指向 [rutis v0.25.2](https://github.com/arcships/rutis/tree/v0.25.2) 源码根目录。从本仓库根目录运行以下命令。

```sh
export RUTIS_SDK=/path/to/rutis
npm ci --prefix link/page
npm ci --prefix link/messageport
make integration-messageport-android
```

命令会构建 release AAR，并在 Android 上运行三项测试，覆盖双 WebView、错误来源拒绝、双向调用、原生推送、导航后旧调用隔离、重复确认和背压下关闭。测试页面从本地资源加载，禁止访问外部网络。

## 引入预编译 AAR

将校验通过的 Android 归档复制到 `app/libs/messageport.aar`。本地 AAR 没有传递依赖。参照 [settings.gradle.kts](settings.gradle.kts) 引入 rutis SDK，在应用模块中声明以下依赖。

```kotlin
dependencies {
    implementation(files("libs/messageport.aar"))
    implementation("io.github.arcships:rutis:0.25.2")
    implementation("androidx.webkit:webkit:1.12.1")
    implementation("org.jetbrains.kotlinx:kotlinx-coroutines-core:1.10.2")
}
```

使用注解服务和客户端时，在应用模块启用 KSP 并添加 `ksp("io.github.arcships:rutis-ksp:0.25.2")`。
