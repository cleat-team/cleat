# Contract: cleat-4919-batch-flush-tenant-2: the batch flush's tenant ordering fix (cleat#4919)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/adaptive_flush.go` — `flushAndNotify` and `retryBatchFlush` only.
- A test beside them (`testutil.OpenPostgresRLSTestDB`); one `changelog.d/` fragment.
- **Not** the fence-check path, `engine/flush.go`'s direct path, the batch design or threshold, `.github/workflows/`, `go.mod`/`go.sum`, other dialects. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value; a throwaway database URL may appear redacted.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start one PostgreSQL 17 container of your own** if the end-to-end workload runs; remove it; state what ran. The RLS test uses the suite's own database via `testutil`.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Bound every wait.** A hang is a failure with its output.
- A mutation of a tenant/RLS check is described as a scratch-copy change, shown red, reverted before the commit; the committed tree carries the real fix and the test.
- Before the FIRST push: the failing-first tests red on unfixed develop (shown), then green; `go test` for the touched packages; the repo's guards. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the test evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4919` on a line of its own** (the fix and the issue's reproduction close it; do not write "Closes nothing."). READY, not a draft.
- The body carries: the cause with `file:line`; the failing-first test's red output; the fix's shape and the `engine/flush.go:443` precedent; the cost (round trips; MEASURED or UNMEASURED); the three-run workload if run; the cherry-pick candidacy line; Deviations (or "none"); Not done; containers.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4919-batch-flush-tenant-2`** and nothing else. **Merge is by the agent.**
