# Contract: cleat-flush-p0001-not-retryable: the tenant refusal is not retryable (cleat#4919 follow-up)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/flush_retry.go` (`errFlushRetryPointless`), a test beside the flush-retry tests, one `changelog.d/` fragment.
- **Not** `engine/adaptive_flush.go`, `engine/flush.go`, `.github/workflows/`, `go.mod`/`go.sum`, the dogfood box. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; the elapsed assertion is a measurement of the code, not a sleep-to-settle.
- A mutant (the predicate un-extended) is made in a scratch copy, shown red, reverted before the commit.
- Before the FIRST push: `go test ./engine -run 'Flush|Retry'`; the repo's guards. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and say so.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4919` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the match shape (`errors.As`, code and message) and why not a substring; the two tests' output; the narrowness argument; Deviations (or "none"); Not done; containers (none).
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-flush-p0001-not-retryable`** and nothing else. **Merge is by the agent.**
