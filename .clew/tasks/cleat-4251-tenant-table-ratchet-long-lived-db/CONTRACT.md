# Contract: cleat-4251-tenant-table-ratchet-long-lived-db: cleat#4251: the ratchet's long-lived-database failure is reproduced and named

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/a_dropped_tenants_rows_all_go_with_it_test.go` (the guard and its diagnostics), their tests; one `changelog.d/` fragment or `none`.
- **Not** any migration (including the plugin's), `drop_tenant`'s SQL, the plugin registry, other dialects, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; a mutant is working-tree-only, shown red, reverted.
- Before the FIRST push: `gofmt -l`, `go vet`, the test set you state. A check you did not run is UNMEASURED.
- **Start ONE PostgreSQL container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4251` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 150 minutes. **Merge is by the agent.**
- Body: the reproduction's commands and red output; the after state; the new-table case quoted; the mutant; the changelog decision; containers.
