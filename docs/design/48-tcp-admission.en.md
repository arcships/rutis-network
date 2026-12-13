# TCP admission before the first rutis frame

[中文](48-tcp-admission.md) · [TCP policy choices](47-link-admission.en.md) · [Lifecycle](47-link-lifecycle.en.md) · [#48](https://github.com/arcships/rutis-network/issues/48)

Proposed wire contract for Go dial/listen and the Node dialer. Use it for server-confirmed anonymous or mTLS admission, invitation redemption and enrollment. Plain TCP, encryption-only TLS and existing unacknowledged TLS modes keep their current framing. Both ends select the profile in trusted configuration.

## Negotiation and framing

- The exact TLS ALPN identifier is ASCII `rutis-admit/1`. The dialer requires that selection and authenticates the server using the configured trust anchor or verifier before sending any request. The listener also requires the negotiated identifier. A missing or different selection ends the attempt. Disable TLS early data. On resumption, repeat current peer and grant checks or require a full handshake when the evidence is unavailable. [ALPN](https://www.rfc-editor.org/rfc/rfc7301.html)
- Each direction carries one admission record, `u32be(length) || tag || payload`. Length includes the one-byte tag and must be 1–65,536. Validate the header before allocating. Read exactly that many bytes across fragmented reads. The client waits for the full response before sending rutis frames. On success retain buffered bytes after READY for the existing 16 MiB session frame reader. The limits apply to their respective stages. [TCP framing](../../link/tcp/bridge.go)
- The proposed default is 10 seconds from local TCP establishment or accept through the last admission byte, capped by the attempt and grant deadlines. Bound pending work per listener to 32 by default, including TLS, provider waits and response writes. Stop, expiry or cancellation interrupts the socket and releases the reservation. Clear the admission I/O deadline at handoff. Online grants retain their own expiry.

## Requests and responses

Numbers in the tag column are hexadecimal. Proofs are opaque high-entropy bytes supplied by the issuer. Scope them to the intended listener, operation, tenant or device as applicable and an expiry. The public vector values are examples. All lengths below are unsigned big-endian.

| Tag | Operation | Payload and result |
| --- | --- | --- |
| `01` | OPEN → READY | Empty. Allowed only on an explicitly anonymous service or after the listener verifies the required client certificate and its current grant. An invite-required listener denies OPEN. |
| `02` | INVITE → READY | 1–4,096 bytes of invitation proof, with no inner length. Check the grant and reserve capacity before redeeming a single-use invite. A reusable invite follows issuer policy on every attempt. |
| `03` | ENROLL → ISSUED | 16-byte random nonzero request ID, then a two-byte proof length, a single-use enrollment proof (1–4,096 bytes) and exactly one DER PKCS#10 request occupying the remainder. Verify the CSR signature. The issuer assigns the authorized client identity, usages and lifetime from the grant and binds them to the CSR key. [PKCS#10](https://www.rfc-editor.org/rfc/rfc2986.html) |
| `81` | READY | Empty. Valid only in response to OPEN or INVITE. Server handoff becomes eligible after writing the complete response. Client handoff becomes eligible after reading and validating it. Each rechecks that its row still permits handoff. |
| `82` | ISSUED | One to eight X.509 certificates, leaf first, each encoded as a three-byte length followed by one nonempty DER certificate. Read entries to the end of the record. Valid only for ENROLL. Both sides close with zero session opens. |
| `ff` | REJECT | Exactly one reason byte, then close. `01` denied covers invalid, expired, revoked and wrong-scope grants or a recognized operation disabled by policy. `02` busy, `03` provider unavailable, `04` malformed record, `05` unknown operation. |

An invalid outer length or incomplete record permits immediate close. A complete malformed request can receive REJECT. An unknown request tag gets `05` if the server can reply. A client closes on an unexpected tag, length, reason or response to its operation. TLS failure, ALPN mismatch and EOF may produce only a local error. Preserve the stage and observed cause for the host. Denial waits for new authorization, busy or unavailable may back off within policy, and a wire incompatibility stops. Log public IDs and codes only.

## Commit, loss and re-entry

1. Scope each reservation to the attempt and effective revision. The issuer verifies the grant is still current and atomically commits single-use redemption across listeners before READY. A concurrent local stop can discard an already committed result. It never restores the grant. For ENROLL it durably couples consumption, request ID and issued certificate identity before ISSUED. When signing is external, persist a pending claim first and reconcile it with the issuer by request ID after a crash. Only one result may become active. Capacity rejection or failure before claiming the grant leaves it usable. An indeterminate signing result keeps the claim pending until reconciled.
2. A reply lost after commit leaves the invite spent. Another attempt with that proof is denied, including one carrying the same CSR. The client obtains a fresh invitation from the issuer. Reconcile and retire any earlier enrollment grant when replacing it. An accepted write proves only the server's local decision. A client missing READY cannot mount. Stop or revocation while an acknowledgement is in flight still fences local attachment and closes affected channels.
3. The client checks the returned chain against its authorized enrollment issuer (which can be the verified service explicitly entrusted to issue), client usage, validity and its own CSR key. Save the chain with the matching local key. Reconnect to the configured mTLS listener and use OPEN to prove live key possession. Keep the dialer's server trust anchor independent of the returned client chain.

## Interoperability gates

Go and Node consume the same [parser vectors](vectors/tcp-admission-v1.json), including a signed public CSR, a matching example certificate and two pin encodings. The example SHA-256 SPKI pin hashes the DER SubjectPublicKeyInfo. The Dim compatibility pin takes the first 20 bytes of SHA-256 over the raw 32-byte Ed25519 public key. Select the scheme explicitly. Hex encodes one record unless a case explicitly ends mid-record. A parsed request still needs policy authorization. On real hosts exercise fragmented records, READY coalesced with a session frame, wrong pin and missing ALPN, old mTLS and explicit plain peers, denial of OPEN on an invite-only row, a lost READY or ISSUED, two concurrent redemptions, and revoke or stop during the final write. Verify each end's open count and terminal result independently. [Lifecycle acceptance cases](47-link-lifecycle.en.md)

`make integration-tcp` runs the [lost reply cases](../../link/tcp/node/test/admission-loss.test.mjs) with both Go and Node dialers. The test checks the receipt before dropping the complete reply, reads each host’s lifecycle cursor and counts actual `sessions.open` calls. After restarting the listener with the same grant directory, it expects a spent registration to be denied even with the signing key offline. A fresh grant must still lead to a successful RPC.
