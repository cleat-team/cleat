serial-after: cleat-4193-s6-csharp-migrate

Fills the C# gaps left by cleat#4183 F (PR #5047) in ABI.md §2.10c's defer-suspension conformance, owner-decided 2026-12-21 for 0.8.0 ("b: try to fix the gap"). Dispatched after `cleat-4193-s6-csharp-migrate` merges (both edit `packages/cleat-csharp/conformance/` and `tests/csharp/`).

## Scope

Measure C# on the §2.10c cells that are READ or UNMEASURED today and fix the C# SDK wherever a measured arm departs from the rule:
- the **guest drain after a THREW body (R1)**: today READ only (PR #5047: "the error handler calls `Drain(propagateSuspend: true)` and returns `Outcome.Suspended()`"); measure the real G1/G2 run and compare with the Java and Python measured shape (G1 stopped after `[body newer_before]` with nil error and reason `cleat_sleep(60000ms)`; wake `[newer_after older]`, returning the replayed body's error — engine/executor.go reports the recorded suspension, not the error, when a guest drain suspends);
- **O1** (a pending-child await inside a drain answered with an empty value): C# inclusion is READ from the shared `stopAtPendingChildAwait`; its wake outcome is UNMEASURED (Python measured in cleat#4537). Measure the C# wake and record it — O1 is an engine departure outside the rule, not a C# defect unless the walk shows C#'s drain diverging from the Python-measured behaviour;
- **O2** (a body that catches its own suspension and calls again): state C#'s in-body latch as MEASURED (a managed/fixture case) or say why it is unchanged;
- at least state, and cover if expressible, one other suspension kind beside the durable sleep the fixture exercises (e.g. `durable-await-signals` or another stop the engine answers a C# component); if no second kind is expressible for C#, say why in the PR body and record it UNMEASURED.

If a measured arm departs from ABI §2.10c (R1 or R2), fix the C# SDK (`packages/cleat-csharp/src/Runtime/`), with managed and real-engine tests; if every arm conforms, the change is measurement plus tests/docs only. Update ABI.md §2.10c's table and prose: turn the C# error-path cell from READ to MEASURED with the run's result and PR cite, the O1 paragraph from "C# inclusion is READ ... wake UNMEASURED" to MEASURED, and keep every other SDK's cell and the "only suspension the fixture exercises" caveat truthful. Update the #4183 G record if the conformance table changes.

## Files

`packages/cleat-csharp/` (`conformance/GroupDefer.cs`, `src/Runtime/DeferTable.cs`, `EntryHost.cs` and managed tests only if a measured arm needs a fix), `tests/csharp/` (the `DeferSuspensionRule` harness test and any new fixture), `ABI.md`, `changelog.d/` only if shipped C# code changes, plus new test files the plan requires (name each in the PR body); any other file the plan proves is required (name it in the PR body). Do not touch the hostcalls conformance tree (S6's C# conformance guest owns it) or another SDK.

## Tests and safety

Run the C# managed suite and the Go `tests/csharp` harness with the C# toolchain the tier-2 workflow provisions (`CLEAT_REQUIRE_TOOLCHAINS=csharp`; report the run UNMEASURED with reason if the toolchain is unavailable), `go vet ./...`, and the repo's tree-scanning guards before the first push. If the C# behaviour changes, the mutation/red-before evidence goes in the PR body (each mutant red for its own reason, restored and verified by content). Never merge on red.

## PR

READY; `Closes nothing.` (`Refs #4183`, `Refs #4193`); body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.
