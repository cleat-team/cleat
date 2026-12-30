# Contract: cleat-notifications-webhook-timestamp-signature — notifications webhook signs the attempt time with the body (clew#1356 F-4, sender side)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- `plugins/notifications/background.go` `deliver()`: on every HTTP attempt set `X-Webhook-Timestamp: <unix seconds>` and `X-Webhook-Signature-V2: sha256=<hex HMAC-SHA256(secret, "<timestamp>." + body)>`. Keep `X-Webhook-Signature` (body-only V1), `X-Webhook-Event`, `X-Webhook-Delivery`, `traceparent` unchanged.
- Docs: `docs/how-to/use-plugins.md` delivery header table + a short verifying-V2 paragraph (construction string, ±300 s window suggestion, `X-Webhook-Delivery` still unsigned).
- Tests for both headers and for V1 staying identical, including a retry/redelivery attempt.
- One changelog fragment under `changelog.d/` named for this task.

## Files

`plugins/notifications/background.go`; `plugins/notifications/*_test.go` (new or existing signature tests, e.g. `plugins/notifications/a_delivery_signs_with_the_configured_secret_multidb_test.go`, `plugins/notifications/notifications_behavioral_test.go`); `docs/how-to/use-plugins.md`; one new fragment under `changelog.d/`.

**Not**: any file outside `plugins/notifications/` except the doc and the changelog fragment; the clew verifier (a clew task); changing V1, `X-Webhook-Delivery` or the retry/redelivery machinery; `engine/`, `cmd/cleat-worker/`, migrations. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. Never print, log or commit a credential value. No `Closes #1356` (it would point at a cleat issue; the finding is clew#1356 in cleat-team/clew).

## Tests and safety

- Run the notifications tests per dialect with only that dialect's DSN (ephemeral containers, `-p 127.0.0.1::…`, one at a time, removed on every exit path); read the skips; if a dialect-gated test is added, add the skip-ledger fragment before the first push (the skip-ledger fragment convention in CLAUDE.md). Also run the full package and the tree-scanning guards.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.
- Use your own `git worktree`; never force-push. Commit trailers contiguous and last.

## PR

READY; no closing reference (clew#1356 F-4 is a clew issue); body names the finding, the exact V2 construction string, docs change, Verification (each command with its result line), Deviations (or none), Not done; branch `feature/cleat-notifications-webhook-timestamp-signature`; merge by the agent; never merge on red.
