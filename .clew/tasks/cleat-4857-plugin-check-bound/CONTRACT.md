# Contract: cleat-4857-plugin-check-bound: cleat#4857: a bounded plugin_check release count, then a named failure

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- One additive migration per dialect; `cmd/cleat-worker/setup.go` (`checkPluginDeps`, `releaseForAnotherWorker`, `returnToQueueAfter`, the claim path that resets the count); the lease-release path in `engine/store_lifecycle.go` and its MySQL/SQL Server counterparts (plus the store interface they implement); their tests; one `changelog.d/` fragment.
- **Not** `engine/plugin_deps_check.go`'s policy, cleat#4526's build stamping (`cmd/cleat/main.go`, `wasm/metadata.go`, `internal/analyzer`), the reapers' `reclaim_count` paths, the unservable backoff default, any other release reason, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit. Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, the migration guards, `scripts/check-skips.sh` and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **Tests that need a database: start ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, and no other database's container.** The migration runs on fresh databases in all three dialects; a test over `registeredBackends` is also run per-dialect with only that DSN, its skips read, and the 4-line skip-ledger fragment committed with it.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4857` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the N you chose and why; where the counter lives and where it resets, with the store code quoted; the per-test mutant list with red test names; the migration numbers per dialect; the per-dialect run results; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut — the migration + counter + the first two tests are the floor.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4857-plugin-check-bound`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
