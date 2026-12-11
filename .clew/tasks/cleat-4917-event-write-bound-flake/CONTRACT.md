# Contract: cleat-4917-event-write-bound-flake: the event-write-bound test stops betting on 300 ms of segment time (cleat#4917)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go`; `testdata/eventwritebound/workflow.go` only if the harness change needs it.
- **Not** engine, worker or any production code. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start only the scratch PostgreSQL/MySQL/SQL Server containers the test itself needs**; remove yours; state what ran. Bound every wait; a hang is a failure with its output.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.** Artificial load you inject must be processes you start and stop by pid.
- Any temporary harness change used to force the red lives on a scratch copy or is reverted before the commit; the committed tree carries only the fixed test.
- Before the FIRST push: the fixed test green 10× under load on mysql and postgres; `go vet ./cmd/cleat-worker`; `gofmt -l`; the repo's guards. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4917` on a line of its own.** READY, not a draft.
- The body carries: the invariant adopted and why it cannot be false of a legal schedule; the red-before output and its mechanism; the mutant and its red; the 10× green output under load; Deviations (or "none"); Not done; containers.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4917-event-write-bound-flake`** and nothing else. **Merge is by the agent.**
