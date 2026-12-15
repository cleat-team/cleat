cleat#5050: carry a WaitForEvent's remaining deadline across the event-cap continue-as-new (round 3)

## Why this task exists

PR #5035 (merged) measured #3806 and wrote a proposal in `testdata/wait-event-compaction/README.md` (section "Proposal (step 2; nothing here is implemented)"): **an event-cap continue-as-new restarts a `WaitForEvent`'s timeout window.** `triggerEventCapContinueAsNew` (`engine/step_dispatcher.go:136-139`) gives the successor the original input, so a `WaitForEvent` whose timeout exceeds its time to the cap never times out (arm Q, MEASURED n=1: event cap 60, 12 s re-check, `timeout_ms` 900,000 — still waiting at 1,320 s). Issue #5050 carries the finding and the proposal; read it and the README first.

The previous run (`cleat-3806-deadline-continue-as-new-2`; artifacts under `task_state/cleat-3806-deadline-continue-as-new-2/artifacts/` and at `refs/clew/tasks/cleat-3806-deadline-continue-as-new-2`, tree at `b19cc225`) reached a plan_review impasse at round 3: reviewer 1 PASS (5 NITs); reviewer 2 BLOCKER x2 + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 3)** first: it approves the recovery path and the compaction exception and settles the expiry scope. The plan this run writes must fix these findings, not repeat them.

## What changed from the previous run (plan-review round 3 findings)

1. **Preserve an untaken seed when compaction front-truncates it (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:167–169 drops an untaken deadline when compaction truncates the seed. The truncation at engine/compaction.go:869–875 deletes the oldest entries, and the claim stamp at artifacts/plan.md:187–199 exists only after takeover. A successor suspended after a long, repeatable prefix can therefore lose its seed before reaching the matching wait and start a fresh window. CONTRACT.md:9,23 requires the handoff to survive a long successor history. Preserve the seed and the information needed to match the original path, or obtain a contract revision. Add a first-take test after front truncation. T12 covers a prior take and T12b covers compaction without truncation."
   The Contract revision (round 3) takes the "preserve" branch: the seed row and the path-match information over the truncated prefix must survive front truncation, and a narrowly scoped compaction exception is approved for that. The round-3 plan's "residual: a seed truncated before any take" paragraph is no longer acceptable. Add the first-take-after-front-truncation test (and a mutation that removes the preservation turns it red).
2. **Crash-window recovery must not add a terminal failure (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:264–281 adds a terminal failure to continuation recovery. A transient failure of the added LoadEventHistory call reaches the terminal ContinueAsNew error branch at cmd/cleat-worker/setup.go:5274–5278. A connection reset or read timeout can affect that one query while a subsequent transaction would succeed. This also affects an explicit continuation with no owed deadline when its record was already flushed. Preserve recovery by reusing the continuation record the worker already loaded or by obtaining approval for a retry path. Test a one-shot read failure followed by recovery and exactly one successor."
   The Contract revision (round 3) allows the narrow `cmd/cleat-worker/setup.go` change to reuse the continuation record the worker already loaded (no new store read in `ContinueAsNew` whose failure becomes terminal). The round-3 plan's `r.LoadEventHistory(ctx, P)` fallback error path is dropped or replaced by that reuse. Add the one-shot-read-failure-then-recovery test proving exactly one successor.
3. **Expiry change limited to rollover-bound waits (SHOULD_FIX).** Reviewer finding, verbatim: "[SHOULD_FIX] artifacts/plan.md:565–579 makes expiry and timestamp flooring affect update-only waits with no rollover carry, despite CONTRACT.md:25. The proposed five-result helper also has a four-result caller at engine/promises.go:332. Specify the rollover-only branch up front and preserve the existing update-only signal and promise behavior. Include a same-signal update-only control alongside T3."
   The Contract revision (round 3) settles it: the new expiry/park behaviour applies only to rollover-bound waits (`boundMs > 0`); cleat#4511 update-only waits keep today's behaviour, and the `engine/promises.go:332` four-result caller is preserved (do not change its shape or behaviour). Add the same-signal update-only control alongside T3.

Earlier context (still binding): the round-2 run's plan was built under the Contract revision (round 2) — handoff in the successor's own durable state (seed row at step 0, stamped before the store writes it, not the guest input); identity narrowed to the same recorded path; the D-B compaction field carry; rollover provenance across yield/resume; clock skew from the stamped value; composite guard. Carry those resolutions forward except where the round-3 findings above change them.

## For this task

Implement the proposal's smallest fix under the Contract as revised. Read how the continue-as-new successor's state is built and how the wait's `timeout_ms` is computed today; choose the representation with the reason stated in the PR.

Tests (dialect-gated ones on all three dialects, per dialect with only that DSN, skips read, skip-ledger fragment if needed):
- a `WaitForEvent` whose timeout spans one or more event-cap continue-as-new fires at the original deadline (red before the fix: it stays waiting past it);
- a wait whose timeout is shorter than its time to the cap is unchanged;
- the deadline does not fire early and the boundary (exactly at the deadline) is asserted;
- a backward-compatible run with no carried deadline behaves as today;
- the wrong-invocation control and missed-carry case; the child-start-first T8 row; the compaction round-trip; the update-resume case; the clock-skew row;
- the first-take-after-front-truncation row; the one-shot-read-failure recovery row (exactly one successor); the same-signal update-only control.

Do not change the held-run quota gap (`#5050`'s separate gap, and #3806's own scope): a held `WaitForEvent` advances no quota counter — record it as not done unless it falls out of the same change.

## Not for this task

- A larger re-check cap; a compaction-dropped record kind; any compaction change beyond the approved field carry and the round-3 seed/truncated-prefix exception.
- The held-run quota accounting gap; any new quota check.
- MySQL/SQL Server-specific schema changes beyond what the shared store code needs.

## Acceptance

- `Refs #5050`, `Refs #3806`. Each new assertion has its red-before; targeted tests and tree-scanning guards green.
- The body carries: the representation and why; the identity narrowing and its limits; tests and red-before; Deviations (or "none"); Not done.
- Changelog fragment if operator-visible, else `no-changelog: <reason>`.

CONTRACT.md is binding and wins where this file and it disagree.
