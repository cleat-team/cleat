# Contract: cleat-5424-wfe-csharp-arms

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-csharp-arms`. The body says `Part of #5424`, never `Closes`.

Budget: about 2-3 h (one C# leg plus mutants; see Verification).

## Consumes from the foundation

- The `wait_for_event` op spec with its two routes, `via: "inert"` and `via: "handler"` (foundation contract §1).
- `cases/durable-wait-for-event.json`, measured on Python (component) and Rust (core).
- The `pollingOps` entries `csharp: wait_for_event_resumable, wait_for_event`.
- C#'s `NoArm` entry `{"wait_for_event_resumable", "wait_for_event"}` and the blank line after TypeScript's entry.
- The C# plain `expected_unsupported` entry and pending listing.

## Delivers

1. **Op-table rows** in the C# block of `runner/optable.go`:
   - `{Op: "wait_for_event_resumable", Method: "WaitForEventMs"}`;
   - `{Op: "wait_for_event", Method: "WaitForEventMs"}`.
   
   Delete C#'s whole `NoArm` entry and its comment (`optable.go:416-420` at base). Both ops now have arms, so nothing is left in it.

2. **An internal seam for the inert route**, in `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` only.
   - **Why it is needed.** C# has no equivalent of Python's flag or Rust's `set_external_dispatch`. `_updates` is private and `UpdateHandlers._dispatching` has no setter (`src/Runtime/UpdateDispatch.cs:103-107`).
   - **Why the guest can call it.** The SDK is a source package compiled into the conformance assembly (`build/Cleat.Sdk.props`: `<Compile Include="$(CleatSdkDir)src/**/*.cs">`). So an `internal` member is callable from the guest and is not public API.
   - **The shape.**
     - Extract the body of the in-handler branch (`HostCalls.Wait.cs:76-86`) into a private helper.
     - `WaitForEventMs` calls the helper where it now runs that branch inline. There is no behaviour change for any public caller.
     - Add `internal string WaitForEventMsInert(...)`. It takes `WaitForEventMs`'s parameters, performs the same argument checks and `timeoutMs <= 0 → 0` conversion (`:65-73`), and calls the same helper, with no `DispatchUpdates()`.
     - Without the dispatch, it matches a running handler, whose `DispatchUpdates` returns at once (`UpdateDispatch.cs:125`). It also matches Python's and Rust's inert routes, which make no poll.
   - **Changelog.** `no-changelog: internal test seam in a source package, no public surface change` on its own line in the PR body.
   - **Proof.** Run the C# SDK's existing wait tests: `go test ./tests/csharp/ -list 'Wait'` to name them, then run those.

3. **Guest arms** in `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs` (and `ConformanceScript.cs` if a helper is needed). READ: `runner/build.go:28-30`; the arm switch holds `register_update_handler` at `:246`. This path is outside the parent contract's Files list; that is Deviation D3.
   - **Resumable arm.** `h.WaitForEventMs(plugin, function, input, names, timeoutMs)`, called outside a handler, so it takes the resumable loop (`HostCalls.Wait.cs:87-107`). Read `timeout_ms` with the guest's `Ms(...)` helper, as `await_signals` does (`ConformanceScript.Dispatch.cs:199`).
   - **Plain arm.**
     - `via: "inert"`: `h.WaitForEventMsInert(...)`.
     - `via: "handler"`: `RegisterUpdateHandler(update, handler)` (`HostCalls.Updates.cs:42`), whose handler calls `h.WaitForEventMs(...)` and stores the result, then `DispatchUpdates()` (`:107`). The outcome follows the foundation spec.
     - A `CleatSuspendException` escaping dispatch propagates.
   - `TestOpTableRowsAreTheCSharpGuestsArms` (`runner/optable_test.go:470`) must pass.

4. **Inventory** (C# block of `inventory.json`):
   - `wit:durable-wait-for-event` and `wit:durable-wait-for-event-resumable` become `covered`, and both `expected_unsupported` entries are deleted.
   - Add `ambient.in_step` for `wait_for_event`: `@durable-register-update-handler` and `@durable-complete-update` (the handler route).
   - Add `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, copying the Go and Python precedent.
     - READ: with no handler registered, `wfer/update-inside-slice` completes the request with an error inside the step.
     - If the C# run shows no such dispatch, omit the entry and say so.

5. **Departures.**
   - C# is component, as Python is. READ: it converts `timeoutMs <= 0` to 0 and dispatches, as Python does. So it is expected to agree with every component half.
   - Do NOT edit either case file.
   - A C# tuple that departs is a C# finding. Record it in `known-failures.json` immediately BEFORE the first csharp `await-child/defer-scaffold` entry (index 10 at base), citing an issue: search first, and file one if none fits.
   - C# is tier 2 (`tiers.yaml:522`), so the entry needs no `abi_cite`. Never cite #5424.

## Files

- `tests/hostcalls/runner/optable.go` (C# block, and C#'s `NoArm` entry)
- `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs`, `ConformanceScript.cs`
- `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` (the seam in item 2 only)
- `tests/hostcalls/inventory.json` (C# block)
- `tests/hostcalls/known-failures.json` (the insertion point above, only if needed)
- `tests/hostcalls/runner/templates.go`: only C#'s `pollingOps` line, and only if the first run disproves the foundation's READ entry. State that as a finding.
- **Not:** either case file, `guard/`, other SDK blocks, `UpdateDispatch.cs`.

## Coupling

- `cleat-5424-wfe-java-resumable`: MEDIUM.
  - Both edit `optable.go` and `inventory.json`, in disjoint SDK blocks.
  - In `known-failures.json`, Java inserts after the last python entry (about line 138). C# inserts before the csharp `await-child` pair (about line 229), roughly 90 lines apart.
- `cleat-5424-wfe-ts-resumable`: MEDIUM.
  - The two `NoArm` edits are separated by the foundation's blank line.
  - TypeScript appends to the END of `known-failures.json`, one csharp entry pair below C#'s point.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- **C# leg (the real cell, the merge gate).** `CLEAT_HOSTCALLS_SDK=csharp CLEAT_REQUIRE_TOOLCHAINS=csharp go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Every plain and resumable tuple must pass, or read as a declared entry.
  - Timing: 10.5 min idle and more than 30 min at load 100+ (MEASURED by an earlier session). C# builds natively on this arm64 host.
- **Mutants.** Each must be red for the stated reason. Restore it, check the restore by content, and re-run green. Narrow with `-run` after `-list` confirms the pattern selects tuples.
  - (a) The resumable `case` is removed: its tuples read `unarmed`, or the op-table test goes red.
  - (b) `WaitForEventMsInert` calls `DispatchUpdates()`: the plain d0 tuple goes red, or the trace shows a poll the case does not state. If neither happens, the seam's no-poll claim is unproven, and that is stated as a finding.
  - (c) The handler skips the wait: `wfe/in-handler` departs.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, and `python3 scripts/sdk-host-call-coverage.py --check` (run `--update` only for a difference this change caused).
- **Sacrifice order.** At 90 min, drop mutant (c). Never drop the C# leg, the guard tests, or mutant (b).

## Not in scope

Engine semantics; #5185's C# child-await entries (leave them); #5202; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, the mutants, Deviations (the guest path, the internal seam), Not done, and containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
