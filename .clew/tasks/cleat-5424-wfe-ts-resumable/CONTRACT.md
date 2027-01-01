# Contract: cleat-5424-wfe-ts-resumable

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-plain` has merged. One PR, READY, branch `feature/cleat-5424-wfe-ts-resumable`. The body says `Part of #5424` and never `Closes`.

## Consumes from the foundation

- the `pollingOps` entry `typescript: wait_for_event_resumable`;
- TypeScript's plain identity, already a permanent departure;
- the blank line after TypeScript's `NoArm` entry;
- the shared timeout issue number.

## Delivers

1. **Op-table row** in the TypeScript block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "waitForEvent"}`. Remove `"wait_for_event_resumable"` from TypeScript's `NoArm` list and its comment (`optable.go:412-415`).
2. **Guest arm** in `tests/hostcalls/testdata/guests/typescript/workflow.ts`, in `dispatch` (`:146`):
   - The call is `await ctx.waitForEvent(plugin, function, names, { input, timeoutMs })` (`groups/plugins.ts:123,157`).
   - `input` must be the PARSED case text. The SDK encodes `opts.input` itself (`groups/plugins.ts:171`), so passing the raw string `"{}"` would send `"\"{}\""`.
   - The outcome is the returned value, which the SDK has already parsed from the event (`:199`).
   - `TestOpTableTypeScriptRowsAreTheGuestsArms` (`runner/optable_test.go:261`) must pass.
   - No plain arm: `__cleat_wait_for_event` is never called (`groups/plugins.ts:13-23`), and the foundation recorded that as permanent.
3. **Inventory** (TypeScript block):
   - `core:cleat_wait_for_event_resumable` becomes `covered`;
   - delete its `expected_unsupported` entry.
4. **Timeout departures. TypeScript is TIER 1** (`tiers.yaml:522`), so the Rust and Java route is not open.
   - READ: TypeScript refuses a negative timeout before any dispatch, with its own text (`groups/plugins.ts:162-165`), and dispatches a zero one. So `wfer/negative-timeout-core` (wrong text) and `wfer/zero-timeout-core` (a dispatch where Go's brackets are empty) are expected to depart.
   - A tier-1 known failure must cite an `ABI.md` line carrying the issue (`guard/ledger.go:150-165`). `ABI.md` is outside this task's files, and its line numbers are cited across the tree, so any edit there must be line-neutral.
   - So, if any TypeScript tuple departs:
     1. Do NOT record it, and do NOT edit the case file.
     2. Stop and escalate with the measured departures (tuple, assertion, observed) and the shared issue number.
     3. The coordinator decides between an ABI.md-recorded departure and a case change.
   - Everything else in this contract can be finished first. The identity stays `listed pending` on the shared issue until that is resolved. That means: move it to pending on the shared issue rather than `covered`, keep the `expected_unsupported` entry re-pointed at that issue, and state this as a Deviation.
   - Any entries that ARE added go at the END of `entries`.

## Files

- `tests/hostcalls/runner/optable.go` (TypeScript block and TypeScript's `NoArm` entry)
- `tests/hostcalls/testdata/guests/typescript/workflow.ts`
- `tests/hostcalls/inventory.json` (TypeScript block)
- `tests/hostcalls/known-failures.json` (end of `entries`, only after the coordinator decides)
- `packages/cleat-ts/groups/plugins.ts`, `packages/cleat-ts/host-calls.json`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-typescript-*.md` fragment.
- **Not:** the case files, `ABI.md`, `guard/`, `templates.go` (except TypeScript's own `pollingOps` line if disproved; state it as a finding).

## Coupling

- `cleat-5424-wfe-csharp-arms`: MEDIUM. The two `NoArm` deletions are separated by the foundation's blank line.
- `cleat-5424-wfe-java-resumable`: MEDIUM. Disjoint blocks, and Java inserts known failures before the csharp block.
- `cleat-5424-wfe-rust-arms`: MEDIUM. Disjoint blocks, and Rust inserts at the top.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test and package fail events must both be 0.
- **TypeScript leg (the real cell, the merge gate).** `CLEAT_HOSTCALLS_SDK=typescript CLEAT_REQUIRE_TOOLCHAINS=typescript go test -count=1 -json -timeout 60m ./tests/hostcalls/...`. Every resumable tuple must pass, or the PR takes the escalation route above.
  - Watch `wfer/update-inside-slice` and `wfer/update-at-slice-expiry`. TypeScript's code-9 loop uses `dispatchResumeThen` (`groups/plugins.ts:185-196`), which differs from the other SDKs.
- **Mutant.** Drop the `case`: the resumable tuples read `unarmed` or fail, and `TestOpTableTypeScriptRowsAreTheGuestsArms` goes red. Restore, check by content, re-run green.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, `python3 scripts/sdk-host-call-coverage.py --check`. That script reports TypeScript as `n/a`.

## Not in scope

- A TypeScript plain arm (permanent).
- Engine semantics.
- `ABI.md`.
- Other SDKs.
- The docs.

## PR body and safety

As the parent contract requires: per-claim status, commands with their result lines, the mutant, Deviations, Not done, containers (none), public wording, `Signed-off-by:`, DISK-LOW, never merge on red.
