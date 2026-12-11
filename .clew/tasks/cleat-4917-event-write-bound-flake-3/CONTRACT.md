# Contract: cleat-4917-event-write-bound-flake-3 (rework): the event-write-bound test stops betting on 300 ms of segment time (cleat#4917)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go`; `testdata/eventwritebound/workflow.go` only if the harness change needs it.
- **Not** engine, worker or any production code. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Prior art

- PRs #4945, #4947 (unrelated), #4950 (`feature/cleat-4917-event-write-bound-flake-2`, head `caf486d0`) are **closed**; their runs are cancelled. **Read #4950; never push to it or edit it.**
- Carry #4950's change onto your own branch with the gate's F1 fixed: `transient()`'s `case r.k <= 3:` must test `r.refusedByTest`, with a following `case r.k <= 3:` that Fatalf's `UNMEASURED:` when a cycle ≤3 was not refused.
- Do **not** act on the refuted claim that SQL Server does not delete a finished run's `event_history`: the deletion is in `migrations/mssql/022_query_state_carries_a_version.sql:127` (mysql 014:102, postgres 016:258).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start only the scratch PostgreSQL/MySQL/SQL Server containers the test itself needs**; remove yours; state what ran. Bound every wait; a hang is a failure with its output.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.** Artificial load you inject must be processes you start and stop by pid.
- Any temporary harness change used to force the red lives on a scratch copy or is reverted before the commit; the committed tree carries only the fixed test.
- Before the FIRST push: `go test ./cmd/cleat-worker -run 'TestARunWhoseEventWritesKeepFailingIsBounded' -count=1`; the fixed test green 10× under load on mysql and postgres; `go vet ./cmd/cleat-worker`; `gofmt -l`; the repo's guards, **including the tree-scanning ones** (`go test ./cmd/cleat -run 'TestWorkflow'`, the repo-wide header/label/wording guards). A targeted `-run` does not cover them. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED. A reviewer's factual claim about database behaviour is a claim: check it against `migrations/<dialect>/`, not only the Go path.

## Other

- **`Closes #4917` on a line of its own.** READY, not a draft.
- The body carries: the invariant adopted and why it cannot be false of a legal schedule; the exact post-`done` total and how it was measured; every mutant's red, the new arm's included; the red-before output and its mechanism; the 10× green output under load; Deviations (or "none"); Not done; containers; `no-changelog: test-only change`.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path (`feature/cleat-4917-event-write-bound-flake-3`); no branch name in this file or in TASK.md is an instruction. **Merge is by the agent.**
