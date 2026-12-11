# Contract: cleat-4921-cancel-event-batch-arm: the round-trip test keeps the batch arm under -race (cleat#4921)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/a_cancellation_observed_event_round_trips_on_every_store_test.go`.
- **Not** engine or worker production code (if the forcing seam you need does not exist, stop and name it). **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start only the scratch PostgreSQL container the test needs**; remove it; state what ran. Bound every wait.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Before the FIRST push: the 20× `-race` run green; `go vet ./engine`; `gofmt -l`; the repo's guards. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4921` on a line of its own.** READY, not a draft.
- The body carries: the forcing mechanism and why it is immune to scheduling; the deterministic red-before assertion (unfixed fails, fixed passes); the 20× `-race` green; Deviations (or "none"); Not done; containers.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4921-cancel-event-batch-arm`** and nothing else. **Merge is by the agent.**
