# Android USB 与 ADB

[English](README.md)

在桌面安装 [Android SDK Platform-Tools](https://developer.android.com/tools/adb)，将 `adb` 加入 PATH。使用默认的本地回环 ADB 服务。只在受信任的开发机上开启 USB 调试、核对系统提示并授权。用 `adb devices -l` 选取 USB 设备的序列号，状态应为 `device`。无线调试地址不适用。

## 双端配置

从仓库根目录构建。将下方桌面配置保存为 `rutis.json`，替换序列号和文件路径，在项目目录运行 `rutis-host run rutis.json`。示例使用 rutis 0.23.0、会话协议 5，文件路径属于各自宿主。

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

`forward` 由桌面拨号。Android 应用在回环端口提供[兼容的 TCP 端点](../../docs/design/48-tcp-admission.md)。以下为设备侧等效配置行，供实现或嵌入端点时对照。Android 应用需要自行提供该端点。服务证书须包含 `phone.test`。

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

`reverse` 由设备拨号。桌面行改用 `"direction":"reverse"`，删除 `servername`。设备端改用 `go:link-tcp-dial`，保留端口、客户端证书和 OPEN，增加 `"host":"127.0.0.1","servername":"desk.test","reconnect":true`。桌面服务证书须包含 `desk.test`。设备端重试可覆盖桌面尚未启动或映射暂时中断的情况。

ADB 授权允许开发机调试设备。两端另以独立的密钥和受信 CA 做 mTLS，经 `rutis-admit/1` 的 OPEN 和 READY 确认后才调用 `sessions.open`。序列号和证书不会进入会话。对端在 Hello 中注册身份。每行同时承载一条连接，不提供同 ID 替换。

## 状态和回收

`forward` 使用 `tcp:0` 动态分配主机端口。`reverse` 先绑定 `127.0.0.1:0`，再映射设备上的固定端口。每次只操作选定的 transport ID，使用 `--no-rebind`。约每两秒检查一次设备和映射。断线、映射丢失或连接结束后，等待一秒再准备新连接。

日志示例为 `link/adb forward devicePort=7443 connected localPort=53120`。可在配置中指定 `statusService` 和 `lifecycleService`，为各自服务设置独立的本地 `isolate` 标签，并让管理行注入同名服务。`status()` 返回 `phase`、可用时的 `localPort` 和 `lastError`。[生命周期](../lifecycle/README.zh-CN.md)记录挂接和结束。`listening` 表示反向入口等待设备连接，`connected` 表示已完成本地挂接，远端就绪以业务 RPC 为准。

| 状态码 | 检查项 |
| --- | --- |
| `adb-missing`、`adb-unavailable` | PATH、ADB 服务和工具版本 |
| `device-absent`、`device-offline`、`device-unauthorized` | 序列号、线缆、设备授权弹窗 |
| `mapping-conflict`、`mapping-lost` | 设备端口是否已占用，映射是否被外部移除 |
| `port-unavailable` | 目标应用是否已监听，转发是否在握手前中断 |
| `invalid-credentials`、`certificate-rejected`、`admission-denied` | 文件权限、证书链、主机名和 OPEN 策略 |

卸载行会关闭会话和本地监听，按设备、transport ID 和完整端口对核对并清理。ADB 的列表和删除是两个请求，没有原子所有权令牌。不要由其他工具同时改写同一映射。进程被强制终止或 ADB 不可用时，先用 `adb forward --list` 或 `adb -s SERIAL reverse --list` 核对残留。

## 验收

使用专用 Android 16 模拟器，替换模拟器序列号，保留设备端口 17443 和 17444。测试将两个桌面宿主的流量经真实 adbd 往返，覆盖延迟启动、映射冲突、双向调用、映射丢失、重连和逐行清理。

```sh
make go-check GO_MODULES=link/adb
npm ci --prefix link/tcp/node
export RUTIS_ADB_EMULATOR=emulator-5554
sh scripts/in-go-module.sh link/adb node --test --test-reporter=../../scripts/integration-reporter.mjs test/hosts.test.mjs
```

[真机验收 #100](https://github.com/arcships/rutis-network/issues/100) 仍待补充。记录机型、系统版本、`adb version`、宿主版本和两端配置，隐去设备标识和密钥。先开启桌面行，再插线、授权并启动应用。每个方向核对远端服务挂载，调用设备侧的示例服务 `rutis-host call --config rutis.json witness.echo 37` 并记录返回值。保留另一台设备和外部映射，拔插选定设备，检查旧连接只结束一次、新连接重新挂接并恢复 RPC。单独卸载一行后复核另一行和外部映射。
