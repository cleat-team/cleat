# Contract: cleat-3848-mssql-scalar-input-check (SQL Server scalar workflow input CHECKs)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/store_result_rejection.go`
- `engine/mssql_schedules.go`
- one new migration file under migrations/mssql for the two input CHECKs (take the next free number at your head and name it in the PR; the in-flight `cleat-reset-run-to-step` may also add a SQL Server migration, so check the directory and open PRs before choosing)
- **Not**: editing `migrations/mssql/001_schema.sql` in place (recorded migrations never run again); `migrations/postgres/` or `migrations/mysql/`; the result-side constraint (#3847); other dialects' behaviour. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The new migration drops and re-adds both `ck_workflow_instances_input` and `ck_workflow_schedules_input` with a form measured to accept every valid JSON scalar (string, number, boolean, null), object and array, and still refuse malformed JSON; NULL behaviour stated and unchanged.
- The CHECK form and its behaviour on the repo's SQL Server are MEASURED, with the command and result line.
- Store-level tests on SQL Server for scalar inputs in instances and schedules, and a malformed-JSON refusal; only the SQL Server DSN for the dialect run.
- The HTTP path finding (what a client sees for malformed vs scalar input) is stated from the code, not guessed.
- Guards; `gofmt -l`; `go vet ./...`; `go build ./...`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3848` on its own line; body: the migration name, the CHECK form and its measurement, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3848-mssql-scalar-input-check` and nothing else. Merge is by the agent; never merge on red.
