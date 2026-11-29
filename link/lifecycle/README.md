# Row controls

[中文](README.zh-CN.md)

Each Go adapter can publish a local `lifecycleService`. Put the adapter and its manager in the same named `isolate` for this service and declare the name in the manager's `inject`. Credential services also need an explicit injection and isolation label on the adapter row. A service controls only its own row instance.

| Call | Behavior |
| --- | --- |
| `waitEvents({})` | Returns the initial snapshot with `cursor: {instance, sequence}`, policy `revision` and `active` connection handles. |
| `waitEvents(cursor)` | Waits for ordered events after the cursor. If the row instance changed or the cursor fell outside the last 128 events, `gap` is true and `active` is the snapshot at the returned cursor. On orderly unload read through `ended`. |
| `close(instance, connection)` | Interrupts one local candidate or connection and waits for cleanup. Fresh anonymous connections remain eligible. |
| `revoke(instance, grant, revision)` | Blocks admission under the public grant identifier, interrupts its live connections and waits for their cleanup. |
| `setGrant(instance, grant, revision, true)` | Explicitly restores that grant and returns the new revision. Old provider results are fenced. A stale expected revision returns `revision-conflict`. |

Use the native adapter documentation to find its public grant identifiers. The history contains no credential material. A row's in-memory revocation state and cursor lifetime end at unload. Apply permanent withdrawals at the credential issuer as well. A grant with an online deadline expires even when the host's push channel is unavailable. Closing a stream does not undo a previously delivered call.
