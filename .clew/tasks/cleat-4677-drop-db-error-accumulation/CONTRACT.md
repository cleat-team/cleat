# Contract: cleat-4677-drop-db-error-accumulation: cleat#4677: every failed DROP is reported and kept

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/testutil/packagedb.go`, `cmd/cleat-worker/ready_runs_guard_test.go`, the six named test comments, `CONTRIBUTING.md:453`, their tests; one `changelog.d/` fragment or `none`.
- **Not** the sweep TTL, other testutil functions, production code, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; a mutant is working-tree-only, shown red, reverted.
- Before the FIRST push: `gofmt -l`, `go vet`, the test sets you state. A check you did not run is UNMEASURED.
- **Start ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, no other database's container.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4677` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 150 minutes. **Merge is by the agent.**
- Body: the two-name and one-name test results; the keep-verdict table and its mutant; the six comments' before/after; the changelog decision; containers.
