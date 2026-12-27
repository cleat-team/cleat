# Contract: cleat-5108-wait-event-quota

serial-after: cleat-5059-compaction-truncated-tail-replay

Real serial hold: both edit the engine's compaction/replay and event_counter code and run the same engine tests. cleat-5059-compaction-truncated-tail-replay has merged (PR #5286, 2026-12-27T06:16:51Z, develop `373bc885`); this task runs now. No migration expected; if the plan proves one is genuinely required, stop and say why.

## Scope

- #5108 as the task text says. One PR.

**Not:** #3806's other pieces, #5059, the compaction trigger policy, SDKs, the dashboard.

## Files

- `engine/wait_for_event.go`, `engine/wait_for_event_interrupt.go`, `engine/wait_deadline_carry.go`, `engine/executor.go`, `engine/flush.go`, `engine/flush_dialect.go`, `engine/mssql_events.go`, `engine/mysql_ops.go`, `engine/compaction.go`, `engine/durablecalls.go` (the auto-ContinueAsNew trigger), other engine source files the fix needs (name each in the PR), and the wait-event/compaction/quota tests under `engine/`;
- `testdata/wait-event-compaction/README.md` only if its stated rule changes (name the line);
- a design doc only if it states the old rule (name the file and line);
- a skip-ledger fragment or any guard baseline/allowlist file only if the repo's tree-scanning guards require one for this change (name it in the PR body);
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (ephemeral PostgreSQL, SQL Server, MySQL containers as the existing tests use, `-p 127.0.0.1::…`, one at a time, removed with `docker rm -f -v` on every exit path), read the skips, add skip-ledger fragments before the first push, and run the repo's tree-scanning guards. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret.

## PR

READY; `Closes #5108` on its own line, `Refs #3806`, `Refs #5035`, `Refs #5060`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5108-wait-event-quota`; merge by the agent; never merge on red.
