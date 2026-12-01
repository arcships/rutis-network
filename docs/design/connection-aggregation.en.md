# Requirements for peer connection aggregation and route selection

[中文](connection-aggregation.md)

A Dim sharing computer can be reached over LAN and Tailscale at the same time. A user can pin a route or prefer LAN for new terminals and allow fallback to Tailscale. Other computers may offer a service with the same name. Applications need to identify the connection that actually carried a call or stream, including the local connection on which an incoming request arrived. [Dim use case](https://github.com/arcships/dim/pull/2419)

## Responsibilities and scope

- **Adapters** own admission, liveness, closure and termination reasons for individual connections. Each supplies a handle distinguishable within its scope. An adapter may report an observed change between direct and relay paths.
- **rutis-network** provides optional aggregation. Each instance manages the connections supplied to it, groups eligible connections by verified peer binding, applies selection policy and returns the actual binding. A host can compose multiple isolated instances.
- **Applications** supply a verifiable peer binding and selection intent. Dim, for example, verifies the same device public key over both connections before grouping them. Names, IPs, service names and unverified self-reported identities are discovery hints. When TCP supplies a TLS channel binding, the application can bind its device authentication to that one connection. A second connection has its own binding and must prove the same device identity independently. The application determines terminal recovery and whether to retry a command that might have executed. [TCP channel binding](https://github.com/arcships/rutis-network/pull/88)
- **The rutis host or SDK**, when it dispatches a service call, must support directing that call to the selected session and exposing the local connection association at both ends. Implementation requires checking that the public APIs can fulfill this guarantee. Native streams can directly use the connection they hold.

## Observable behavior

1. Identify peers, connection instances and underlying paths separately. A peer may have several connections of the same or different types. Handles expire on row or instance replacement. An observer can recover the current set from a snapshot and subsequent changes.
2. A caller can pin a connection or delegate selection among eligible connections to the same peer. Eligibility includes the authorization, capabilities and readiness required for the operation. Failure of a pinned connection returns an identifiable error. Fallback stays within the caller's policy.
3. Record the actual local connection for every dispatched attempt. Both sending and receiving applications can obtain their local handle. The two handles can differ. Report an operation as undispatched only when the dispatcher can establish it was never sent. After handoff, a disconnect before the reply leaves the outcome unknown unless the host supplies that evidence. Retain the bindings for retries authorized by the application.
4. Bind each stream to its selected connection for its lifetime. Closing one candidate or changing preferences for new streams preserves traffic on surviving streams. Failure of a shared gateway, revocation and lease expiry apply to the affected connections. A new application-authorized attempt may use an alternate route. An in-flight call may have produced side effects, so its recovery and replay belong to the application protocol.

## Acceptance

In one scope, connect to B over LAN and Tailscale and to C with a service of the same name. Pin each B connection in turn and verify the actual local handles at both ends for calls or streams. Cancel another candidate and round-trip data on both original connections. Drop B's LAN connection. Its bound stream reports closure. A new call pinned to the old handle fails and the Tailscale peer receives zero additional calls. A separate call with fallback enabled may use B's Tailscale connection. Both ends report their actual handles and C's call count stays at zero. Let B execute a non-idempotent call and drop its reply. The caller sees an unknown outcome for that attempt, and the execution count remains one after route switching. Reload the adapter and verify that a stale handle fails.

Concurrent same-node connections and local listener readiness in Tailscale provide inputs to aggregation. Both adapter changes can ship independently. [Connection lifecycle](47-link-lifecycle.en.md) · [#84](https://github.com/arcships/rutis-network/issues/84) · [#85](https://github.com/arcships/rutis-network/issues/85)
