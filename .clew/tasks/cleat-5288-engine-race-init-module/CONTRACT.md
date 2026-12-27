cleat#5288: remove the InitModule data race (engine runtime; Refs #2082)

serial-after: cleat-5108-wait-event-quota

Preflight allowance only: cleat-5108-wait-event-quota's contract names the path class `engine/` ("tests under `engine/`"), which overlaps any engine file in preflight. This task's files (`engine/runtime.go`, the InitModule tests and the truncated-state replay test) are disjoint from 5108's listed files (`wait_for_event.go`, `executor.go`, `flush.go`, `flush_dialect.go`, `mssql_events.go`, `mysql_ops.go`, `compaction.go`, `durablecalls.go`, the wait-event/compaction/quota tests). Because this is the #2082 stop-the-line race, it is dispatched now in parallel; do not wait for 5108.

## Scope

- Remove the data race reported by the scheduled `./engine/... -race` run: `engine.(*Runtime).InitModule`'s `mod.Memory().Size()` poll races the `_start` goroutine's wazero `MemoryInstance.Grow`/guest `memory.grow`. Restructure the readiness wait so no goroutine reads the wazero memory instance concurrently with guest execution, keeping every InitModule guarantee (trapping `_start` reported, exit(0) success, non-Go module no-op, bounded grace, `ctx` cancellation, `errCh`-before-`done` ordering).
- Audit the engine for the same pattern (concurrent wazero memory-instance reads beside guest execution) and fix or state none found.
- A deterministic `-race` test that is red before the fix and green after; mutation evidence; existing InitModule tests and the named truncated-state test pass under `-race`.
- One `changelog.d/` fragment.

**Not:** unrelated engine flakiness, wazero version bump, new flags, migrations, other issues.

## Files

`engine/runtime.go`, `engine/runtime_test.go`, `engine/init_module_*_test.go`, the engine test file the reproduction fits (`engine/a_*_test.go`), other engine source files only if the same race exists there (name each in the PR), one `changelog.d/` fragment, `scripts/skip-ledger.d/` or a guard baseline only if a tree-scanning guard requires it (name it). Anything else it needs, name it in the PR body.

## Tests and safety

Use `go test -race` on the named engine tests; state the exact commands and result lines. Run `gofmt -l` on touched files, `go vet ./...`, `go build ./...`, the repo's tree-scanning guards, and read the skips. The shared machine rules apply: never run `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or log a credential or secret; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.

## PR

READY; `Closes #5288` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5288-engine-race-init-module`; merge by the agent; never merge on red.
