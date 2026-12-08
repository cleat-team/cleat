# Contract: cleat-4704-scope-clear-after-resume: cleat#4704: a frontier-clear after a resume releases the held key

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/scope.go` (the `SetScope("", "")` branch and `replayClearScope`'s contract), its tests (`engine/a_set_scope_call_in_each_state_test.go` and any replay-parity test that pins the clear), one `changelog.d/` fragment.
- **Not** the store's `ReleaseConcurrencyKey` SQL or migrations, `engine/park.go`, `engine/promises.go` (they are read for the frontier test only), any other replay path, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit. Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./engine/`, `scripts/check-skips.sh` and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **The real-store tests start ONE PostgreSQL container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, and no other database's container.** A test over `registeredBackends` is also run per-dialect with only that DSN set, its skips read, and the 4-line skip-ledger fragment committed with it.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4704` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the two pinned test rows with their before/after expectations; the per-test mutant list with red test names; the consequence test's command and result (or UNMEASURED and what would measure it); each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4704-scope-clear-after-resume`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
