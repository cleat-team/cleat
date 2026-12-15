# Contract: cleat#5050 — carry a WaitForEvent's remaining deadline across the event-cap continue-as-new

The base is current `develop`. The PR targets `develop`. Second run after the redrafted `cleat-3806-deadline-continue-as-new`.

## Contract revision (coordinator, 2026-12-15, round 2)

Made after the plan_review impasse on run f2e4a7c3, to answer the design questions the round-3 plan left to the coordinator:

- **Handoff mechanism (replaces "the successor's input carries it").** The guest-visible successor input stays untouched (a guest-supplied or guest-shaped input key is not trusted). The deadline and the takeover decision are carried in **the successor's own durable state**: an engine-written field on the successor's first durable record, stamped before that record is written to the store, and recorded as the decision on that record. It must not depend on the predecessor's history still being retained or being short: a successor that starts after retention or has many post-continuation records must still see it. Every writer of `history[0]` stamps it through one chokepoint or is covered by a source guard that fails on a new `s.history = append(` site (the round-3 example is the child start at `engine/children.go:221-267`, stamped before `StartChildWorkflowAtomic` receives the record). State which other writers can make `history[0]` (e.g. an admin action) and that an unstamped first record from another writer is safe because every execution then binds nothing.
- **Identity guarantee (D-A).** The guarantee is narrowed to a wait **reached along the same recorded path from the start of the run** (the path digest over the recorded prefix). A guest whose control flow before the wait depends on non-deterministic data (Now/RunID, a generated id or timestamp, another call whose result changed) is not covered by this fix: the successor's path differs, the deadline is not carried for it, and the old restarting window remains. Say this plainly in the docs and the PR body (how common that case is). Add the wrong-invocation control (an expired deadline must not apply to a different wait) and the missed-carry case.
- **Compaction (D-B).** If the round-trip test shows a `pathRecord` field is dropped by compaction expansion, either drop that field from `pathRecord` (safe direction) or carry it in compaction. Carrying a field in `compaction.go` is approved; no other compaction behaviour may change. Add the round-trip test over every event type (iterating types by the same reflection the compaction guard uses) and a mutation that removes a compaction arm field to see it red.
- **Rollover provenance across yield/resume.** A carried wait that resumes after an update must keep its rollover provenance so a fresh await after the carry is consumed cannot add a full slice past D. Test crossing D between the resumed claim and await, including a later slice after the update carry has been consumed.
- **Clock skew.** Derive the timeout and the live wake from the stamp that will actually persist (the durable-clock-floored value), not the pre-clamp value. Add a clock-skew row comparing live and replay wake times against D.
- **Composite guard.** Keep the new bookkeeping outside the wait-for-event composite, or make a narrowly scoped guard allowance that preserves its prohibition on direct history access and recording.

## Files

- `engine/` (the continue-as-new input path in `engine/durablecalls.go`, the wait's timeout handling, `compaction.go` only for the D-B field carry, their tests), a skip-ledger fragment if a new dialect-gated test needs one, a changelog fragment, and the docs that state how a wait's timeout is counted if they change (`docs/reference/` only).
- **Not**: `migrations/**` (unless a schema change is unavoidable and then it is named in the PR and stays inside `engine/`-owned migrations), `.github/workflows/**`, `deploy/**`, the pin, `testdata/wait-event-compaction/**`.

## Behaviour

- A `WaitForEvent` whose timeout spans one or more event-cap continue-as-new runs, reached along the same recorded path, still times out at its original deadline (the successor resumes the remaining time, not a fresh full timeout).
- A wait whose timeout ends before the cap is unchanged.
- A run with no carried deadline behaves as today.
- No change to the re-check cap or quota counting of a held wait; the only compaction change allowed is the D-B field carry above.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks: the deadline is carried in the successor's durable state (not the guest input) and is available to a delayed successor; the identity narrowing is stated and tested; the rollover provenance survives an update; the red-before holds; the boundary and no-deadline cases; the dialect paths share the change; no compaction change beyond the approved D-B field carry and no quota change slipped in.

## Other

- **`Refs #5050`, `Refs #3806`** on their own lines. READY, not a draft.
- The body carries: the representation and why; tests and red-before; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if operator-visible, else `no-changelog: <reason>`.
