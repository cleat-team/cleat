cleat#3848: SQL Server refuses a scalar workflow input — the input CHECKs use one-argument ISJSON

Read cleat#3848, cleat#3816 and its fix #3847 (the result-side twin), and the code at your base: `migrations/mssql/001_schema.sql` around the two constraints `ck_workflow_instances_input` (on `workflow_instances`) and `ck_workflow_schedules_input` (on `workflow_schedules`), both `CHECK (isjson([input])=(1))`; `engine/store_result_rejection.go` and `engine/mssql_schedules.go` where they are cited; `migrations/mssql/` for the next free migration number.

**Measured in the issue (SQL Server 2022):** a scalar input (`"Alice"`, `5`, `true`, `null`) is refused by `ck_workflow_instances_input`; PostgreSQL and MySQL accept every shape. One-argument `ISJSON` is 0 for a bare scalar. The schedule constraint has the same form (READ, not run). `handleStartWorkflow` (and the schedule routes) do not stop the value before the database; a client sees a 500 path.

**For this task.** ONE PR to `develop`, READY, `Closes #3848`, branch `feature/cleat-3848-mssql-scalar-input-check`:

1. **New SQL Server migration** (next free number in the directory — re-derive it at your head; a recorded migration never runs again, so do not edit `001_schema.sql` in place) that drops and re-adds both CHECK constraints with a form that accepts every valid JSON scalar as well as objects and arrays while still refusing malformed JSON. Verify on the SQL Server your test harness runs which form works (e.g. the two-argument `ISJSON([input], VALUE) = 1`, or whichever the server accepts — MEASURE it). Say what NULL does today and keep that behaviour unless the issue says otherwise.
2. **Store-level tests on SQL Server:** a fresh schema built from the migrations; `StartNewRun` / the schedule store accept a scalar string, number, boolean and `null`; malformed JSON is still refused; the constraint names are the ones the migration recreates. Run the other two dialects where the issue's table claims them (PostgreSQL/MySQL accept) only if a shared test exists to touch.
3. **HTTP path (the issue's "not measured"):** read whether `handleStartWorkflow` / the schedule route refuse or surface a store refusal; state what a client sees for a malformed input vs an accepted scalar, and fix only what the issue asks (a 500 is the existing path; do not invent a new error contract unless the issue requires it).
4. **Verify** (each command with its result line): the SQL Server test run with only the SQL Server DSN (ephemeral container, `-p 127.0.0.1::…`, `docker rm -f -v` on every exit, and the migration chain test if the repo has one); the targeted `engine` tests; the repo's tree-scanning guards; `gofmt -l`, `go vet ./...`, `go build ./...`; mutants where practical.
5. **Not in scope:** PostgreSQL/MySQL behaviour (already accept); the result-side constraint (#3847 fixed); a general JSON-shape validation layer in Go; changing how `handleStartWorkflow` reports other store errors.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3848` on its own line; body: the migration name, the CHECK form and the measurement that it accepts scalars, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
