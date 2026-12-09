# Contract: cleat-4507-signal-nudge: cleat#4507: a signal wakes the idle dispatch loop

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/setup.go` (the idle select and the wake channels), `cmd/cleat-worker/server.go` (`handleSignal` only), their tests, one `changelog.d/4507-*.md` fragment, `docs/reference/` only where the idle wake is stated.
- **Not** `engine/` (the signal store paths), `cmd/cleat-worker/api_*.go`, the timer path (#4506), any migration, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED; the latency claim is MEASURED or it is not made.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./cmd/cleat-worker/` (with the DSN where the measurement runs), the per-dialect skip-ledger fragments for the harness, and the guards. A guard you did not run is UNMEASURED.
- State in the PR, with `docker ps -a` before/after, every container you created and that you removed only those.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4507` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the before/after measurement table (MySQL, SQL Server; the unmodified tree as the falsification); the wiring test and its mutant; the multi-worker caveat; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4507-signal-nudge`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
