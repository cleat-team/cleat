# Contract: cleat-5424-wfe-ts-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-ts-resumable`. The body says `Part of #5424` and never `Closes`.

Budget: about 2-3 h (one TypeScript leg, a mutant, and the ABI.md record if the route needs it).

## Consumes from the foundation

- The `pollingOps` entry `typescript: wait_for_event_resumable`.
- TypeScript's plain identity, already a permanent departure: the inventory listing, `expected_unsupported`, `permanentFor`, and `wait_for_event` in TypeScript's `NoArm` list.
- The blank line after TypeScript's `NoArm` entry.
- The shared timeout issue number: the `issue` of the foundation's Rust `wfer/*-timeout-core` entries in `known-failures.json` on `develop`. This is the same command as in the Java contract:

      git show origin/develop:tests/hostcalls/known-failures.json | python3 -c 'import json,sys; print(sorted({e["issue"] for e in json.load(sys.stdin)["entries"] if e["sdk"]=="rust" and "-timeout-core" in e["case"]}))'

  - If it prints `[]`, search (`gh issue list --search "wait-for-event timeout core" --state all`).
  - File an issue only if none exists. If the token cannot create issues, escalate.

## Delivers

1. **Op-table row** in the TypeScript block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "waitForEvent"}`.
   - Remove `"wait_for_event_resumable"` from TypeScript's `NoArm` list, and its sentence from the comment (`optable.go:412-415` at base).
   - **Keep `"wait_for_event"`** and its permanent reason.
   - `TestArmImportsDropsExactlyTheNoArmIdentities` (`optable_test.go:429`) must stay green.
2. **Guest arm** in `tests/hostcalls/testdata/guests/typescript/workflow.ts`, in `dispatch` (`:146`):
   - Call `await ctx.waitForEvent(plugin, function, names, { input, timeoutMs })` (`groups/plugins.ts:123,157`).
   - `input` must be the PARSED case text. The SDK encodes `opts.input` itself (`:171`), so passing the raw `"{}"` would send `"\"{}\""`.
   - The outcome is the value the SDK returns, already parsed (`:199`).
   - `TestOpTableTypeScriptRowsAreTheGuestsArms` (`optable_test.go:261`) must pass.
   - No plain arm (Deviation D2).
3. **Inventory** (TypeScript block):
   - `core:cleat_wait_for_event_resumable` becomes `covered`; delete its `expected_unsupported` entry on BOTH routes below.
     - READ: once the arm exists, its tuples no longer read `unsupported`. The runner (`runner/leg.go:1849-1862`) and `CheckResults` (`guard/check.go:306-313`) both report a kept entry as `stale: … delete the expected_unsupported entry`.
     - So a kept entry cannot land beside the arm.
   - Add `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, as Go and Python have it. If the TypeScript run shows no completion inside the step, omit it and say so.
4. **Timeout departures: the route is decided now** (Deviation D4; the coordinator ratifies it with this DAG).
   - **Why departures are expected (READ).** The resumable file's core halves assert Go's pre-host refusal: `rounds to 0ms`, with empty brackets. TypeScript departs on both:
     - it refuses a negative timeout with its own text, before any dispatch (`groups/plugins.ts:160-166`);
     - it dispatches a zero one, which the host then times out.
   - **Why a case change cannot fix it (READ).** The case schema splits only by ABI. There is no `only_sdk`. So Go's core behaviour and TypeScript's cannot both be stated.
   - **Why the binding is not changed.** That would be the wait semantics, which TASK.md §5 rules out of scope.
   - **The route: an ABI.md-recorded departure.** TypeScript is tier 1 (`tiers.yaml:522`), so a known failure must cite an `ABI.md` line that carries the issue token (`guard/ledger.go:148-166`). For each departing tuple:
     1. Append one sentence to an existing line of ABI.md §2.61 (from `ABI.md:2354`). It says what TypeScript does at a zero and at a negative timeout, and names the shared issue as `#<n>`. The `timeout_ms` row at `:2367` is the natural line.
        - **The edit is line-neutral.** Append to the line; never insert one. ABI.md line numbers are cited across the tree (for example `ABI.md:714` in `known-failures.json`).
        - Check: `git diff --stat ABI.md` shows equal insertions and deletions, and `git diff -U0 ABI.md | grep -c '^@@'` is 1.
     2. Add a `known-failures.json` entry at the END of `entries`, with `issue` and `abi_cite: "ABI.md:<line>"`.
   - **`max` is UNMEASURED.** `9223372036854775807` parses to a JS number that passes the finite check and is expected to saturate at the host. If it departs, record it the same way.
   - If NO tuple departs, there is no ABI.md edit and no entry. Say so.
5. **The promotion control** (`tests/hostcalls/guard/promotion_test.go:108-130`).
   - Today the test requires every non-Go tier-1 SDK to carry an unmet PENDING clause.
   - After item 3, TypeScript has no K1-K4 pending identity: its #4193 rows are K5, and the pending clause skips K5 (`guard/promotion.go:176-178`). So the test goes red, and its own message says to update it in the PR that made it so.
   - Edit it so that:
     - **Python** stays the pending-clause control: blocked, with `ClausePending` unmet on its #5185 identities, and counted in `blocked`.
     - **TypeScript** asserts exactly what this PR produces:
       - if item 4 recorded no entry, `assertPromotable(t, bar)`, as Go is;
       - if it recorded entries, `bar.Promotable == false` with `ClauseKnownFailure` unmet, `ClausePending` met, and the unmet entries naming the recorded `wfer/*-timeout-core` cases.
     - Rewrite the comment at `:101-110` to say which of the two.
   - `blocked == 0` still fails the test, so the control never goes empty.

## Files

- `tests/hostcalls/runner/optable.go` (TypeScript block and TypeScript's `NoArm` entry)
- `tests/hostcalls/testdata/guests/typescript/workflow.ts`
- `tests/hostcalls/inventory.json` (TypeScript block)
- `tests/hostcalls/guard/promotion_test.go` (item 5)
- `tests/hostcalls/known-failures.json` (END of `entries`; only on the departure route)
- `ABI.md` (one line-neutral append in §2.61; only on the departure route). This file is outside the parent contract's list: Deviation D4.
- `packages/cleat-ts/groups/plugins.ts`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-typescript-*.md` fragment.
- **Not:**
  - the case files;
  - `templates.go`, except TypeScript's own `pollingOps` line if the first run disproves it (state it as a finding);
  - other `guard/` files.

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM.
  - The two `NoArm` edits are separated by the foundation's blank line.
  - C# inserts its `known-failures.json` entries before its `await-child` pair, and this child appends after that pair, so one two-entry pair of about 44 lines separates the two hunks.
- `cleat-5424-wfe-java-resumable`: MEDIUM. Disjoint blocks; Java inserts before the csharp entries.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0. This includes `TestPromotionBarRealTreeIsBlocked` and the ledger check.
- **TypeScript leg (the real cell, the merge gate).** `CLEAT_HOSTCALLS_SDK=typescript CLEAT_REQUIRE_TOOLCHAINS=typescript go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Every resumable tuple must pass, or read as its recorded entry.
  - Watch `wfer/update-inside-slice` and `wfer/update-at-slice-expiry`: TypeScript's code-9 loop uses `dispatchResumeThen` (`groups/plugins.ts:185-196`). A departure there is not a timeout departure. Stop and escalate with the tuple; do not record it under the timeout issue.
- **Mutants.** Each must be red for the stated reason. Restore it, check the restore by content, and re-run green.
  - (a) Drop the `case`: the resumable tuples read `unarmed`, and `TestOpTableTypeScriptRowsAreTheGuestsArms` goes red.
  - (b) On the departure route, change the `abi_cite` to a line without the token: the ledger check names "not a recorded departure".
  - (c) Restore the pending-clause assertion for TypeScript: `TestPromotionBarRealTreeIsBlocked` goes red with its message.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>` (tests and ABI.md text only: `no-changelog:`), `python3 scripts/sdk-host-call-coverage.py --check` (it reports TypeScript as `n/a`).
- **Sacrifice order.** At 2 h, drop mutant (c) to a reading of the test diff. Never drop the leg, the guard tests, or mutant (a).

## Not in scope

A TypeScript plain arm (permanent); engine semantics; any other ABI.md text; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, the mutants, Deviations (D2, and D4 with the ABI.md line), Not done, containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
