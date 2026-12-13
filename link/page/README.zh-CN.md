# rutis 页面端点

[English](README.md)

在浏览器页面、iframe 或 Worker 中使用 `createPageEndpoint`。包内包含 `@arcships/rutis-runtime@0.23.0` 的会话和编解码模块（协议 5）、ESM 入口和 TypeScript 声明。由 [MessagePort](../messageport/README.zh-CN.md) 等传输适配器交付已准入的通道。WebRTC 包仍导出相同 API，构建时复用同一份源码。

## 从源码安装

使用 Node.js 22.18+ 和 npm，在仓库根目录执行下列命令。根据 npm 输出的实际文件名，在应用中通过 `npm install /path/to/page.tgz /path/to/port.tgz` 安装两个包。两个包都没有外部运行时依赖。

```sh
(cd link/page && npm ci && npm pack)
(cd link/messageport && npm ci && npm pack)
```

## 提供服务

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachMessagePort } from '@arcships/rutis-link-messageport'

export async function connect(port) {
  const endpoint = createPageEndpoint('dashboard')
  const withdraw = endpoint.provide('display', { echo: (value) => value })
  const link = attachMessagePort(port, endpoint.sessions)
  await link.ready
  return { endpoint, withdraw, close: () => link.close() }
}
```

每条活动会话使用独立端点。宿主决定向哪个对端交付端口，本地 ID 通过会话 Hello 注册。端口挂接完成时，对端服务可能尚未公布。另一端的 `endpoint.remoteServices()` 出现 `display` 后，即可执行 `await endpoint.call('display', 'echo', 42)`。在处理函数中，先用 `endpoint.captureCall()` 捕获调用入口，再执行异步等待，可以为后续嵌套调用保留上下文。

调用 `withdraw()` 撤下服务，导航或销毁时调用 `close()` 结束会话。已捕获的调用入口仍绑定在原连接上。端点出站队列最多容纳 1,024 帧和 32 MiB，超限会结束连接。

在本目录运行 `npm run test:unit`，验证打包后端点的回调、服务重名和原版协议 5 对端互通。[MessagePort 集成测试](../messageport/test/browser.mjs) 在 Chromium 中验证安装后的两个包。

对接 [Android WebView 适配器](../messageport/android/README.zh-CN.md) 等应用对端时，使用 `createPageEndpoint('dashboard', { servicesOnly: true })`，并在 Kotlin 应用中启用 `servicesOnly`。这会在 Hello 中声明 `app-services`。现有调用默认关闭该选项，WebRTC 也沿用原有行为。
