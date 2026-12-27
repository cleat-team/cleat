# Contract: cleat-5059-compaction-truncated-tail-replay

No serial hold: touches the engine's compaction/replay code and its tests, not the SDKs, the worker routes or `internal/schedulecoverage/`. No migration expected; if the plan proves one is genuinely required, stop and say why.

## Scope

- #5059 as the task text says. One PR.

**Not:** #5108, #3806's other pieces, the compaction trigger policy, SDKs, the dashboard.

## Files

- `engine/compaction.go`, `engine/replayer.go`, `engine/executor.go`, `engine/store_interface.go`, `engine/store_event_write.go`, other engine source files the fix needs (name each in the PR), and new/existing tests beside the existing engine compaction tests — the existing `engine/a_seed_survives_a_compaction_with_a_retained_tail_until_its_wait_claims_test.go` and the compaction tests beside it;
- a design doc only if the numbering is described there (name the file and line in the PR);
- a skip-ledger fragment or any guard baseline/allowlist file only if the repo's tree-scanning guards require one for this change (name it in the PR body);
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (ephemeral PostgreSQL, SQL Server, MySQL containers as the existing compaction tests use, `-p 127.0.0.1::…`, one at a time, removed with `docker rm -f -v` on every exit path), read the skips, add skip-ledger fragments before the first push, and run the repo's tree-scanning guards. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Closes #5059` on its own line, `Refs #5050`, `Refs #3806`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5059-compaction-truncated-tail-replay`; merge by the agent; never merge on red.
