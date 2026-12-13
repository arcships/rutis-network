# iOS USB 与 usbmuxd

[English](README.md)

开发机从 macOS 主动连接 iPhone 或 iPad 上的 TCP 服务。使用本机 usbmuxd 和 [libimobiledevice](https://libimobiledevice.org/) 的工具。在受信任的开发机上插入设备，解锁后完成系统信任确认。插件只验证配对，无法替用户确认信任。设备应用须保持运行并在已知端口接受连接。

## 双端配置

从仓库根目录构建。将桌面配置保存为 `rutis.json`，用 `idevice_id -l` 输出的实际 UDID 替换示例值，替换证书路径，在项目目录运行 `rutis-host run rutis.json`。确保宿主的 PATH 可找到下面三种工具，使用本机系统 usbmuxd，不设置远程 `USBMUXD_SOCKET_ADDRESS`。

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

设备应用需实现[兼容的 TCP 端点](../../docs/design/48-tcp-admission.md)，下方是设备侧的等效参考配置。服务证书须包含 `tablet.test`，桌面和设备各自保管私钥。示例使用 rutis 0.23.0、会话协议 5。此项目提供桌面适配器，设备应用需自行嵌入端点。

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

USB 路径使用 `iproxy -l -u UDID -s 127.0.0.1 LOCAL:DEVICE`，本地端口动态选择。系统配对用于访问设备，TCP 层另外验证 mTLS 和 `rutis-admit/1` 的 OPEN、READY。准入完成后才调用 `sessions.open`。会话按远端 Hello 注册身份，UDID 不会传进会话。每行一条连接，不实现同 ID 替换。

## 状态和回收

日志示例为 `link/usbmuxd devicePort=7443 connected localPort=53120`。可分别为 `statusService` 和 `lifecycleService` 设置本地 `isolate` 标签，并让管理行注入同名服务。`status()` 返回 `phase`、可用时的 `localPort` 和 `lastError`。`forwarding` 表示已启动子进程，`handshaking` 表示握手中，`connected` 表示已在本地挂接。通过业务 RPC 确认远端就绪。[生命周期事件](../lifecycle/README.zh-CN.md)记录具体连接。

| 状态码 | 检查项 |
| --- | --- |
| `idevice-id-missing`、`idevicepair-missing`、`iproxy-missing` | 检查宿主 PATH |
| `usbmuxd-unavailable`、`device-unavailable` | 检查服务、线缆、USB 设备列表和 UDID |
| `pairing-unconfirmed`、`pairing-timeout` | 解锁设备，核对系统信任提示和 `idevicepair -u UDID validate` 的结果 |
| `port-unavailable` | 检查应用是否运行、端口是否监听、握手开始时转发是否已关闭 |
| `iproxy-exited`、`iproxy-not-ready` | 检查工具版本和回环端口是否冲突 |
| `certificate-rejected`、`admission-denied` | 检查主机名、证书链、客户端授权和 OPEN 策略 |

子进程退出或字节流断开后，关闭本次会话、等待子进程退出，两秒后从设备检查开始重试。每行只管理自己创建的进程。`iproxy` 需要数字端口，临时端口释放和进程绑定之间可能冲突，TLS 始终要求独立验证。拔线由转发流结束体现，应用被系统挂起也可能使连接失效。

## 验收

以下测试用真实 `idevice_id` 和 `iproxy` 访问本地模拟的 usbmuxd，模拟配对结果。两个设备使用不同 UDID 和相同端口。测试校验延迟出现、信任失败、应用未监听、挂载和双向 RPC、转发进程退出与重启、拔插模拟和逐行清理。

```sh
make go-check GO_MODULES=link/usbmuxd
npm ci --prefix link/tcp/node
sh scripts/in-go-module.sh link/usbmuxd node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

[真机验收 #101](https://github.com/arcships/rutis-network/issues/101) 仍待补充。在无 IP 路径时先启动桌面行，接入已信任的 iPhone 或 iPad 并启动应用。记录机型、系统、工具和宿主版本、脱敏配置及远端服务挂载，调用示例服务 `rutis-host call --config rutis.json witness.echo 37` 并记录返回值。拔线后检查旧会话结束，重插后使用新连接恢复 RPC。多设备并存时，卸载一行，核对其进程、端口已被回收，另一行仍可调用。
