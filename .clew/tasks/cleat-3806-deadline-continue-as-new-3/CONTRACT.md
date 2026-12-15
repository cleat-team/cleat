# Contract: cleat#5050 — carry a WaitForEvent's remaining deadline across the event-cap continue-as-new

The base is current `develop`. The PR targets `develop`. Third run after the redrafted `cleat-3806-deadline-continue-as-new-2`.

## Contract revision (coordinator, 2026-12-15, round 3)

Made after the plan_review impasse on run ef9a46eb, resolving the round-3 findings:

- **Seed survives compaction front truncation.** The handoff must survive a successor whose repeatable prefix is long enough that compaction front-truncates the successor's earliest events before the wait's first claim. The seed row at position 0 is preserved, and the information needed to match the original path (the path digest over the truncated visible prefix) remains reconstructible after front truncation. To allow this, **a narrowly scoped compaction exception is approved**: compaction may retain the seed row and carry a truncated-prefix digest in its state, or an equivalent minimal mechanism, with tests; no other compaction behaviour may change beyond the D-B field carry already approved. The "seed truncated before any take" residual is not accepted. Add a first-take-after-front-truncation test and a mutation that removes the preservation and turns it red.
- **Crash-window recovery reuses the already-loaded continuation record.** No new store read inside `ContinueAsNew` may add a terminal failure path for a transient read error. **`cmd/cleat-worker/setup.go` may change narrowly** so the worker passes the continuation record it already loaded (from the replayed history/resultHistory it already has) to `ContinueAsNew`, so the crash-window case (record persisted in an earlier attempt, worker died before commit) recovers without a fresh query whose failure reaches the terminal error branch at `cmd/cleat-worker/setup.go:5274–5278`. An equivalent approved retry path is acceptable if the plan justifies it. Because the `cmd/cleat-worker/` change is now approved, the earlier "worker files outside the contract" exclusion is lifted for that narrow purpose only. Add a test: a one-shot read failure followed by recovery yields exactly one successor (and an explicit continuation with no owed deadline is unaffected).
- **Expiry and timestamp flooring are rollover-only.** The new expiry-at-or-past-D path and the stamped `max(realNowMs, s.nowMs)` change apply only to rollover-bound waits (`boundMs > 0`). cleat#4511 update-only waits keep today's signal and promise behaviour; the four-result caller at `engine/promises.go:332` keeps its shape and behaviour (do not force the proposed five-result helper on it). Add a same-signal update-only control alongside T3.

## Contract revision (coordinator, 2026-12-15, round 2 — still binding except where round 3 revises it)

- **Handoff mechanism (replaces "the successor's input carries it").** The guest-visible successor input stays untouched (a guest-supplied or guest-shaped input key is not trusted). The deadline and the takeover decision are carried in **the successor's own durable state**: an engine-written field on the successor's first durable record, stamped before that record is written to the store, and recorded as the decision on that record. It must not depend on the predecessor's history still being retained or being short: a successor that starts after retention or has many post-continuation records must still see it. Every writer of `history[0]` stamps it through one chokepoint or is covered by a source guard that fails on a new `s.history = append(` site (the round-3 example is the child start at `engine/children.go:221-267`, stamped before `StartChildWorkflowAtomic` receives the record). State which other writers can make `history[0]` (e.g. an admin action) and that an unstamped first record from another writer is safe because every execution then binds nothing.
- **Identity guarantee (D-A).** The guarantee is narrowed to a wait **reached along the same recorded path from the start of the run** (the path digest over the recorded prefix). A guest whose control flow before the wait depends on non-deterministic data (Now/RunID, a generated id or timestamp, another call whose result changed) is not covered by this fix: the successor's path differs, the deadline is not carried for it, and the old restarting window remains. Say this plainly in the docs and the PR body (how common that case is). Add the wrong-invocation control (an expired deadline must not apply to a different wait) and the missed-carry case.
- **Compaction (D-B).** If the round-trip test shows a `pathRecord` field is dropped by compaction expansion, either drop that field from `pathRecord` (safe direction) or carry it in compaction. Carrying a field in `compaction.go` is approved; no other compaction behaviour may change (except the round-3 front-truncation preservation exception above).
- **Rollover provenance across yield/resume.** A carried wait that resumes after an update must keep its rollover provenance so a fresh await after the carry is consumed cannot add a full slice past D. Test crossing D between the resumed claim and await, including a later slice after the update carry has been consumed.
- **Clock skew.** Derive the timeout and the live wake from the stamp that will actually persist (the durable-clock-floored value), not the pre-clamp value, for rollover-bound waits only per round 3. Add a clock-skew row comparing live and replay wake times against D.
- **Composite guard.** Keep the new bookkeeping outside the wait-for-event composite, or make a narrowly scoped guard allowance that preserves its prohibition on direct history access and recording.

## Files

- `engine/` (the continue-as-new input path in `engine/durablecalls.go`, the wait's timeout handling, `compaction.go` for the D-B field carry and the approved seed/truncated-prefix preservation, their tests), `cmd/cleat-worker/setup.go` only for reusing the already-loaded continuation record (round 3), a skip-ledger fragment if a new dialect-gated test needs one, a changelog fragment, and the docs that state how a wait's timeout is counted if they change (`docs/reference/` only).
- **Not**: `migrations/**` (unless a schema change is unavoidable and then it is named in the PR and stays inside `engine/`-owned migrations), `.github/workflows/**`, `deploy/**`, the pin, `testdata/wait-event-compaction/**`, any other `cmd/` file.

## Behaviour

- A `WaitForEvent` whose timeout spans one or more event-cap continue-as-new runs, reached along the same recorded path, still times out at its original deadline (the successor resumes the remaining time, not a fresh full timeout).
- A wait whose timeout ends before the cap is unchanged.
- A run with no carried deadline behaves as today.
- A successor whose prefix is front-truncated by compaction before the wait's first claim still takes the carried deadline (round 3).
- An update-only wait (no rollover bound) keeps today's signal and promise behaviour (round 3).
- No change to the re-check cap or quota counting of a held wait; the only compaction changes allowed are the D-B field carry and the approved seed/path preservation.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks: the deadline is carried in the successor's durable state (not the guest input) and is available to a delayed successor, including one whose seed would otherwise be front-truncated; the crash-window recovery never adds a terminal error for a transient read failure; the identity narrowing is stated and tested; the rollover provenance survives an update; expiry and timestamp flooring are rollover-only and update-only waits/promises are unchanged; the red-before holds; the boundary and no-deadline cases; the dialect paths share the change; no compaction change beyond what this contract allows and no quota change slipped in.

## Other

- **`Refs #5050`, `Refs #3806`** on their own lines. READY, not a draft.
- The body carries: the representation and why; tests and red-before; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if operator-visible, else `no-changelog: <reason>`.
