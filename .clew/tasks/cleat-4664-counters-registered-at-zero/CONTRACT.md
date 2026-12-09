# Contract: cleat-4664-counters-registered-at-zero: cleat#4664: four counters read zero before the first event

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `monitoring/prometheus/metrics.go` (a zero-registration method), `cmd/cleat-worker/main.go` (the call after `prometheus.New`), their tests, one `changelog.d/` fragment.
- **Not** `cmd/cleat-worker/setup.go`, residency's zero path, the dispatcher gauge (#4665), the dashboard, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A mutant is applied to your working tree only, shown red, and reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the packages' tests you state. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4664` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the four names; the zero-registration method; the call site; the exposition test's sample lines; the mutants; the feeder test quoted or its update explained; the consumer statement; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4664-counters-registered-at-zero`** and nothing else. **Merge is by the agent.**
