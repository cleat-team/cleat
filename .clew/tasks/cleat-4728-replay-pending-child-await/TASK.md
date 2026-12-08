cleat#4728: replay admits a resumable parent at a pending child await after an operator row, and the defer-segment audit-row step collision is fixed — both measured on a real store

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits the replay path around the pending `await_child`/`await_all_children` marker, `engine/store_admin.go` (`adminAppendAudit`'s `MAX(step)+1` insert), the event writer only where the answer's write site must move, their tests, one `changelog.d/` fragment, and `docs/` only if a documented rule changes. It must not run beside cleat#4537 (the overwrite guard is the same store path): if that PR or any other changing `engine/store_event_write.go`/`engine/store_admin.go` is open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4728 is the deliberate follow-up to cleat#4535 (fix in PR #4726, confirm it is merged at your head). After #4726, a run with a pending child-await row followed (at any distance) by an operator `admin_action` row is **refused at replay** with a named divergence instead of the answer being written over the pending row — and outside a defer segment, **no path lets such a parent resume**. Separately, a defer segment that re-suspends with `stepCount` at 1 collides with `adminAppendAudit`'s `MAX(step)+1` insert at the same step; whether the defer's record is dropped or conflicts is UNMEASURED.

**Read at your head, and quote what you find:** the pending-row replay refusal and the `OverPending` handling (`engine/step_dispatcher.go`'s comment, the replay path); `adminAppendAudit` (`engine/store_admin.go`, `MAX(step)+1`); where a child's answer is written for a parent (`engine/store_event_write.go` and the flush path); cleat#4535's and #4726's state; cleat#4537 (the guard work this must not fight).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4728` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Part 1 — measure the state on a real store first.** Build `[await_child pending, admin_action, …]` and show what replay does today (refused with the named divergence). Then **decide where the child's answer is written when an audit row follows the pending row** and state the decision (and the reasoning) in the plan and the PR: the answer must land at the pending row's step so the chain verifies, or at a new step with the pending row resolved — whichever the checksum chain and the dispatcher's `OverPending` rule permit. Implement it so the parent can resume; the operator row must not be reordered or lost.
2. **Part 2 — measure the defer-segment collision, then fix it.** Build `[await_child pending@0, force_fail@1]` and check the defer segment's record against the audit row at step 1 (the segment test: was the defer's call record stored?). Fix `adminAppendAudit` (or the defer segment's step allocation) so the two cannot target one step; state which record moved and why.
3. **Tests:** the resumable-parent case replays and resumes with the chain verifying; the defer-segment collision case stores the defer's record; the divergent cases that must STAY divergent (the ones #4535/#4726 deliberately refuse) are kept, with a mutant that re-allows one.
4. **One `changelog.d/` fragment** (`fixed:`), and `docs/` only if a documented rule (the consumer rule or `ABI.md`) changes — say which.

**Not for this task:** the overwrite guard itself (#4537 — sequence behind this task), the event-quota path (#4694), the compaction park (#4318), any migration.

## Acceptance

- Both measurements are in the PR (a real store, per dialect where the store differs), and both decisions are written down before the fixes.
- The resumable parent resumes and verifies; the defer record is stored; the intentionally divergent cases still diverge.
- Mutants with red names; per-dialect skips/ledger fragments; `gofmt`, `go vet`, the touched packages' tests, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
