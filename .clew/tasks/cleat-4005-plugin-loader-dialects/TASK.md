cleat#4005: port engine.PluginLoader to MySQL and SQL Server, and enable cleatctl deploy plugin on them

Read cleat#4005, cleat#4004 and #3994 (the split that left `deploy plugin` PostgreSQL-only), and the code at your base: `engine/plugin_loader.go` (the statements and the comment at the call site saying the `$N` placeholders and `ON CONFLICT` need a Rebind pass), `engine/query_builder.go` (`Dialect.placeholder(n)`), `cmd/cleatctl/ported.go` (`deployPluginOn`), and the existing loader tests.

**Measured in the issue (MySQL):** `cleatctl deploy plugin` fails with `Error 1064 … near 'CONFLICT (name, version) DO NOTHING'`. The issue lists what porting needs: placeholders via `Dialect.placeholder` (not hand-numbered — MySQL binds `?` by appearance), a per-dialect upsert shape for `(name, version)` (MySQL `ON DUPLICATE KEY UPDATE`, SQL Server `MERGE` or a guarded insert), and preserving `DeployPlugin`'s immutability refusal (cleat#2135: redeploy of an existing `(name, version)` with different bytes is refused naming both checksums — the upsert must not turn that into an update).

**For this task.** ONE PR to `develop`, READY, `Closes #4005`, branch `feature/cleat-4005-plugin-loader-dialects`:

1. **Port every statement in the loader** (SELECT, the write/upsert, the deprecate UPDATE): placeholders per dialect through the dialect's own helper; the upsert per dialect; no hand-numbered placeholders.
2. **Enable the command** in `cmd/cleatctl/ported.go` (`deployPluginOn`) for the dialects the loader now supports; update the refusal text.
3. **Tests per dialect through the factory** (not a bare constructor): one that the code path works on each of PostgreSQL, MySQL, SQL Server; the immutability refusal test on each; and a declaration test that `deployPluginOn` allows it (the one that fails if the table is reverted). One ephemeral container at a time, `-p 127.0.0.1::…`, `docker rm -f -v` on every exit path.
4. **Verify** (each command with its result line): the per-dialect loader tests with only that dialect's DSN; the targeted `engine` and `cmd/cleatctl` tests; the repo's tree-scanning guards; `gofmt -l`, `go vet ./...`, `go build ./...`; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD` (fragment if user-visible — a previously refused command now works, so likely yes).
5. **Not in scope:** `deploy workflow`/`versions` (already all three dialects); PostgreSQL behaviour changes; any new plugin-catalogue feature.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4005` on its own line; body: the per-dialect statement shapes, the immutability reasoning, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
