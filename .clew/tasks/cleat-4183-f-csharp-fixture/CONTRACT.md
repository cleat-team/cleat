# Contract: cleat-4183-f-csharp-fixture: C# pinned to the rule

**Parent:** cleat-4183-ts-defer-suspension-semantics

Base: `develop` with `cleat-4183-a-rule-go-harness` merged. The PR targets `develop`.

## What C# does today, READ from the code (measure it)

`packages/cleat-csharp/src/Runtime/DeferTable.cs` `Drain(bool propagateSuspend)`: the guest drain throws on a suspension (R1 ✓), and the host's `run-deferred` passes `false` and continues (R2 ✓). **Predicted: no SDK change.**

## Deliver

1. **Fixture:** a `defer_suspends_in_drain` entry in the C# conformance app that `tests/csharp`'s `runConformanceEntry` runs (find its source under `tests/csharp/testdata/`). **Not** `engine/testdata/csharp_defer_order`, which is a checked-in spike rather than the SDK.
2. **Test:** `TestCSharpDeferSuspensionRule` in `tests/csharp/defer_suspension_rule_test.go`. It runs the three arms with `runConformanceEntry` (`entryRun{Replay: …, Options: []engine.EngineOption{engine.WithDeferPhase()}}` for H, plus a clock option or shifted timestamps for G2). It copies the want-lists verbatim from `engine/defer_suspension_rule_test.go` and names that file in a comment. The csharp-tier2 job runs all of `./tests/csharp/...` and requires every listed top-level test to pass; confirm with `-list`.
3. If the measurement disagrees with the prediction, fix `DeferTable.cs` or `EntryHost` and add a changelog fragment. Otherwise put `no-changelog: semantics pinned, no behaviour change` in the PR body.
4. Rewrite any comment in `DeferTable.cs` that describes another SDK's drain so it cites ABI.md §2.10c. In `packages/cleat-csharp/README.md`, the defer paragraph (~line 137) gets one sentence linking §2.10c.
5. **Mutation:** flip `propagateSuspend` on each path in turn. Each flip must turn its arm red.

## Files

- the C# conformance app source under `tests/csharp/testdata/` (the new entry)
- `tests/csharp/defer_suspension_rule_test.go` (new)
- `packages/cleat-csharp/src/Runtime/DeferTable.cs` (comments; a fix only if measured), `packages/cleat-csharp/README.md`
- a skip-ledger fragment if needed, and a changelog fragment only on a behaviour change
- **Not:** `ABI.md`, `engine/`, other SDKs

## Coupling

- cleat-4183-a-rule-go-harness: MEDIUM (links §2.10c, copies its want-lists; the edge).
- cleat-4183-b, -c, -d, -e: LOOSE.
- cleat-4183-g-record-measured-conformance: MEDIUM.

## The rule (decided by the parent; do not re-decide it)

**One rule for every SDK. It depends on WHO runs the drain, because only one of the two drains is ever resumed.**

- **R1 — a drain the GUEST runs** (its own entry wrapper, after the workflow body returned or threw, in an ordinary segment) **stops at the first body that suspends.** No later body runs in that segment, none of their calls reaches the host, and the segment returns the suspension. On resume the replay re-registers the table, the suspending body continues past its wait, and the later bodies run after it: in LIFO order, once each.
- **R2 — a drain the HOST runs** (`__cleat_run_deferred` on a core module, WIT `run-deferred` on a component: a defer segment, or after a kill) **continues past a body that suspends.** Every later body runs, and its calls reach the host. The suspending body's own work after its wait is not done in any SDK, because nothing resumes a host drain: `cmd/cleat-worker/setup.go` `finishDeferPhase` finalizes the segment whatever it returns.

Why, read from the code at `6bb0c9b5` (the reasons are written into ABI.md by `cleat-4183-a-rule-go-harness`):
- **R1, stop:** continuing records the later bodies' calls after a pending wait, and the next resume runs them again. `engine/a_pending_child_row_with_a_guest_drain_behind_it_on_a_real_run_test.go` MEASURED that (cleat#4537: ops `[B A]` again on the wake, and the chain broken). Continuing also runs an older body's cleanup while a newer one is still mid-wait, which breaks LIFO.
- **R2, continue:** stopping consumes cleanup that nothing will run, because the table has already been taken (IMPROVEMENT-PLAN 3.81). The host drain runs under the bounded defer budget (`runGuestDefersAfterSuspend`/`AfterKill`, `DefaultWasmtimeDeferBudget`), so continuing spends more of a budget that is already bounded, not an unbounded one.
- Python (`run_deferred(propagate_suspend=…)`) and C# (`DeferTable.Drain(propagateSuspend)`) already implement exactly this split, read from the code.

## The fixture (identical in every SDK)

Entry point `defer_suspends_in_drain` (spelled in the SDK's own convention; the test names the spelling), input `{}`:

1. register defer **OLDER**: call service `cleanup`, operation `older`, payload `{}`;
2. register defer **NEWER**: call `cleanup`/`newer_before`, then a durable **sleep of 60000 ms**, then call `cleanup`/`newer_after`;
3. the body calls `work`/`body`, then returns the string `"done"`.

Each call is checked the SDK's idiomatic way (`?` in Rust, an exception elsewhere), so a suspension unwinds the body that saw it.

**Three arms.** Each uses a fresh recording `ServiceCaller`. "ops" means the operation names that reached it, in order.

| arm | how | expect |
|---|---|---|
| **H** host drain | `WithDeferPhase()`, empty history | no error; suspended; ops == `[newer_before, older]` (`body` refused, `newer_after` never reached) |
| **G1** guest drain, first segment | ordinary `Execute`, empty history | suspended (the sleep); ops == `[body, newer_before]` |
| **G2** guest drain, wake | `Replay` with G1's returned history, and a clock past the sleep (`WithClock(now+1h)`, or shift the recorded timestamps as `TestPythonDeferRegisteredBeforeASleepDoesNotRunAtTheSuspension` does) | not suspended, result `done`; ops == `[newer_after, older]` |

Also assert that G1.ops followed by G2.ops is exactly `[body, newer_before, newer_after, older]`, so each call happens once across the two segments.

**Preconditions are reported, never passed.** If G1 does not suspend, the sleep completed and nothing was measured. That is `t.Fatalf("PRECONDITION FAILED (UNMEASURED): …")`, not a pass. Likewise if H's body call was not refused.

Every test that holds the rule has `DeferSuspensionRule` in its name, so `go test -list 'DeferSuspensionRule' <pkg>` finds it.

## Measure before you change

Run the new test against the **unchanged** SDK first, and keep the output. That red or green run is this SDK's "today", the evidence the parent's acceptance asks for. Put it in the PR body, per arm, as **MEASURED** with the date and the command. If "today" disagrees with the prediction below, the measurement wins: change what the rule needs and say so under Deviations. If the measured behaviour cannot be made to satisfy the rule without an engine change, stop. Report it as a finding rather than changing the engine.

## Rules every child follows (CLAUDE.md, "Rules every PR follows")

- **Mutate every new guard** (rule 6). Per arm: the mutation, the test that went red for the reason stated (not a compile error), the restore verified by content (`diff -q`), then the unmutated run green. A mutation that no arm turns red is reported as a finding.
- **A skip-ledger fragment** (`scripts/skip-ledger.d/`, read its README) for any new test that can skip in a CI job, such as a toolchain that is absent. Confirm with `go test -list` that the CI job's `-run` pattern selects the new test. A test that runs in no job is not a guard.
- **Changelog:** a `changelog.d/4183-<slug>.md` fragment when the SDK's behaviour changes; otherwise `no-changelog: <reason>` in the PR body.
- **PR body:** `Refs #4183` on its own line, plus a line `Closes nothing.`; it does not close the issue (check `closingIssuesReferences` after opening). Sections: the rule (a link to ABI.md §2.10c), MEASURED today per arm, the change, the fixture results per arm after the change, mutations, Deviations (or "none"), Not done. Public wording only (rule 4).
- **Build** with CGO on and `make wasmtime-archive` in the worktree (rule 8). Read fail **and** package-fail counts from `go test -json`, not `ok`. Read skip NAMES.
- **Safety (parent CONTRACT):** the machine is shared. Never `go clean -cache`/`-modcache` or prune. Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read or print a credential. These tests need no database; if one ever does, use ephemeral ports and `docker rm -f -v` on every exit path.
- **Commits** are signed off by hand (this clone has no hooks), and the trailers are contiguous and last. The PR is READY, not a draft, and is merged by the agent once `mergeStateStatus` is `CLEAN` on two consecutive samples.
- **Time:** 180 minutes.

## Out of scope for every child

- D1 / #4182 (defers lost when the guest never polls).
- Any other DIVERGENCES row, and `tiers.yaml`.
- The engine. In particular the `guestDrainIsExempt` exemption (cleat#3429) and its pinned test stay as they are: they serve a guest whose wait returns a value rather than stopping (Python component `await_child`).
- Completing a sleeping body's post-wait work in a host drain. That is the residue of R2 in every SDK, stated in ABI.md and in each PR's Not done.
