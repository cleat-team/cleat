# Contract: cleat-4656-sharded-merge-id-order: cleat#4656: the merge agrees with each shard's id ordering

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/sharded_store.go` (the merge/comparator) and/or the id creation guard; `engine/workflow_list_query.go` read (changed only if the chosen fix needs it); their tests; one `changelog.d/` fragment.
- **Not** any column's collation (a migration), the keyset SQL's semantics, the read-model fields, any other listing path, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; an open transaction is closed on every exit path.
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the test sets you state, `scripts/check-skips.sh`. A check you did not run is UNMEASURED.
- **Start ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, no other database's container**; per-dialect runs with only that DSN and the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4656` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: who supplies ids; the chosen option and why; the divergence shown or UNMEASURED; the mutants; the PostgreSQL tests quoted; the per-dialect results; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit; over 150 minutes, stop and report what is done. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4656-sharded-merge-id-order`** and nothing else. **Merge is by the agent.**
