# Contract: cleat#4193 S6a — the C# `conformance_script` guest and its required `hostcalls (csharp)` leg

**Parent:** cleat-4193-s6-csharp-migrate

Base: current `develop` (S4 merged, a4b3b1a2c or later). PR targets `develop`. Read before building: cleat#4193;
`docs/design/cross-sdk-conformance.md` §3.2–3.6, §4, §5.2–5.4, §6.1–6.6, §7.1–7.5, the §8 S6 row (:1732) and U5/U6 (:1809-1810);
the merged `tests/hostcalls/` tree; the Python guest `tests/hostcalls/testdata/guests/python/workflow.py` (the closest model:
same ABI, `component`); `packages/cleat-csharp/src/Bindings/HostCalls*.cs` and `src/Runtime/Exceptions.cs`.

## Scope

This child makes the C# leg exist, run the whole table, and gate. **It deletes no C# test and no `Group*.cs` entry**: the
migration is the two sibling children's work, and they consume this child's leg.

1. **The guest.** A new `[CleatEntry("conformance_script")]` in `packages/cleat-csharp/conformance/ConformanceScript.cs` (it may
   be split across `ConformanceScript*.cs`). It is the thin interpreter of §5.2: one arm per op that `tests/hostcalls/calls.json`
   has on the component ABI and the C# SDK binds, each arm calling the **public** `HostCalls` method. It brackets every step
   through `h.Log` as `cleat-hostcalls/<nonce>/open|close/<path>`, as the Go and Python guests do. It resolves `$from`. It runs
   `defer` bodies through `Defer`, and side-effect closures from data. It **never catches the SDK's stop/suspend exception**.
   It maps `CleatCallException` (`Exceptions.cs:24-38`: `Code`, `Message`, no retryable property) onto the inventory's
   `failure_surface [code,retryable,text]`. What C# cannot report goes in `failure_gaps` with a reason. JSON uses `JsonNode` or
   `JsonElement` only, because the project is `PublishTrimmed` (`Cleat.Conformance.csproj`).
2. **Before copying the closure-from-data pattern (design U6, :1810),** compare the first closure case against C#'s own
   hand-written closure entry (`GroupG.cs` side effect / `GroupDefer.cs`). Record the comparison in the PR body.
3. **Build glue.** `runner.BuildCSharpGuest` in `tests/hostcalls/runner/build.go`, mirroring `BuildPythonGuest` (:76-110) and
   `tests/csharp/conformance_harness_test.go:80-110` (`conformanceComponent`). It builds once per process with
   `cleat build --target csharp --version 1 packages/cleat-csharp/conformance` and reads `conformance.wasm`. Exit 1 is a finding
   and exit 2 is UNMEASURED; keep the two distinct.
   - **Entry name:** the runner defaults `Entry` to `"run"` (`runner/exec.go:143-145`). Thread `conformance_script` for C# with
     the smallest runner edit that reaches every path: tuples, bracket probe, d0, d0reg, wake, replay. Name that edit in the PR
     body.
   - **`conformance_test.go`:** add a `csharp` arm to the toolchain switch (:168-186), honouring
     `toolchainRequired("csharp")` (docker, as `tests/csharp` gates it), and to the build switch (:205-210). The component path
     already serves `abi == component` (:224).
   - **SDK-iterating runner tests:** add a csharp arm wherever a runner test iterates the script guests per SDK. Re-derive the
     set with `grep -n '"python"' tests/hostcalls/runner/*_test.go tests/hostcalls/*_test.go`; known today are
     `d0_knownpositive_test.go:35`, `leg_test.go:500` and `build_test.go`.
4. **Op table.** Add `OpTable["csharp"]` and, where needed, `NoArm["csharp"]` (`runner/optable.go:25`, `:141`). For each op,
   pick the method whose arm reaches the host call with the argument as the case states it:
   - `SleepMs`, not `Sleep`; `AwaitSignalsMs`; `AwaitPromiseMs`.
   - `AcquireLock`: check for a millisecond form.
   - `ContinueAsNew(input)` for `continue_as_new`, and the two-argument form for `continue_as_new_versioned`.
   - `PollSignal` (`HostCalls.Signals.cs:70`), `GetScope` (`HostCalls.D.cs:95`), `Uuid` (`HostCalls.D.cs:108`).
   - `SideEffect` for `side_effect_recorded`: it asks `SideEffectRecorded` first (`HostCalls.G.cs:123`). Decide composite-only
     by `optable.go:14-19`'s rule and say why.
   - C# has **no** `StartDetached` and no public defer-phase method (`HostCalls.cs:37` is `internal`). Declare each per the
     guard's rules, never as a fabricated `ok` arm.

   Add a `pollingOps["csharp"]` row (`runner/templates.go:445`), re-derived from
   `grep -n DispatchUpdates packages/cleat-csharp/src/Bindings/*.cs`. Add a csharp branch to `renderJSONList`
   (`templates.go:369`) **only if** the first run shows C# spells a JSON list differently from the Go form.
5. **Inventory (C# object only).**
   - `leg` → `required`; `abi` stays `component`.
   - `expected_unsupported` is read from the bindings and checked in both directions by the first run.
   - `ambient.outside` and `in_step` patterns cover what the entry wrapper and composite methods call outside or inside a step.
     Python's `wit:durable-defer-phase` outside entry is the model.
   - Every identity ends `covered`, or `listed` with a reason naming a **specific filed issue** (not "S6 will measure … #4193"),
     or `permanent` with a binding-cited reason.
   - `wit:durable-wait-for-event` and `-resumable` **stay `listed pending`**. Their reason cites `tests/csharp/unbound.d/wait.txt`
     and an issue for the missing C# binding: search first, file if absent.
6. **Expected defects (§8 S6 row).** The C# `wait.txt` gaps, and the C# reads that had no C# test before: now, random, log,
   run-id, poll-cancellation, defer-phase. Each is measured by this leg and ends `covered`, or `listed`, or as a
   `known-failures.json` row (C# rows only, §7.5: exact `departures`, `issue`, `abi_cite`) with a filed issue.
   - Search the tracker before filing.
   - If `gh issue create` is refused, stop and escalate with the issue text. **Never write a row without a real issue number.**
   - Defects are filed, not fixed: no engine or SDK change in this child.
7. **CI and guards.**
   - **The job:** add a `hostcalls-csharp` job named `hostcalls (csharp)` to `.github/workflows/hostcalls.yml`, after the
     python leg, in its own block. Copy the go/python leg's shape (:142-220): `needs: [edit-gate]`, the same `if:`, the results
     env, the skip-budget step, and artifact `hostcalls-results-csharp`. Use `csharp-tier2.yml`'s setup (:68-105: checkout,
     setup-go, the wasmtime prepare step), with `CLEAT_HOSTCALLS_SDK: csharp` and `CLEAT_REQUIRE_TOOLCHAINS: csharp`.
   - **Elsewhere:** append `hostcalls-csharp` to the aggregate's `needs` (:263), and add `hostcalls (csharp)` to the not-required
     legs note at `.github/required-checks.txt:148`.
   - **Coverage and skips:** update `scripts/sdk-host-call-coverage.py` and `scripts/sdk-host-call-coverage-baseline.json`, C#
     only. Add `scripts/skip-ledger.d/hostcalls-legs.tsv` rows (and `scripts/skip-baseline.txt` only if the guard asks) for
     every csharp arm that skips in the go/python legs, and every go/python arm that skips in the csharp leg, by name.
   - **Changelog:** `no-changelog:` in the PR body (tests and CI only).

## Files

- `packages/cleat-csharp/conformance/ConformanceScript*.cs` (new); `Cleat.Conformance.csproj` only if the build needs it. No
  `Group*.cs` or `Smoke.cs` edit.
- `tests/hostcalls/runner/build.go`, `optable.go` (csharp keys only), `templates.go` (csharp `pollingOps`/`renderJSONList`
  rows only), and `exec.go` or `leg.go` only for the entry-name thread.
- The SDK-iterating `*_test.go` files in `tests/hostcalls/runner/` and `tests/hostcalls/` (csharp arms only), and
  `tests/hostcalls/conformance_test.go`.
- `tests/hostcalls/inventory.json` (C# object), `tests/hostcalls/known-failures.json` (C# rows).
- `.github/workflows/hostcalls.yml` (the new job, plus one `needs` entry) and `.github/required-checks.txt` (one comment line).
- `scripts/sdk-host-call-coverage.py`, `scripts/sdk-host-call-coverage-baseline.json`, `scripts/skip-ledger.d/hostcalls-legs.tsv`,
  `scripts/skip-baseline.txt`.
- **Not:** `tests/hostcalls/cases/`, `tests/csharp/`, other SDKs' rows, `engine/`, the design document.

## Coupling

- **cleat-4193-s6b-csharp-migrate-a-d-i, cleat-4193-s6c-csharp-migrate-e-h: TIGHT.** Both consume this child's leg, op table and
  inventory, and run after it (DAG edges).
- **Parallel-wave siblings** (S5 rust/java/ts, `cleat-5164-5165-5166-expressibility`): they share `hostcalls.yml`,
  `conformance_test.go`, `build.go`, `optable.go`, `templates.go`, `inventory.json`, `known-failures.json`, the SDK-iterating
  runner tests and `hostcalls-legs.tsv`. Keep every edit append-only in a C#-only block. The coordinator unions conflicts; do
  not rebase over another PR's files.

## Tests and safety

- **Run locally, as the workflow does:**
  `CLEAT_HOSTCALLS_SDK=csharp CLEAT_REQUIRE_TOOLCHAINS=csharp go test -count=1 -json -timeout 30m ./tests/hostcalls/...`, then
  the go and python legs, then the aggregate command from `hostcalls.yml`.
  - Count test-level **and** package-level fail events, and read skip **names**.
  - Run the guard and runner tests, `go vet` over every touched module, `scripts/check-workflow-guards.py`,
    `scripts/check-required-contexts.py`, `scripts/check-doc-consistency.sh`, and the skip-baseline/ledger checks.
  - Report anything unrun as UNMEASURED, with the reason.
- **Mutations (rule 6), each red for the stated reason, restored, the restore verified by content, then re-run green:**
  - a wrong C# op-table method → the op-table pairing test;
  - a removed `expected_unsupported` entry → undeclared-unsupported red;
  - a broken bracket in the guest → bracket probe red;
  - a removed ledger row → skip budget red;
  - a removed known-failures row → its tuple red.
- **Shared machine:** use `$TMPDIR`, docker names with a `$CLEW_SESSION` suffix, and remove everything you start. Never run
  `go clean -cache`.
- **Done when:**
  - the C# leg is `required`, runs the whole table in the aggregate, and its bracket probe passes;
  - every C# tuple passes, is declared `unsupported`, or is listed with exact departures;
  - C# `wait-for-event` is `listed pending`;
  - all legs and the aggregate pass on the PR.
- **PR:** `Refs #4193` on its own line; `Closes nothing.`; READY. The body has the summary, verification (the aggregate matrix,
  the filed issues, the U6 comparison, the mutation evidence), Deviations, and Not done. Trailers contiguous and last.
