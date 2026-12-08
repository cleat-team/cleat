cleat#4318: one sentinel for a permanent compaction refusal, and the worker parks a run that returns it — so refused runs cannot hold every candidate slot every tick

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/compaction.go` (the refusal returns and the new sentinel), `engine/db.go` only if the candidate query changes, `cmd/cleat-worker/setup.go` (the compaction loop's parking, beside the existing `ErrPayloadDecryption` park), their tests, one `changelog.d/` fragment. It must not run beside another task or pull request that changes `cmd/cleat-worker/setup.go` — cleat#4515 S5 and cleat#4514 S3 both do — or beside another task changing `engine/compaction.go`/`engine/db.go`: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4318 (agreed shape, 2026-11-21): `GetCompactionCandidates` orders `BY e.cnt DESC LIMIT n`, and the worker tries at most `compactionCandidatesPerTick = 10` per store per tick. A run whose compaction is **refused** is not compacted, keeps its event count and stays first; ten such runs leave no attempt for any other run in the store. Today only `ErrPayloadDecryption` is parked (`compactionSkipWindow`); every other refusal is retried next tick forever. The issue's table shows the remaining permanent refusals are not reachable by an ordinary workflow today — this is a robustness gap, and the agreed fix is generic so the next refusal cannot become a starvation incident.

**Read at your head, and quote what you find:** `engine/compaction.go`'s refusal returns; `engine/db.go`'s candidate query and its `compaction_step = min_step` condition; `cmd/cleat-worker/setup.go`'s compaction loop and the `ErrPayloadDecryption` park (the window, and the comment saying why transient errors must not be parked); `engine/store_compaction.go` (or wherever `CompactWorkflowHistory` returns the permanent refusals); cleat#4318's agreed-shape section and cleat#3838's per-shape precedent.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4318` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **One sentinel, `ErrCompactionRefused`**, wrapped by the permanent refusals the issue names (an event type with no code, a type with a code and no arm, and the state/rows step mismatch — keep the exact set from the code, and say which returns you wrapped). **Transient errors are never wrapped** — the park mechanism must not swallow them; show the return-site list in the PR.
2. **The worker parks a run that returns it**, reusing `compactionSkipWindow` exactly as `ErrPayloadDecryption` does (same mechanism, same window; do not add a second timer or a new column). A parked run is retried after the window; state what happens if it still refuses.
3. **The agreement test the issue asks for:** the candidate query keeps a run when `compaction_step IS NULL OR compaction_step = min_step`, while `CompactWorkflowHistory` refuses when `events[0].Step != prev.firstRetainedStep()`. Build runs where the two sources disagree and check the query excludes them (or that the refusal is parked) — so the disagreement is either impossible or harmless.
4. **The starvation test:** ten runs that are refused every tick plus one healthy run over threshold, on one store; the healthy run must be compacted within a bounded number of ticks (state the bound). Mutant: remove the park → the healthy run never compacts → red.
5. **Tests with mutants** for the sentinel (a permanent refusal not wrapped → the park test red; a transient error parked → the transient test red).
6. **One `changelog.d/` fragment** (`fixed:`).

**Not for this task:** the candidate SQL's per-shape exclusion (cleat#3838's shape), the event-quota path (#4694), replay (#4728), `cmd/cleat-worker/setup.go`'s dispatch loop (#4507), any migration.

## Acceptance

- The sentinel wraps exactly the permanent refusals, named in the PR; transient errors are proven not parked.
- A refused run is retried after the window; ten refused runs cannot starve a healthy one (test, with the bound stated).
- The query/`firstRetainedStep` agreement is tested.
- Mutants shown with red names; `gofmt`, `go vet`, the touched packages' tests, the changelog guard.

CONTRACT.md is binding and wins where this file and it disagree.
