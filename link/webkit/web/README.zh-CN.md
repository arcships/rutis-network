# WebKit 页面连接

[English](README.md)

在 WKWebView 中将[页面端点](../../page/README.zh-CN.md)接到 [Swift 宿主](../README.zh-CN.md)。宿主在加载文档前安装支持回复的 `rutis` 消息处理器，只允许指定来源的主框架接入。页面执行环境中的所有脚本都能访问这个处理器，请确保它们可信。

```js
import { createPageEndpoint } from '@arcships/rutis-page-endpoint'
import { attachWebKit } from '@arcships/rutis-link-webkit'

const endpoint = createPageEndpoint('page', { servicesOnly: true })
endpoint.provide('updates', {
  publish(value) {
    console.log(value)
    return true
  },
})
const link = attachWebKit(endpoint.sessions)
await link.ready

// 例如，宿主公布服务后，在按钮的点击事件里调用。
async function echo(value) {
  if (!endpoint.remoteServices().includes('swift')) throw Error('swift unavailable')
  return endpoint.call('swift', 'echo', value)
}
```

[Swift 示例](../Example/Example.swift)在原生事件发生时主动调用 `updates.publish`，页面无需事先发起请求。[集成测试页面](example/example.mjs)还注册了与 Worker、iframe、Electron 和 Android 示例共用的[业务服务](../../messageport/test/browser/services.mjs)。

## 收发与生命周期

- 每个页面同时只能挂载一次。适配器先注册 `globalThis.__rutisWebKitReceive`，再调用 `webkit.messageHandlers.rutis.postMessage({ kind: 'open', id })`。每次挂载随机生成 32 位小写十六进制 `id`。Swift 在目标框架里核对回调的只读 `id`，区分每次挂载。会话仍在 Hello 中声明自己的端点名。
- 只有处理器回复 `true` 后，适配器才调用 `sessions.open(far)`。提前到达的原生 Hello 会等待这一步完成。`link.ready` 在本地会话打开后兑现，远端服务仍会异步公布。
- 双向消息都使用 `{ kind: 'data', id, data }`。每个 `data` 字符串承载一条 1 字节至 16 MiB 的完整消息，采用标准 RFC 4648 Base64 编码，按需补齐等号。页面向处理器投递，Swift 在已获准的框架中调用回调。每个方向各允许一条在途消息，发送方等接收方接收并回复 `true` 后再继续。同向并发投递、无效载荷或确认失败会结束连接。旧 `id` 的消息会被忽略。
- 卸载时调用 `await link.close()`。双方都可以发送 `{ kind: 'close', id }`。页面收到 `pagehide` 也会关闭连接，注销回调和监听器，取消挂起的操作。导航期间无法保证宿主收到关闭通知。建立新会话时需要重新挂载。

## 构建与测试

使用 Node.js 22.18 或更高版本，在仓库根目录运行以下命令。

```sh
(cd link/page && npm ci && npm pack)
(cd link/webkit/web && npm ci && npm run test:unit && npm pack)
```

把两个压缩包复制到页面应用目录，执行 `npm install ./arcships-rutis-page-endpoint-*.tgz ./arcships-rutis-link-webkit-*.tgz`。WebKit 包含 TypeScript 声明，无运行时依赖。真实 WKWebView 回归的运行方式见 [Swift 宿主指南](../README.zh-CN.md)。
