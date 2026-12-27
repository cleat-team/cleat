cleat#3891/#3889/#3884/#3874: plugin quick wins (embed replay, pgvector filter, MySQL audit metadata, event-trigger metrics)

serial-after: cleat-5142-di-5-runtime-coverage-predicate

Real serial hold: this task edits `plugins/`, `plugin/plugin.go` and worker metrics wiring, which the in-flight D-I task 5 or an open PR on those files would also edit; dispatch only after cleat-5142-di-5-runtime-coverage-predicate has merged and no open PR or in-flight task overlaps the files listed below. Re-run preflight at dispatch.

## Scope

- **#3891:** `llm.embed` is served from history on replay like `chat` (or the better proven alternative, stated); zero provider calls on replay, recorded vectors returned; comment and tests updated; history-size cost documented.
- **#3889:** non-empty `pgvector.search` `filter` applied as a per-key metadata match (parameterised; plugin migration/index if needed) or refused readably if the plan proves applying cannot fit; empty/absent unchanged; matching/non-matching/multi-key tests; a mutant turns the test red.
- **#3884:** MySQL `audit_events.metadata` becomes `LONGTEXT` + `CHECK (JSON_VALID(metadata))` in the auditlog plugin's migrations; pre-conversion rows still verify (measured on a chain with rows); number canonicalisation agrees with the insert hash; test with an out-of-range number; other dialects unchanged.
- **#3874:** the three event-triggers counters get an operator-visible surface through the worker's metrics instance (labelled, #1097 precedent) or are deleted with a follow-up filed; no dead counters left.

**Not:** #3890, core migrations, chat/chat_stream replay, #3893/#3894, unrelated plugin counters.

## Files

`plugins/llm/host_functions.go` and its tests, `plugins/pgvector/host_functions.go`, `plugins/pgvector/plugin.go` and any new pgvector plugin migration file (name it in the PR), their tests, `plugins/auditlog/migrations.go`, `plugins/auditlog/chain_store.go`, `plugins/auditlog/verify.go`, `plugins/auditlog/export.go`, their tests, `plugins/eventtriggers/plugin.go`, `plugins/eventtriggers/background.go`, `plugins/eventtriggers/reconcile.go`, their tests, `plugin/plugin.go`, `cmd/cleat-worker/setup.go` or a new small metrics wiring file (name it), the skip-ledger fragment and skip-baseline entry only if a new skip is unavoidable (add before the first push, name the file in the PR body), `changelog.d/3891-plugin-quick-wins.md`. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (ephemeral `postgres:17-alpine` and MySQL 8.4 containers as the existing plugin tests use, `-p 127.0.0.1::…`, one at a time, removed with `docker rm -f -v` on every exit path); read the skips, add skip-ledger fragments before the first push; run the targeted plugin/engine tests, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. The shared machine rules apply: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #3891`, `Closes #3889`, `Closes #3884`, `Closes #3874` on their own lines (move one to `Refs` if its fallback decision is recorded instead); body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-plugin-quick-wins`; merge is by the agent; never merge on red.
