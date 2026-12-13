# MessagePort 连接

把宿主已准入的浏览器 MessagePort 挂接到 rutis 会话。每个窗口或 Worker 使用独立的新端口并拥有自己的会话。[English](README.md)

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

const endpoint = createPageEndpoint('dashboard')
const link = attachMessagePort(port, endpoint.sessions)
await link.ready
```

可使用[独立页面端点](../page/README.zh-CN.md)或自行提供 `sessions.open(far)`。传输包没有运行时依赖。宿主验证目标后交付端口。向 iframe 交付时指定目标 origin，接收端核对发送窗口和 origin 后再挂接。页面导航或销毁时调用 `link.close()`，这也适用于对端消失时没有关闭事件的平台。

对于 iframe，宿主挂接当前文档的端口后，应在等待 `link.ready` 前监听下一次导航。

```js
iframe.addEventListener('load', () => void link.close(), { once: true })
```

## 端口消息

每个二进制 `ArrayBuffer` 承载一条 rutis 消息，上限 16 MiB。每个方向允许一条消息在途。接收端完成 `near.receive` 后回复字符串 `rutis-port/1:ack`，发送端收到后才能继续发送。字符串 `rutis-port/1:close` 结束会话。未知控制串、重叠交付、超限消息及解码错误均关闭该端口。挂接期间关闭会立即释放端口，并让等待中的 `ready` 以失败结束。宿主稍后返回的会话会被回收一次。

在本目录运行 `npm ci && npm run test:unit && npm pack`，通过 `npx playwright install chromium` 安装 Chromium。在仓库根目录运行 `make integration-messageport`，分别打包页面端点和传输包，在新建的 TypeScript 项目中离线安装，再由 Worker 和 iframe 使用同一份服务实现双向调用。刷新 iframe 后 Worker 继续提供服务。各宿主验收由 [#106](https://github.com/arcships/rutis-network/issues/106) 跟踪。

## Electron 主进程和渲染进程

两端都使用 `attachMessagePort`。主进程直接传入 Electron 的 [MessagePortMain](https://www.electronjs.org/docs/latest/api/message-port-main)，渲染进程使用 DOM 端口，与 Worker、iframe 复用同一份[页面服务](test/browser/peer.mjs)。只有运行这组测试时才需要安装 Electron。

等待获准文档加载完成，核对主 frame 的完整 URL，再向它交付新端口。[主进程示例](test/electron/main.mjs) 还会在主 frame 导航、渲染进程退出或窗口销毁时关闭连接。

```js
import { MessageChannelMain } from 'electron'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

function connect(frame, expectedURL, endpoint) {
  if (frame.url !== expectedURL) throw Error('unexpected renderer')
  const { port1, port2 } = new MessageChannelMain()
  const link = attachMessagePort(port1, endpoint.sessions)
  frame.postMessage('rutis-port', 'panel', [port2])
  return link
}
```

保持 `contextIsolation` 和 `sandbox` 开启，关闭 `nodeIntegration`。[预加载脚本](test/electron/preload.cjs) 向当前文档的 origin 转交端口，页面拿不到 IPC 接口。[渲染进程](test/electron/renderer.mjs) 核对发送窗口和 origin，只接收一次端口。交付端口时转移端口所有权，之后的二进制载荷通过结构化克隆发送，确保主进程能读到完整消息。

使用 Node.js 22.18+，在有图形界面的环境中从仓库根目录执行。测试在独立目录安装本地构建的两个包，验证双窗口双向调用、刷新时的在途调用和旧句柄失效，以及销毁一个窗口后另一个窗口继续 RPC。

```sh
npm ci --prefix link/page
npm ci --prefix link/messageport
npm ci --prefix link/messageport/test/electron
npm run test:electron --prefix link/messageport
```

## Android WebView

[Android 适配器](android/README.zh-CN.md) 把一个端口交给已准入的 HTTPS 文档，将另一端接入 Kotlin 的 `RutisApp`。两端都启用 `servicesOnly`。连接 Android 设备后运行 `make integration-messageport-android`，验证共用页面、原生主动推送、背压和导航。

## 安装发布包

`link/messageport/v*` 工作流按同一版本打包页面端点和传输包，用最终归档安装并执行 Chromium 测试。把全部发布文件放在同一目录，运行 `sha256sum -c SHA256SUMS` 校验，再执行 `npm install ./arcships-rutis-page-endpoint-*.tgz ./arcships-rutis-link-messageport-*.tgz`。已有会话提供方的项目只需安装传输包。Android AAR 可按需引入。
