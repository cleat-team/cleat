# Contract: cleat-5300-notifications-delivery-id (review E4: deterministic delivery id)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`plugins/notifications/host_functions.go`, `plugins/notifications/migrations.go`, the new and existing notifications tests (name the new file in the PR), `changelog.d/5300-notifications-delivery-id.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- The namespace prefix is this derivation's own, NUL-separated, as auditlog explains; no collision with the auditlog or DurableCallIdempotencyKey domains.
- A replay returns the SAME delivery id and writes ONE row on every dialect the suite runs; a different webhook/event at the same step is handled explicitly, not silently.
- The EXISTS guard and its per-dialect locking are unchanged.
- A migration, if any, is three dialects and idempotent; the plugin migration numbering is its own (v10).
- Mutants red before and restored; no sleeps to settle.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5300` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5300-notifications-delivery-id`; merge is by the agent; never merge on red.