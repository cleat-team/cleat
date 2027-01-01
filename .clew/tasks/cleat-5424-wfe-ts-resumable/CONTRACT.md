# Contract: cleat-5424-wfe-ts-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-ts-resumable`. The body says `Part of #5424` and never `Closes`.

Budget: about 1.5-2.5 h (one TypeScript leg with the arm, then one more without it on route B, plus the mutants).

## Consumes from the foundation

- The `pollingOps` entry `typescript: wait_for_event_resumable`.
- TypeScript's plain identity, already recorded as a permanent departure: the inventory listing, `expected_unsupported`, `permanentFor`, and both plain ops in TypeScript's `NoArm` list.
- The blank line after TypeScript's `NoArm` entry.
- The shared timeout issue, which the foundation files. Find it by its exact title:

      gh issue list --search 'in:title "wait-for-event: core-ABI SDKs disagree with Go"' --state all --json number,title

  If the search finds zero or several matches, escalate. **This child never files the shared issue.**

## Why this child has two routes, and why neither records a known failure

- **TypeScript is tier 1** (`tiers.yaml:522`). The design lets a tier-1 SDK carry a known failure only for "a recorded departure … produced by the engine" (`docs/design/cross-sdk-conformance.md` §7.5, the "Tier 1." bullet; `tiers.yaml:79-87` states the same carve-out).
- tiers.yaml's record of TypeScript's promotion rests on the ledger holding no TypeScript entry (`tiers.yaml:433-435`).
- The departures expected here are produced by the SDK, not the engine (READ, `groups/plugins.ts:160-166`):
  - TypeScript refuses a negative timeout with its own text, where the core half wants `rounds to 0ms`;
  - it dispatches a zero timeout, where the core half wants empty brackets.
- So a TypeScript entry for them is not allowed, even though the guard checks only the issue token on the cited ABI.md line (`guard/ledger.go:148-166`).
- **Round 2's ABI.md route (old D4) is withdrawn.** This child edits neither `ABI.md` nor `known-failures.json`.
- A case change cannot state both behaviours (the schema splits only by ABI; there is no `only_sdk`). A binding change is wait semantics, which TASK.md §5 rules out. So TypeScript gets no arm while a tuple departs.

## Delivers

1. **Measure first, with the arm in place.**
   - Add the op row `{Op: "wait_for_event_resumable", Method: "waitForEvent"}` in the TypeScript block of `runner/optable.go`.
   - Remove `"wait_for_event_resumable"` from TypeScript's `NoArm` list.
   - Add the arm in `tests/hostcalls/testdata/guests/typescript/workflow.ts`, in `dispatch` (`:146`):
     - call `await ctx.waitForEvent(plugin, function, names, { input, timeoutMs })` (`groups/plugins.ts:123,157`);
     - `input` must be the PARSED case text. The SDK encodes `opts.input` itself (`:171`), so passing the raw `"{}"` would send `"\"{}\""`;
     - the outcome is the value the SDK returns, already parsed (`:199`).
   - Delete the resumable `expected_unsupported` entry; otherwise the run reports it stale (`runner/leg.go:1849-1862`).
   - Run the TypeScript leg (Verification), and record every resumable tuple's status and, for a failure, its failed set `F`.
2. **Route A: no resumable tuple departs.** Land the state from item 1:
   - the row and the arm;
   - `NoArm` keeps both plain ops, and the comment loses its resumable sentence (`optable.go:412-415`);
   - `core:cleat_wait_for_event_resumable` becomes `covered`, with the `expected_unsupported` entry deleted;
   - `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, as Go and Python have it. If the run shows no completion inside the step, omit it and say so.
   - `TestOpTableTypeScriptRowsAreTheGuestsArms` (`optable_test.go:261`) and `TestArmImportsDropsExactlyTheNoArmIdentities` (`:429`) must stay green.
3. **Route B: any resumable tuple departs** (expected by READ: `wfer/zero-timeout-core` and `wfer/negative-timeout-core`). Land **without** the arm:
   - Revert item 1's row, arm and `NoArm` removal. `TestOpTableTypeScriptRowsAreTheGuestsArms` pins that the guest has no `case` for a `NoArm` op, so the arm cannot stay behind.
   - Keep the `expected_unsupported` entry. Re-point both it and the inventory listing from #5424 to the shared issue. They must cite the same issue (`guard/check.go:232`).
   - The new reason says what departs, as measured: for example, `pending: TypeScript refuses a negative timeout with its own text and dispatches a zero one, where the core halves assert Go's pre-host refusal; an SDK-produced departure cannot be a tier-1 known failure (design 7.5) #<shared issue>`.
   - Re-point the `NoArm` comment's `(cleat#5424)` to the shared issue.
   - Put each departing tuple's measured `F` in the PR body, so the shared issue's owner has the evidence.
   - A departure in `wfer/update-inside-slice` or `wfer/update-at-slice-expiry` is not a timeout departure: TypeScript's code-9 loop uses `dispatchResumeThen` (`groups/plugins.ts:185-196`). Stop and escalate with the tuple rather than filing it under the timeout issue.
4. **The promotion control** (`tests/hostcalls/guard/promotion_test.go:108-130`).
   - **Route B:** TypeScript keeps a `listed pending` K2 identity, which is not skipped (`guard/promotion.go:164-180`), so `ClausePending` stays unmet and the test stays green as written. Edit only its comment, to name the new issue.
   - **Route A:** TypeScript has no K1-K4 pending identity left (its #4193 rows are K5, skipped at `promotion.go:176-178`), so the test goes red, and its message says to update it in the PR that made it so. Edit it:
     - Python stays the pending-clause control: blocked, with `ClausePending` unmet on its #5185 identities, and counted in `blocked`;
     - TypeScript asserts exactly what `PromotionBar` returns on this PR's tree: `assertPromotable` if it is promotable, otherwise the unmet clauses it names;
     - `blocked == 0` still fails, so the control never goes empty.

## Files

- `tests/hostcalls/runner/optable.go` (the TypeScript block and TypeScript's `NoArm` entry)
- `tests/hostcalls/testdata/guests/typescript/workflow.ts` (route A only)
- `tests/hostcalls/inventory.json` (the TypeScript block)
- `tests/hostcalls/guard/promotion_test.go` (item 4)
- `packages/cleat-ts/groups/plugins.ts`: only if a binding defect other than the timeout policy blocks the arm. Then add a `changelog.d/5424-typescript-*.md` fragment.
- **Not:**
  - `ABI.md` and `known-failures.json`;
  - the case files;
  - `templates.go`, except TypeScript's own `pollingOps` line if the first run disproves it (state that as a finding);
  - other `guard/` files.

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM. The two `NoArm` edits are separated by the foundation's blank line.
- `cleat-5424-wfe-java-resumable`: MEDIUM. The blocks are disjoint.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** Run `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0, including `TestPromotionBarRealTreeIsBlocked`.
- **TypeScript leg (the real cell, and the merge gate).** Run `CLEAT_HOSTCALLS_SDK=typescript CLEAT_REQUIRE_TOOLCHAINS=typescript go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Run it once with the arm (item 1).
  - On route B, run it again on the landed tree: the resumable tuples must read `unsupported`.
- **Mutants.** Each must go red for the stated reason. Restore it, check the restore by content, and re-run green.
  - Route A (a): drop the `case`. The resumable tuples read `unarmed`, and `TestOpTableTypeScriptRowsAreTheGuestsArms` goes red.
  - Route A (b): restore the pending-clause assertion for TypeScript. `TestPromotionBarRealTreeIsBlocked` goes red with its message.
  - Route B (c): make the `expected_unsupported` reason cite a different issue from the listing. The guard names "expected gap does not match the inventory" (`check.go:232`).
- **Lint and changelog.** Run `make lint` and `make guards`. Run `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`; tests only, so the body takes `no-changelog:`. Run `python3 scripts/sdk-host-call-coverage.py --check`, which reports TypeScript as `n/a`.
- **Sacrifice order.** At 2 h, drop route A's mutant (b) to a reading of the test diff. Never drop the leg runs, the guard tests, or the one mutant of the route taken ((a) or (c)).

## Not in scope

A TypeScript plain arm (permanent); any TypeScript known-failure entry; ABI.md; engine semantics and the TypeScript timeout policy; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, which route was taken and why (the measured statuses), the mutants, the Deviations (D2; D4 on route B), Not done, and containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
