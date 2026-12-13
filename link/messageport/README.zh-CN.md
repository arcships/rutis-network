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

在本目录运行 `npm ci && npm run test:unit && npm pack`，通过 `npx playwright install chromium` 安装 Chromium。在仓库根目录运行 `make integration-messageport`，分别打包页面端点和传输包，在新建的 TypeScript 项目中离线安装，再由 Worker 和 iframe 使用同一份服务实现双向调用。刷新 iframe 后 Worker 继续提供服务。Electron 和 Android WebView 的验收由 [#106](https://github.com/arcships/rutis-network/issues/106) 跟踪。
