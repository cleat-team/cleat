cleat#4954/#5066/#5067/#5119/#5063/#5065: docs and follow-up sweep from the 0.8.0 wave

serial-after: cleat-5108-wait-event-quota

Real serial hold: this task edits `engine/wait_deadline_carry.go` and engine tests, which cleat-5108-wait-event-quota (in flight) also edits; dispatch only after cleat-5108-wait-event-quota has merged and no open PR or in-flight task overlaps the files listed below. Re-run preflight at dispatch.

## Scope

- **#4954:** replace the remaining "Go 1.27.4+ cannot link bundled wasmtime" wording in README/CONTRIBUTING/verify_backend/quick-start/release-process and the content-guard tests; run or mark the `go install @latest` check on Go 1.27.5.
- **#5066:** path digest preserves external target identity of a recorded `signal_workflow` send (and recorded origin for run-local handles); equal-length wrong-invocation row; child-first claim-stamp assertion; capped successor rollover timeout at the predecessor's deadline; per-dialect red-before evidence reported or precisely UNMEASURED.
- **#5067:** deploy DSN test assertions (TLS key allowlist incl. `servercertificate`; recorder cause asserted unconditionally; gated direct-deploy test RUN/PASS against a fresh MySQL service).
- **#5119:** automated tests for both fail-open warn paths of the engine suite lock; `IsSweepableDatabaseName` predicate (or equivalent) tying `scratchDatabaseName` to the sweep pattern with a known-negative; stale comments fixed.
- **#5063:** deadline forwarding unit + mutant; `BASELINE RED` demonstration and README note; stale mutation counts re-derived or quoted from the command.
- **#5065:** one commit checkpoint with an operator-visible success line; §10 case-section cut (to 600–650) retaining every guard/case/leg/mutation with count and command (or a named Not done with count); semantic citation audit narrowed or listed incomplete.

**Not:** the parent tasks' broader scope, new production features, migrations, Homebrew packaging lines that belong to closed #4602.

## Files

`README.md`, `CONTRIBUTING.md`, `cmd/cleat-worker/verify_backend.go`, `cmd/cleat-worker/verify_backend_nocgo_test.go`, `docs/tutorials/quick-start.md`, `docs/project/release-process.md`, `cmd/cleat/fullstack_template_run_starts_a_workflow_test.go`, `cmd/cleat/tutorial_content_guard_test.go`, `engine/wait_deadline_carry.go`, `engine/a_wait_for_event_keeps_its_deadline_across_the_event_cap_test.go`, `engine/a_carried_deadline_path_discriminators_test.go`, `engine/scratch_database_names_test.go`, `engine/schema_bootstrap_test.go`, `engine/testutil/packagedb.go`, `engine/testutil/foreign_sessions.go`, `cmd/cleat/a_direct_deploy_reaches_mysql_and_sql_server_test.go`, `cmd/cleat/deploy_dsn_test.go`, `testdata/resident-daemon-pss/drive_test.py`, `testdata/resident-daemon-pss/drive.py`, `testdata/resident-daemon-pss/mutate.sh`, `docs/benchmarks/resident-daemon-pss/README.md`, `docs/design/tenant-provisioning-api.md`, the skip-ledger fragment and skip-baseline entry only if a new skip is unavoidable (add before the first push, name the file in the PR body), `changelog.d/4954-docs-followup-sweep.md` only if the changelog rules count it. Anything else it needs, name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN where a dialect is needed (one ephemeral container at a time, `docker rm -f -v` on every exit path), read the skips, add skip-ledger fragments before the first push; the targeted `engine` and `cmd/cleat` tests, the repo's tree-scanning guards, `gofmt -l`, `go vet ./...`, `go build ./...`, the docs guards. Mutants where practical, red before and restored. State exact commands, result lines and UNMEASURED items. The shared machine rules apply: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print/copy credentials; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #4954`, `Closes #5066`, `Closes #5067`, `Closes #5119`, `Closes #5063`, `Closes #5065` on their own lines (fall back to `Refs` only for an item whose clearly named part stays Not done); body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-docs-and-followup-sweep`; merge is by the agent; never merge on red.
