# Contract: cleat-4919-batch-flush-tenant: reproduce and name (or fix) the batch-flush tenant refusal (cleat#4919)

The base is current `develop` (`04737cc9` at the time this text was written — confirm at your head). The PR targets `develop`. Nothing touches `release/*`.

## Files

- Reproduction first: no code change in Phase A.
- If (and only if) the reproduction proves the cause: `cmd/cleat-worker/`'s flush code and/or `engine/`'s flush code, a test, one `changelog.d/` fragment per `changelog.d/README.md`, and a small repro harness under `testdata/` only if the benchmark's is not at head.
- **Not** the batch-flush design or the enter threshold; #4167's bound; other dialects; `.github/workflows/`; `go.mod`/`go.sum`; the dashboard; the dogfood box. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value; the database URL of your own throwaway container may appear only redacted.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start one PostgreSQL 17 container of your own** (`postgres:17`, a non-default port); a **fresh container per attempt** as the task requires; remove each when its attempt is done, plus the last; state what was started and removed. Never reuse another task's database.
- **Build and run the worker only from this worktree; kill only processes you started, by pid. Never `pkill -f` or `killall` by a pattern.**
- **Bound every wait** (the runs, the flush retries, the database): a hang is a failure with its output. No sleep-to-settle.
- Before the FIRST push (Phase B): the failing-first test red on develop and green after; `go build`/`go vet`/`go test ./...` for the touched packages; the repo's guards. A check you did not run is UNMEASURED.
- **A mutation of a tenant/RLS check is described as a scratch-copy change, shown red, reverted before the commit; the committed tree carries the real fix and the test.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the table, the log evidence and the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4919` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the commit; the setup; the reproduction table (n rows, each with the batch-mode line and the refusal count/error); the tenant the batch belonged to; the cause with `file:line` or the honest non-reproduction; if fixed, the red-then-green test; the containers started and removed; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4919-batch-flush-tenant`** and nothing else. **Merge is by the agent.**
