# Contract: cleat-5424-wfe-csharp-arms

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-rust` has merged. One PR, READY, branch `feature/cleat-5424-wfe-csharp-arms`. The body says `Part of #5424`, never `Closes`.

Budget: about 2-3 h (one C# leg plus mutants; see Verification).

## Consumes from the foundation

- The plain row's two ops, `wait_for_event` (the inert route) and `wait_for_event_in_handler` (the handler route), and their args (foundation contract §1).
- `cases/durable-wait-for-event.json`, measured on Python (component) and Rust (core).
- The `pollingOps` entries `csharp: wait_for_event_resumable, wait_for_event_in_handler`. There is deliberately none for `wait_for_event`, so a poll on the inert route is a departure.
- C#'s `NoArm` entry `{"wait_for_event_resumable", "wait_for_event", "wait_for_event_in_handler"}`, and the blank line after TypeScript's entry.
- The C# plain `expected_unsupported` entry and pending listing.

## Delivers

1. **Op-table rows** in the C# block of `runner/optable.go`, all three naming the public `WaitForEventMs`:
   - `{Op: "wait_for_event_resumable", Method: "WaitForEventMs"}`;
   - `{Op: "wait_for_event", Method: "WaitForEventMs"}`;
   - `{Op: "wait_for_event_in_handler", Method: "WaitForEventMs"}`.

   The method must be public. `csharp_surface()` reads only `public` members (`scripts/sdk-host-call-coverage.py:105-116`), and `TestOpTableMatchesTheSurface` checks every row against it. Delete C#'s whole `NoArm` entry and its comment (`optable.go:416-420` at base): every op now has an arm.

2. **An internal overload for the inert route**, in `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` only.
   - **Why it is needed.** C# has no equivalent of Python's flag or Rust's `set_external_dispatch`. `_updates` is private, and `UpdateHandlers._dispatching` has no setter (`src/Runtime/UpdateDispatch.cs:103-107`).
   - **Why it is an overload of `WaitForEventMs`, not a new name.** `TestOpTableRowsAreTheCSharpGuestsArms` requires each arm's body to contain `h.<Method>(` (`runner/optable_test.go:496`). A differently named seam (`h.WaitForEventMsInert(`) does not contain `h.WaitForEventMs(`, and an internal name cannot be the row's method (item 1). So the inert arm must call `h.WaitForEventMs(`.
   - **Why the guest can call it.** The SDK is a source package compiled into the conformance assembly (`build/Cleat.Sdk.props`: `<Compile Include="$(CleatSdkDir)src/**/*.cs">`). So an `internal` member is callable from the guest and is not public API.
   - **The shape.**
     - Add `internal string WaitForEventMs(string pluginName, string functionName, string input, IReadOnlyList<string> eventNames, long timeoutMs, bool inertDispatch)`.
     - It holds today's body (`:61-116`) with two differences: it skips `DispatchUpdates()` when `inertDispatch` is set, and it takes the in-handler branch when `inertDispatch || _updates.Dispatching`.
     - The public method becomes a one-line call of it with `inertDispatch: false`. Argument checks, the 100-year cap and the `<= 0 → 0` conversion (`:65-73`) run unchanged on both paths.
     - No public caller sees a change. With the flag set, the overload matches a running handler, whose `DispatchUpdates` returns at once (`UpdateDispatch.cs:125`), and it matches Python's and Rust's inert routes.
   - **Changelog.** Put `no-changelog: internal test seam in a source package, no public surface change` on its own line in the PR body.
   - **Proof.** Run the C# SDK's existing wait tests: `go test ./tests/csharp/ -list 'Wait'` to name them, then run those.

3. **Guest arms** in `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs`, and a helper in `ConformanceScript.cs`. READ: `runner/build.go:28-30`; the arm switch holds `register_update_handler` at `:246`. This path is outside the parent contract's Files list: Deviation D3.
   - **The timeout argument.** Read `timeout_ms` as a `long` and pass it to the binding unchanged, in all three arms. **Do not use `Ms(...)`**:
     - `Ms` is `(ulong)Math.Max(0L, Int(...))` (`ConformanceScript.cs:171-172`). It clamps a negative to 0 before the binding sees it, so the negative-timeout tuples would measure the guest's clamp, not the binding's (`HostCalls.Wait.cs:73`).
     - `await_signals` uses `Ms` only because `AwaitSignalsMs` takes a `ulong` (`HostCalls.Signals.cs:41`). `WaitForEventMs` takes a `long`.
   - **2^63 (`wfer/wrapped-timeout-refused`, and the plain file's wrap case).** Both are component-only, so C# runs them.
     - `Int` would send `9223372036854775808` through `TryGetValue<double>` and `(long)d` (`ConformanceScript.cs:147-150`). What that out-of-range conversion gives in the wasm build is UNMEASURED. It may saturate to `long.MaxValue`, which is what the case wants, or it may land on `long.MinValue`, which the binding turns into 0, producing "within 0ms" instead of "100 years".
     - So add a guest helper, `TimeoutMs`:
       - it returns the `long` when `TryGetValue<long>` succeeds;
       - it returns `long.MaxValue` for a JSON integer above it, and `long.MinValue` for one below;
       - it throws a guest error for anything else.
     - Why saturation is the faithful mapping: C#'s public surface takes a `long`, so "a value above any long" has exactly one spelling there. The binding's own cap (`HostCalls.Wait.cs:70-72`, message "…100 years…") then refuses it, as Python's refuses 2^63.
     - A departure on these tuples is a **guest defect to fix here, never a C# known failure**.
   - **Resumable arm** (`wait_for_event_resumable`): `h.WaitForEventMs(plugin, function, input, names, TimeoutMs(...))`, called outside a handler, so it takes the resumable loop (`HostCalls.Wait.cs:87-107`).
   - **Inert arm** (`wait_for_event`): `h.WaitForEventMs(plugin, function, input, names, TimeoutMs(...), inertDispatch: true)`.
   - **Handler arm** (`wait_for_event_in_handler`):
     - `RegisterUpdateHandler(update, handler)` (`HostCalls.Updates.cs:42`). Its handler calls the public `h.WaitForEventMs(...)` and stores the result.
     - Then `DispatchUpdates()` (`:107`). The outcome follows the foundation spec.
     - A `CleatSuspendException` escaping dispatch propagates.
   - `TestOpTableRowsAreTheCSharpGuestsArms` (`runner/optable_test.go:470`) must pass.

4. **Inventory** (the C# block of `inventory.json`). The listing rule (foundation §5; `guard/check.go:454,472`; design §7.5), per identity:
   - **If no tuple of the identity departs**: `covered`, and its `expected_unsupported` entry deleted.
   - **Otherwise**: `listed`, with reason `pending: <what departs, measured> #<issue>` (item 5); the `expected_unsupported` entry still deleted, because a kept entry beside a dispatching arm is stale (`check.go:306-313`); and the known-failure entries added.
   - This applies separately to `wit:durable-wait-for-event` and `wit:durable-wait-for-event-resumable`.
   - Add `ambient.in_step` for `wait_for_event_in_handler`: `@durable-register-update-handler` and `@durable-complete-update`. Add nothing for `wait_for_event`.
   - Add `ambient.in_step` for `wait_for_event_resumable`: `@durable-complete-update`, with the pattern `(target code=9 (@durable-complete-update)*)* target`, copying the Go and Python precedent.
     - READ: with no handler registered, `wfer/update-inside-slice` completes the request with an error inside the step.
     - If the C# run shows no such dispatch, omit the entry and say so.

5. **Departures.**
   - C# is a component SDK, as Python is. READ: it converts `timeoutMs <= 0` to 0 and dispatches, as Python does. With item 3's timeout handling, it is expected to agree with every component half, the 2^63 cases included.
   - Do NOT edit either case file.
   - A C# tuple that departs for a reason item 3 does not cover is a C# finding:
     - record it in `known-failures.json` immediately BEFORE the first csharp `await-child/defer-scaffold` entry (index 10 at base);
     - cite an issue: search first, and file one only if none fits;
     - list the identity per item 4.
   - C# is tier 2 (`tiers.yaml:522` lists go, python and typescript), so the entry needs no `abi_cite`. Never cite #5424.

## Files

- `tests/hostcalls/runner/optable.go` (the C# block, and C#'s `NoArm` entry)
- `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs`, `ConformanceScript.cs` (the `TimeoutMs` helper)
- `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs` (the overload in item 2 only)
- `tests/hostcalls/inventory.json` (the C# block)
- `tests/hostcalls/known-failures.json` (the insertion point above, only if needed)
- `tests/hostcalls/runner/templates.go`: only C#'s `pollingOps` line, and only if the first run disproves the foundation's READ entry. State that as a finding.
- **Not:** either case file, `guard/`, other SDK blocks, `UpdateDispatch.cs`.

## Coupling

- `cleat-5424-wfe-java-resumable`: MEDIUM.
  - Both edit `optable.go` and `inventory.json`, in disjoint SDK blocks.
  - In `known-failures.json`, Java inserts after the last python entry (about line 138), and C# inserts before the csharp `await-child` pair (about line 229), about 90 lines apart.
- `cleat-5424-wfe-ts-resumable`: MEDIUM.
  - The two `NoArm` edits are separated by the foundation's blank line.
  - TypeScript does not edit `known-failures.json`.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** Run `go test ./tests/hostcalls/... -count=1 -json`. Test-level and package-level fail events must both be 0.
- **C# leg (the real cell, and the merge gate).** Run `CLEAT_HOSTCALLS_SDK=csharp CLEAT_REQUIRE_TOOLCHAINS=csharp go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Every plain and resumable tuple must pass or read as a declared entry, and each listing must follow item 4.
  - Timing: 10.5 min idle and more than 30 min at load 100+ (MEASURED by an earlier session). C# builds natively on this arm64 host.
- **Mutants.** Each must go red for the stated reason. Restore it, check the restore by content, and re-run green. Narrow with `-run` only after `-list` confirms the pattern selects tuples.
  - (a) Remove the resumable `case`: its tuples read `unarmed`, or the op-table test goes red.
  - (b) The overload calls `DispatchUpdates()` when `inertDispatch` is set: every `wait_for_event` tuple goes red on an untolerated poll token. `wait_for_event` has no `pollingOps` entry, so this is falsifiable by construction, and `wfe/update-waiting-inert` also shows the completion.
  - (c) The handler skips the wait: `wfe/in-handler` departs.
  - (d) Delete the binding's `<= 0 → 0` conversion (`HostCalls.Wait.cs:73`): the negative-timeout component tuples depart, because the guest now passes -1 through unchanged. If they stay green, state it as a finding.
- **Lint and changelog.** Run `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, and `python3 scripts/sdk-host-call-coverage.py --check` (run `--update` only for a difference this change caused).
- **Sacrifice order.** At 90 min, drop mutant (c), then (d). Never drop the C# leg, the guard tests, or mutant (b).

## Not in scope

Engine semantics; #5185's C# child-await entries (leave them); #5202; other SDKs; the docs.

## PR body and safety

- As the parent contract requires: per-claim status, each command with its result line, the mutants, the Deviations (D3: the guest path and the internal overload; D4 if an identity stays listed), Not done, and containers (none).
- Public wording. `Signed-off-by:`. Check DISK-LOW. Never merge on red.
