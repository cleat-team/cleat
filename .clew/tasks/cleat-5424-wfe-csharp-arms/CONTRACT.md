# Contract: cleat-5424-wfe-csharp-arms

**Parent:** cleat-5424-hostcalls-wait-for-event-arms

Base `develop`, after `cleat-5424-wfe-foundation-python-plain` has merged. One PR, READY, branch `feature/cleat-5424-wfe-csharp-arms`. The body says `Part of #5424` and never `Closes`.

## Consumes from the foundation

- the `wait_for_event` op spec (its contract §1);
- `cases/durable-wait-for-event.json`, measured on Python, the other component SDK;
- the `pollingOps` entries `csharp: wait_for_event_resumable, wait_for_event`;
- the C# plain `expected_unsupported` entry;
- the blank line after TypeScript's `NoArm` entry.

## Delivers

1. **Op-table rows** in the C# block of `runner/optable.go`: `{Op: "wait_for_event_resumable", Method: "WaitForEventMs"}` and `{Op: "wait_for_event", Method: "WaitForEventMs"}`. Delete C#'s `NoArm` entry and its comment (`optable.go:416-420`).
2. **Guest arms.** The C# script guest is NOT under `tests/hostcalls/testdata/guests/`. It is `packages/cleat-csharp/conformance/ConformanceScript*.cs` (READ: `runner/build.go:28-30`; the arm switch is `ConformanceScript.Dispatch.cs`, e.g. `register_update_handler` at `:246`). The parent contract's Files list omits it. Adding it is a stated Deviation.
   - **Resumable.** Call `h.WaitForEventMs(plugin, function, input, names, timeoutMs)` outside a handler. It takes the resumable loop (READ: `HostCalls.Wait.cs:87-107`).
     - Read `timeout_ms` with the guest's existing `Ms(...)` helper, as `await_signals` does (`ConformanceScript.Dispatch.cs:199`).
     - The wrapped 2^63 case must behave as the component half states ("100 years", `HostCalls.Wait.cs:70-72`).
   - **Plain.** Follow the foundation's handler-route spec:
     - `RegisterUpdateHandler(name, handler)` (`HostCalls.Updates.cs:42`), whose handler calls `WaitForEventMs`;
     - then `DispatchUpdates()` (`:107`);
     - inside the handler `_updates.Dispatching` is true, so the plain import is dispatched (`HostCalls.Wait.cs:76-86`).
   - `TestOpTableRowsAreTheCSharpGuestsArms` (`runner/optable_test.go:470`) must pass.
3. **Inventory** (C# block):
   - `wit:durable-wait-for-event` and `wit:durable-wait-for-event-resumable` become `covered`;
   - delete both `expected_unsupported` entries.
4. **Departures.**
   - C# is component, as Python is, so it is expected to agree with the component halves. READ: it converts `timeoutMs <= 0` to 0 and dispatches (`HostCalls.Wait.cs:73`), as Python does.
   - Do NOT edit either case file. Both component halves are measured on Python.
   - A C# tuple that departs is a C# finding. Record it in `known-failures.json` immediately AFTER the first existing csharp entry, citing an issue (C# is not tier 1: `tiers.yaml:522`). If no suitable issue exists, escalate. Never cite #5424.

## Files

- `tests/hostcalls/runner/optable.go` (C# block, and C#'s `NoArm` entry)
- `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs` and `ConformanceScript.cs`
- `tests/hostcalls/inventory.json` (C# block)
- `tests/hostcalls/known-failures.json` (at the insertion point above, only if needed)
- `packages/cleat-csharp/src/Bindings/HostCalls.Wait.cs`: only if a binding defect blocks the arm. Then it gets a `changelog.d/5424-csharp-*.md` fragment.
- **Not:** either case file, `templates.go` (except C#'s own `pollingOps` line, if the first run disproves the foundation's READ entry; state it as a finding).

## Coupling

- `cleat-5424-wfe-rust-arms`: MEDIUM. Disjoint blocks in `optable.go` and `inventory.json`, and different `known-failures.json` insertion points. Only Rust may split the plain case file. They run side by side.
- `cleat-5424-wfe-ts-resumable`: MEDIUM. The two `NoArm` deletions are separated by the foundation's blank line, so the hunks do not abut.
- `cleat-5424-wfe-java-resumable`: LOOSE.
- `cleat-5424-wfe-close`: consumes this child.

## Verification

- **Database.** None (`runner/doc.go:24`); no container.
- **Guard and runner tests.** `go test ./tests/hostcalls/... -count=1 -json`. Test and package fail events must both be 0.
- **C# leg (the real cell, the merge gate).** `CLEAT_HOSTCALLS_SDK=csharp CLEAT_REQUIRE_TOOLCHAINS=csharp go test -count=1 -json -timeout 60m ./tests/hostcalls/...`.
  - Timing: an earlier session measured the C# leg at 10.5 min idle and over 30 min at load 100+.
  - C# builds natively on this arm64 host (measured by an earlier session).
  - Every plain and resumable tuple must pass.
- **C# build.** The `cleat build --target csharp` inside the leg is the build check. If the binding was touched, also run the SDK's own tests.
- **Mutants.** Each is red for the stated reason, then restored and checked by content and by a green re-run.
  - Drop the resumable arm: its tuples read `unarmed` or fail.
  - Make the plain handler skip the wait: the plain outcome departs.
- **Lint and changelog.** `make lint`, `make guards`, `python3 scripts/check-changelog-fragments.py --base origin/develop --body-file <body>`, `python3 scripts/sdk-host-call-coverage.py --check`.
- **Sacrifice order.** At 90 min, drop the second mutant. Never drop the C# leg or the guard tests.

## Not in scope

- Engine semantics.
- #5185's C# child-await entries (leave them).
- #5202.
- Other SDKs.
- The docs.

## PR body and safety

As the parent contract requires:

- per-claim status, commands with their result lines, the mutants;
- Deviations, including the guest path;
- Not done, containers (none);
- public wording, `Signed-off-by:`, DISK-LOW;
- never merge on red.
