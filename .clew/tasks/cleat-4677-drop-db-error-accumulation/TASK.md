cleat#4677: `DropThisRunsSuiteDatabases` reports every failed DROP, not just the first, and `runGuarded`'s keep verdict is a testable function

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/testutil/packagedb.go` (`DropThisRunsSuiteDatabases`'s error accumulation), `cmd/cleat-worker/ready_runs_guard_test.go` (the `runGuarded` helper, factored so its keep verdict is testable), the six stale comments the issue names, `CONTRIBUTING.md:453`, and their tests; one `changelog.d/` fragment only if the repo's rules count test infrastructure (say which). It must not run beside another task or pull request changing those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4677: `engine/testutil/packagedb.go:336-371`'s `DropThisRunsSuiteDatabases` accumulates one `first error` (terminate branch :360-362) and the DROP branch is `if _, err := admin.Exec(...); err != nil && first == nil { first = …; continue }` (:363-366), then deletes the name from `handedOut.names` (:367-369) and returns `first` (:371). **Once `first` is set, a later failed DROP neither records its error nor `continue`s** — the name is deleted from the retry set and the failure is lost. And `runGuarded` (`cmd/cleat-worker/ready_runs_guard_test.go:217-270`) decides "keep" (:193-197, early returns :226-236, :243-252, drop decision :263-268) by refusing to drop whenever the final code is non-zero or a scan was UNMEASURED — the databases are evidence, reclaimed by the 6 h sweep (`packagedb.go:238`) — but that verdict is inline and untestable. The issue also names six stale comments and a contributor-doc line (the list is in its body).

**Read at your head, and quote what you find:** the function's two branches and the `handedOut` bookkeeping; `runGuarded`'s keep decision and its early returns; the six comments (`settle_runs_left_behind_test.go:26`, `shutdown_aborts_durable_call_test.go:66`, `workflow_fetch_test.go:219`, `plugins/datadogexport/dd_config_is_scoped_to_its_tenant_test.go:103`, `plugins/auditlog/audit_rows_are_scoped_to_their_tenant_test.go:124,134`) and `CONTRIBUTING.md:453`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4677` on a line of its own, whose body says "Closes nothing."**

1. **Every failed DROP is reported and kept:** separate per-name drop failure from "first error"; a failed name stays in the retry set; all errors returned joined (`errors.Join`) so a caller sees every one. Tests: two failing names → both reported and both kept; one failing, one succeeding → the successful one is removed, the failed one stays.
2. **The keep verdict becomes a function:** factor `runGuarded`'s decision ("keep because the final code is non-zero" / "keep because a scan was UNMEASURED" / "drop") into a named function and a table test over its inputs; the helper's behaviour is unchanged otherwise. **Mutant: invert one arm → red.**
3. **The six comments and the doc line say what the code does** — quote each before/after in the body (they are comments; no behaviour change).
4. **Changelog:** `none` if test-infrastructure only; say which.

**Not for this task:** the 6 h sweep's TTL; any other testutil function; any production code; any migration.

## Acceptance

- A second failed DROP is reported and the name kept; the keep verdict is a tested function with a mutant; the six comments and the doc line are corrected with before/after; nothing else changes.
- `gofmt`, `go vet`, `go test ./engine/testutil/ ./cmd/cleat-worker/` (the set you state).
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
