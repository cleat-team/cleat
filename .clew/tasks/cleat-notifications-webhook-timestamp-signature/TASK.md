notifications webhook: sign the request time with the body (X-Webhook-Timestamp, X-Webhook-Signature-V2) so a receiver can refuse replays (clew#1356 F-4)

Read the clew#1356 F-4 finding in `cleat-team/clew` (comment on clew#1176's security pass: the notifications webhook signature is `hmac(secret, body)` only, so a captured delivery can be replayed forever; clew's `clew-service/auth.go` `validSignature` and `clew-service/webhook.go` verify it as `sha256=<hex>`), `plugins/notifications/background.go` `deliver()` (the headers set at ~:382-389: `X-Webhook-Signature`, `X-Webhook-Event`, `X-Webhook-Delivery`), and `docs/how-to/use-plugins.md` ("What a delivery looks like", the header table).

**The problem.** `X-Webhook-Signature` is the HMAC of the body alone. A receiver cannot tell a fresh delivery from a replayed one; the captured delivery's signature stays valid forever. The fix on the sender side is to also sign a timestamp, in a way that keeps existing receivers (which verify the body-only V1) working.

**What to add** (exact wire contract; the clew verifier task is written against it):
1. `X-Webhook-Timestamp: <unix seconds>` — decimal, UTC, the time of this HTTP attempt (set per attempt: first send, every retry and every redelivery get the current time of that attempt).
2. `X-Webhook-Signature-V2: sha256=<hex>` — lowercase hex HMAC-SHA256 keyed with the webhook's secret over the bytes `"<timestamp>" + "." + body`, where `<timestamp>` is the exact decimal string in `X-Webhook-Timestamp` and `body` is the exact request body bytes sent (ASCII, a single `.` between them).
3. Leave `X-Webhook-Signature` (V1, body-only), `X-Webhook-Event`, `X-Webhook-Delivery` and `traceparent` byte-for-byte as they are. Receivers that verify V1 keep working; V2 is additive and covers the timestamp. Note in the docs that V1 is unchanged and that a receiver needing replay protection verifies V2 with a freshness window (for example ±300 s, as clew will) and refuses repeats.
4. A failed or retried attempt that is retried with the same body carries a fresh `X-Webhook-Timestamp` and a matching V2 (the body does not change between retries).

**Docs.** `docs/how-to/use-plugins.md`: add the two headers to the delivery table and one short paragraph on verifying V2 (construction string, a window suggestion, and that `X-Webhook-Delivery` is still not covered by either signature).

**Tests.** Extend the notifications plugin's delivery tests (the existing signature tests: `plugins/notifications/a_delivery_signs_with_the_configured_secret_multidb_test.go`, and `notifications_behavioral_test.go` around the `X-Webhook-Signature` captures): a receiving test server asserts `X-Webhook-Timestamp` is a number near now, `X-Webhook-Signature-V2` equals `sha256=` + HMAC over `timestamp + "." + body`, and V1 still equals the body-only HMAC. A redelivery/retry delivery also carries both. Run the notifications package tests per dialect with only that dialect's DSN; read the skip output; add a skip-ledger fragment if a dialect-gated test is added.

**Verify:** `go test ./plugins/notifications/... -run '<targeted>' -count=1` per dialect and the full package; `gofmt -l`; `go vet ./...`; `bash scripts/lint.sh` (or the repo's lint); changelog fragment.

**Not in scope:** the receiver/verifier side (a clew task: clew-service verifies V2, freshness window, replay cache), changing or removing V1, `X-Webhook-Delivery`, any other plugin, retry semantics.

PR: READY; no closing reference (the finding is clew#1356 F-4 in cleat-team/clew; do not write `Closes #1356`, which would point at a cleat issue); the body names clew#1356 F-4, the header contract, the tests and their results, Deviations (or none), Not done; branch `feature/cleat-notifications-webhook-timestamp-signature`; merge by the agent; never merge on red.