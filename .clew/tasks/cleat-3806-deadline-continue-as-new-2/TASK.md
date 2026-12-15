cleat#5050: carry a WaitForEvent's remaining deadline across the event-cap continue-as-new (round 2)

## Why this task exists

PR #5035 (merged) measured #3806 and wrote a proposal in `testdata/wait-event-compaction/README.md` (section "Proposal (step 2; nothing here is implemented)"): **an event-cap continue-as-new restarts a `WaitForEvent`'s timeout window.** `triggerEventCapContinueAsNew` (`engine/step_dispatcher.go:136-139`) gives the successor the original input, so a `WaitForEvent` whose timeout exceeds its time to the cap never times out (arm Q, MEASURED n=1: event cap 60, 12 s re-check, `timeout_ms` 900,000 — still waiting at 1,320 s). Issue #5050 carries the finding and the proposal; read it and the README first.

## What changed from the previous run (plan-review round 3 findings and a contract revision)

The previous run (`cleat-3806-deadline-continue-as-new`; artifacts under `task_state/cleat-3806-deadline-continue-as-new/artifacts/` and at `refs/clew/tasks/cleat-3806-deadline-continue-as-new`: `plan.md` 50 KB, `review-plan-round1..3-*.md`, replies; tree at `199f0636`) reached a plan_review impasse at round 3: one reviewer BLOCKER + 2 SHOULD_FIX + 4 NITs; one reviewer BLOCKER x3 + SHOULD_FIX x3. Read the CONTRACT's new **Contract revision (round 2)** first: it answers the plan's open D-A/D-B questions and replaces "the successor's input carries the deadline". The plan this run writes must fix these findings, not repeat them:

1. **Every writer of the successor's first record stamps it, before the store write (BLOCKER).** The round-3 plan named two stamp sites (`recordEvent`, `recordEventPersisted`), but a third exists: `engine/children.go:221-267` builds a `child_workflow` record itself, passes it to `StartChildWorkflowAtomic` (which inserts it in the child's transaction) and then appends it with `s.history = append(s.history, rec)` and `s.stepCount++` at `:267`, with no call to `recordEvent` (`rg 's.history = append' engine/*.go` gives `children.go:267`, `callintent.go:239`, `lifecycle.go:301`). Stamp through one chokepoint that every history append goes through, or add the stamp at `children.go` **before** `StartChildWorkflowAtomic` receives `rec` (stored row and in-memory row must match); add a T8 row whose successor's first call is a child start with a child store, asserting the stored record carries the field; add a source guard failing on a new `s.history = append(` site not on the list (with a known-positive by removing the stamp on a copy); say which other writers can make `history[0]` and that an unstamped first record from another writer is safe.
2. **Durable handoff available to a delayed successor (BLOCKER).** The round-3 plan kept the deadline out of the successor's input and made it contingent on the predecessor's history remaining available (it silently started a fresh timeout after retention or beyond 256 post-continuation records). Per the Contract revision, carry it in the successor's own durable state (an engine-written field stamped on the successor's first durable record before the store write, recorded as the decision there); it must not depend on the predecessor's history being retained or short.
3. **Wait identity guarantee (BLOCKER).** The plan did not establish logical wait identity: a guest can choose between two identical-argument waits using Now or RunID (`engine/engine.go:1142-1149`, `cleat/runtime_workflow.go:37-41`) with an empty recorded prefix, so a new invocation can inherit an expired deadline and time out early, or the original invocation gets a fresh window when an unrelated earlier call returns differently. Under the Contract revision the guarantee is narrowed to a wait reached along the **same recorded path** (path digest over the recorded prefix); state the narrowing and how common the dropped case is (e.g. a durable call returning a generated id or timestamp then a long wait), add the wrong-invocation control and the missed-carry case.
4. **Rollover bound survives yield/resume after an update (BLOCKER).** The round-3 plan disabled the rollover bound when a carried wait resumed after an update: the resumed call kept the deadline but returned carried=false, so a fresh await could add a full slice and wake after D (`engine/signaller.go:214-225`); an update carry is taken once and cannot bound later slices. Retain rollover provenance across the yield/resume and test crossing D between the resumed claim and await, including a later slice after the update carry is consumed.
5. **Digest survives compaction (SHOULD_FIX).** The take decision is recomputed on every execution from `s.history[:s.stepCount]`, but on replay of a compacted successor that history is the compaction's expansion, which keeps a per-type field subset (`compaction.go:647-860`; e.g. heartbeat keeps `Service`/`Op`, await_signals keeps `SignalNames`/`TimeoutMs`, call drops `Attempt`; front truncated beyond 10,000 events). Add a round-trip test over every event type (iterate types by the same reflection the compaction guard uses) asserting `waitPathDigest(records) == waitPathDigest(buildFullHistoryFromCompaction(extractCompactionState(records)))`; for a failing type drop the field from `pathRecord` or carry it in compaction (approved in the Contract revision); add a mutation removing a compaction arm field and see the test red.
6. **Clock skew (SHOULD_FIX).** `engine/lifecycle.go:297-302` floors the recorded stamp to the durable clock while `engine/signaller.go:214-225` parks against the pre-clamp `carriedUntil`, so a worker clock behind the durable clock makes replay wake later than live. Derive the timeout and live wake from the stamp that will persist, and add a clock-skew row comparing live and replay wake times against D.
7. **Composite guard (SHOULD_FIX).** The round-3 plan added two session selectors in `wait_for_event.go` that the composite guard rejects (`engine/a_wait_for_event_stays_composite_test.go:15-39`). Keep the bookkeeping outside the composite or make a narrowly scoped guard allowance that preserves its prohibition on direct history access and recording.
8. **Mutations isolate their property (SHOULD_FIX).** Round-3 mutations 4, 5 and 2 did not isolate: mutation 4 cannot change E1(a)'s empty prefix; mutation 5 cannot equalise T4/E2 prefixes that differ in record count and kind; mutation 2 removes a condition while the guest's `eventCapOwed` is still empty. Use fixtures/mutations that isolate each property and report only demonstrated red-before results.
9. **NITs to take or decline in writing:** log at Info when a wait reaches a `rolloverWaits` entry with the same identity and a different path (workflow id, identity, both digests' first 8 hex) and once when a run ends with entries untaken; say in the PR that the extra workflow-row / event-tail read on a fresh run has the `ensureLimits` precedent and is skipped with no store; order the third stamp site and the compaction digest test in steps 1-2; say which runtime E1(b) ran on (wazero vs wasmtime fallback).

## For this task

Implement the proposal's smallest fix under the Contract revision above. Read how the continue-as-new successor's state is built and how the wait's `timeout_ms` is computed today; choose the representation with the reason stated in the PR.

Tests (dialect-gated ones on all three dialects, per dialect with only that DSN, skips read, skip-ledger fragment if needed):
- a `WaitForEvent` whose timeout spans one or more event-cap continue-as-new fires at the original deadline (red before the fix: it stays waiting past it);
- a wait whose timeout is shorter than its time to the cap is unchanged;
- the deadline does not fire early and the boundary (exactly at the deadline) is asserted;
- a backward-compatible run with no carried deadline behaves as today;
- the wrong-invocation control and missed-carry case; the child-start-first T8 row; the compaction round-trip; the update-resume case; the clock-skew row.

Do not change the held-run quota gap (`#5050`'s separate gap, and #3806's own scope): a held `WaitForEvent` advances no quota counter — record it as not done unless it falls out of the same change.

## Not for this task

- A larger re-check cap; a compaction-dropped record kind; any change to compaction beyond the approved D-B field carry.
- The held-run quota accounting gap; any new quota check.
- MySQL/SQL Server-specific schema changes beyond what the shared store code needs.

## Acceptance

- `Refs #5050`, `Refs #3806`. Each new assertion has its red-before; targeted tests and tree-scanning guards green.
- The body carries: the representation and why; the identity narrowing and its limits; tests and red-before; Deviations (or "none"); Not done.
- Changelog fragment if operator-visible, else `no-changelog: <reason>`.

CONTRACT.md is binding and wins where this file and it disagree.
