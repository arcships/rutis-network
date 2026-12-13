# WKWebView 与 Swift

[English](README.md)

在 iOS 17+ 或 macOS 14+ 上，将 `RutisWebKit` 与 [WebKit 页面适配器](web/README.zh-CN.md)、[公共页面端点](../page/README.zh-CN.md) 配合使用。Swift `RutisApp` 和页面都启用 `servicesOnly: true`，可以各自主动调用对方的服务。即使页面没有待处理请求，原生通知也能调用 `updates.publish`。

## 接入页面

将 `link/webkit` 作为本地 Swift 包加入应用，链接 `RutisWebKit` 产品。包内固定使用 Swift Rutis SDK 0.25.2。[Example.swift](Example/Example.swift) 注册 `swift.echo` 并提供原生 `publish` 方法。把示例复制到应用，每个视图分别持有自己的示例对象和桥接实例。在主执行器上，**首次加载前**安装桥接。

```swift
let view = WKWebView()
let example = Example()
let origin = URL(string: "https://app.example")!
let bridge = try example.attach(to: view, origin: origin)
view.load(URLRequest(url: origin.appendingPathComponent("index.html")))

// 稍后，在原生事件处理函数中调用。updates 尚不可用时返回 false。
let delivered = try await example.publish("refreshed")

// 移除视图时等待插件清理完毕。
await bridge.close()
```

把[页面示例](web/example/example.mjs) 作为 ES 模块加载，将 `page.mjs`、`webkit.js` 和 [services.mjs](../messageport/test/browser/services.mjs) 放在同一目录。示例复用 Worker 和 Electron 的服务定义。当 `demo.endpoint.remoteServices()` 包含 `swift` 时，即可调用 `await demo.endpoint.call('swift', 'echo', 'hello')`。通过 `endpoint.provide` 或 Swift 的 `ctx.provide` 注册新业务方法。

## 准入与生命周期

- 在页面脚本环境中保留 `rutis` 处理器名，每个视图使用独立的 `WKUserContentController`。重复注册同名处理器会触发 WebKit 的 Objective-C 异常。桥接实例会一直持有导航代理职责，调用 `close()` 前请勿替换代理。
- 只允许一个来源，逐项匹配协议、主机名和有效端口。传入的来源 URL 不带路径、凭据、查询参数或片段。只有当前视图在导航提交后的主框架可以接入。请确保该来源的所有脚本都可信。文档 ID 用于区分连接，不提供脚本身份认证。
- 开始导航、重载、页面关闭连接或 Web 内容进程终止时，桥接会结束未完成调用并停止对应的应用实例。下一次接入会等待上一个插件完成清理。导航后需要重新接入，从缓存恢复页面时同样如此。若导航在提交前失败，请重载后再接入。`await bridge.close()` 还会移除原生消息处理器和导航代理。

## 消息约定

页面先安装 `globalThis.__rutisWebKitReceive`，再等待 `webkit.messageHandlers.rutis.postMessage({ kind: 'open', id })`。宿主核实框架、来源和回调的只读 `id`（32 位随机小写十六进制字符）后启动新的 `RutisApp`。收到 `true` 后页面开启会话。原生首帧可能早于该回执抵达。

双向使用 `{ kind: 'data', id, data }`，每次传一条完整消息，原始大小为 1 字节至 16 MiB，编码采用按需补齐的标准 Base64。Swift 用 `callAsyncJavaScript` 绑定参数，在获准的框架中调用页面回调。每个方向独立等待接收端返回 `true` 才发送下一帧。Swift 读取消息时才确认接收。同方向并发传输、载荷格式错误、回执失败或超时都会结束本次连接。Swift 的 `frameTimeout` 默认为 30 秒，适用于准入和等待确认的单条消息。双方都可以发送 `{ kind: 'close', id }`。过期 ID 会被忽略。握手、服务发现与 RPC 由 Rutis 处理。

## 运行回归

在已安装 Xcode 和 Node.js 22.18+ 的 macOS 上，从仓库根目录执行以下命令。

```sh
npm ci --prefix link/page
npm ci --prefix link/webkit/web
scripts/test-webkit.sh
```

脚本将两个前端模块打包，在临时使用方目录离线安装，检查 TypeScript API，然后将 `RUTIS_WEBKIT_ASSETS` 指向已安装的文件并运行 `swift test --package-path link/webkit`。未指定该变量时，测试读取两个包本地构建的 `dist` 产物。[集成测试](Tests/RutisWebKitTests/IntegrationTests.swift) 通过本地 URL 协议加载真实 macOS WKWebView，覆盖延迟启动、准入拒绝、双向与嵌套 RPC、原生推送、慢端、双视图重载隔离、过期句柄和卸载。进程终止场景直接调用公开的导航代理回调。
