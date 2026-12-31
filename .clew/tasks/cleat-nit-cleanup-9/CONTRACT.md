# Contract: cleat-nit-cleanup-9 (one cleanup PR for the nine November review nit issues)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/skip-ledger.d/a-publish-refuses-a-library-that-clashes-with-a-tenants-names.tsv`
- `migrations/mssql/010_library_clashing_names.sql`
- `migrations/postgres/010_library_clashing_names.sql`
- `docs/how-to/deploy-workflows.md`
- `crates/cleat-java/src/test/java/cleat/SimpleResultLayoutTest.java`
- `engine/lifecycle.go`
- `scripts/sdk-host-call-coverage.py`
- `packages/cleat-csharp/src/Bindings/HostCalls.Signals.cs`
- `packages/cleat-csharp/src/Bindings/HostCalls.Promises.cs`
- `cmd/cleat-worker/suspected_db_stall_test.go`
- `cmd/cleat/the_root_require_names_a_published_version_test.go`
- `engine/a_resident_set_sends_back_the_runs_of_evicted_code_test.go`
- `engine/a_component_path_is_reached_only_through_execute_which_registers_first_test.go`
- `engine/execution_limits_test.go`
- `engine/component_cgo.go`
- `tests/plugin-harness/testdata/hostcallsgo/main.go`
- `engine/callintent.go`
- `engine/every_recorded_event_site_is_classified_test.go`
- `engine/signal_target_settled.go`
- `cmd/cleat-worker/a_signal_to_a_run_closed_for_good_is_409_and_a_redrivable_one_is_qualified_test.go`
- **Not**: production behaviour not asked for by an issue; `engine/runtime.go`, `engine/executor.go` (wave-1 wazero task), `engine/promises.go` unless #4138 names a change there; any other task's files; `.github/workflows/`; `scripts/pre-push-guards.sh`. Anything else the issues require, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every one of the nine issues is addressed item by item; each `Closes #N` line matches a real fix and nothing is silently dropped.
- #3647(2) is a measurement: the positive-first SQL Server check is run, its result recorded, and a leak (if any) is a separate issue with a failing test rather than a silent fix.
- Each claimed mutant is shown red before the fix and green after; no test is weakened to pass.
- #4138 and #4062 changes that are docs/remarks only say so; any behaviour change is the issue's own ask and named.
- `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`; the touched area's tests pass (Go, Java, C#, SQL Server migration test where applicable).

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body: one `Closes #N` line per issue (all nine), what changed, the measurement and each command with its result line, per-claim status, Deviations (or none), Not done.
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-nit-cleanup-9` and nothing else. Merge is by the agent; never merge on red.
