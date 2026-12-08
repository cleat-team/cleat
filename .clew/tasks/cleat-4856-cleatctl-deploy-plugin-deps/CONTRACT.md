# Contract: cleat-4856-cleatctl-deploy-plugin-deps: cleat#4856: the row records the binary's own plugin_deps

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleatctl/deploy.go` (the `pluginDeps` source and the `EnforcePluginDeps` call), its tests under `cmd/cleatctl/`, one `changelog.d/` fragment.
- **Not** `cmd/cleat/main.go`'s build path, `engine/plugin_deps_check.go`'s policy, `engine/version_compat.go`, any other `cmd/cleatctl` command, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit. Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, the `cmd/cleatctl` tests, `scripts/check-skips.sh` and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **Tests that need a database: start ONE PostgreSQL container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path; no other database's container.** State in the PR what you created and that each is gone. If a test runs over `registeredBackends`, also run it per-dialect with only that DSN set (the skip ledger).

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4856` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the per-test mutant list with the red test names; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 120-minute implementation limit; over 90 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4856-cleatctl-deploy-plugin-deps`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
