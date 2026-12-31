# Contract: cleat-4005-plugin-loader-dialects (port engine.PluginLoader to MySQL and SQL Server)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/plugin_loader.go`
- `engine/plugin_loader_test.go`
- `engine/query_builder.go`
- `cmd/cleatctl/ported.go`
- **Not**: `deploy workflow`/`versions` paths; PostgreSQL behaviour changes; new plugin-catalogue features; migrations (the loader writes rows the schema already has — say why if a migration proves required). Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- No hand-numbered placeholders: MySQL `?` bound by appearance and SQL Server `@pN` both come from the dialect helper, and every statement in the loader is converted.
- The per-dialect upsert keeps `DeployPlugin`'s immutability refusal (different bytes for an existing `(name, version)` refused naming both checksums) on all three dialects — it never silently updates.
- Tests go through the factory on each dialect (one ephemeral container at a time, only that dialect's DSN, removed on every exit) plus the declaration test that `deployPluginOn` allows the command.
- Guards; `gofmt -l`; `go vet ./...`; `go build ./...`; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4005` on its own line; body: what changed per statement, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4005-plugin-loader-dialects` and nothing else. Merge is by the agent; never merge on red.
