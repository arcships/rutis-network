# 连接行的生命周期控制

[English](README.md)

Go 插件可通过 `lifecycleService` 提供本地控制。将连接行和管理行对此服务的 `isolate` 设置为同一标签，并在管理行的 `inject` 声明服务名。连接行使用凭据服务时，也要声明注入并设置隔离标签。每个控制对象只管理创建它的那一行。

| 调用 | 行为 |
| --- | --- |
| `waitEvents({})` | 首次返回快照，包含游标 `{instance, sequence}`、策略版本 `revision` 和活动连接句柄 `active`。 |
| `waitEvents(cursor)` | 等待游标之后的有序事件。行被重新加载或游标落在最近 128 条事件之前时，`gap` 为真，`active` 对应返回游标的快照。正常卸载可读至 `ended`。 |
| `close(instance, connection)` | 中断一个候选或在线连接，等待其清理。匿名监听端仍可接纳新连接。 |
| `revoke(instance, grant, revision)` | 按公开授权标识阻止后续准入，关闭该授权的在线连接并等待清理。 |
| `setGrant(instance, grant, revision, true)` | 重新授权并返回新版本。旧的凭据回调结果失效。使用过期版本会返回 `revision-conflict`。 |

各插件的指南列出了公开授权标识。历史只保存公开信息。行卸载后，游标和内存撤销状态终止。永久撤销还要同步到签发方。带在线期限的授权到期后，即使宿主推送中断也会失效。已交付的应用调用可能已经产生业务结果。
