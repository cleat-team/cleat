# Contract: cleat-4183-a-rule-go-harness: the normative rule, the engine harness, and Go

**Parent:** cleat-4183-ts-defer-suspension-semantics

Base: `develop`. The PR targets `develop`.

## Deliver

1. **ABI.md gets a new section, `#### 2.10c A defer body that suspends`.** Place it directly after §2.10a/§2.10b, in the defer section. It states, normatively ("an SDK MUST …"):
   - **The trigger** exactly as defined under *The rule* below: the SDK's suspension signal ending the body, not the host recording a suspension.
   - **R1 and R2**, with the reasons below, including the fuel/budget point and the replay point. For the replay point:
     - cite the cleat#4537 test as evidence for the **mechanism** (an await's pending row with calls recorded behind it), not as a measurement of this fixture;
     - say that the sleep case is UNMEASURED until the Rust measurement lands (G fills it in).
   - **O1 and O2 by name.** O1 is the component await answered with an empty value inside a drain (`stopAtPendingChildAwait`, cleat#3429). It is a **known departure from the rule's purpose**, tracked by cleat#4537. O2 is a body that handles its own suspension: in-body behaviour, outside the rule.
   - **That the engine enforces neither R1 nor R2**, and why (`inDeferDrain`, `guestDrainIsExempt`). Conformance is each SDK's own.
   - **The R2 residue**, stated for a body the signal unwinds: its post-wait work is not done in any SDK (`finishDeferPhase`).
   - **The holding tests, by predicate rather than census:** "each SDK's conformance is held by a test whose name contains `DeferSuspensionRule`; `go test -list DeferSuspensionRule ./engine/ ./tests/typescript/ ./tests/csharp/`".
   - **Which SDKs matched when the rule was written**, in the past tense, labelled READ from the code at `6bb0c9b5`. Write it as a table whose heading says **"for a suspension by a durable sleep, the only suspension the fixture exercises"**, six SDKs by two drains (the prediction is below). Under the table, add **one line, not a ✓ cell**: "Python and C# components, an await on a pending child inside a drain: outside the rule (O1); later bodies' calls recorded behind the pending await (measured, cleat#4537); departure, not pinned." `cleat-4183-g-record-measured-conformance` later replaces the READ labels with the children's measurements, so write the table and that line as one block that G can rewrite in place.
   - **The existing ABI.md text, reconciled.** The cleat#4285 paragraph (ABI.md ~line 67, "A defer drain is exempt …") states an engine **permission**. Add one sentence there saying the exemption does not license an SDK to continue a guest drain past a body that suspends, linking §2.10c, and naming O1 as the case the exemption exists for. Fix §2.10a wherever it now contradicts the rule. Change nothing else.
2. **The engine harness, `engine/defer_suspension_rule_test.go`** (build tag `cgo`, package `engine`). The Rust, Java and Python children call it:
   ```go
   type deferSuspensionArm struct {
       Name      string        // "H", "G1", "G2"
       Err       error
       Suspended *SuspendResult // nil if not suspended
       Result    any           // the entry's result decoded with json.Unmarshal; nil if none
       RawResult string
       Ops       []string
       History   []EventRecord
   }
   // runDeferSuspensionArms runs arms H, G1 and G2 of the fixture on wasmBytes through a wasmtime backend registered
   // for langs, and logs every arm's full observation (preconditions in brackets) before returning.
   func runDeferSuspensionArms(t *testing.T, wasmBytes []byte, langs []string, entry string, input []byte) (h, g1, g2 deferSuspensionArm)
   // assertDeferSuspensionRule checks all three arms with t.Errorf, naming the SDK, the arm and the rule (R1 or R2)
   // on each departure. It checks err, the suspension and its Reason, the decoded result and ops. The two
   // preconditions in "The fixture" are t.Fatalf UNMEASURED.
   func assertDeferSuspensionRule(t *testing.T, sdk string, h, g1, g2 deferSuspensionArm)
   ```
   The want-lists are package-level vars, so every child reads the same lists:
   - `deferSuspensionWantH`, `deferSuspensionWantG1` and `deferSuspensionWantG2` (`[]string`);
   - `deferSuspensionWantReason = "cleat_sleep(60000ms)"`;
   - `deferSuspensionWantResult = map[string]any{"result": "done"}`, compared with `reflect.DeepEqual` after decoding.

   The harness uses `mockCaller` and `operationsCalled`, which are already in the package. **Confirm the Reason by observation first:** run arm H on the unchanged Go SDK and read `SuspendResult.Reason`. If the observed text differs from the prediction, the observation is what goes in the var, and the PR says so.
3. **The Go fixture and test.**
   - Add `DeferSuspendsInDrain` to a Go test guest. Prefer `testdata/deferfunc/workflow.go`, if it builds the way `engine/defer_segment_test.go` builds its Go guests; otherwise use a sibling `testdata/` guest, and say why.
   - It returns `{"result":"done"}` the Go SDK's way.
   - Add `TestGoDeferSuspensionRule` in the same file as the harness, through the helper.
   - Name the CI job that runs it (the engine job), and quote that job's `=== RUN`/`--- PASS` lines.
4. **The Go SDK change, predicted (MEASURE FIRST).** Read from `wasm/exports.go`:
   - The guest drain re-panics `cleat.SuspendSentinel`, so it already stops (R1 ✓).
   - In the host drain, `_cleatRunDeferred` takes the table and re-panics at the first suspending body, and `__cleat_run_deferred` swallows the panic. So the later bodies are lost (R2 ✗).

   The predicted change is `_cleatRunDeferred(propagateSuspend bool)`:
   - `writeRunDeferred` (the guest wrapper) passes `true`.
   - `__cleat_run_deferred` passes `false`. It recovers the sentinel per body and moves on.
   - If the Go SDK latches a guest-side "suspended" state that refuses later calls, clear it **at the start of each body** in the host drain only, never per call (O2 stays unchanged).

   Update the generated-code tests in `wasm/` that pin the emitted text. Rewrite the comments in `wasm/exports.go` that state the old behaviour (one is about the sentinel that "must reach the entry point wrapper"). Write the justification in the past tense.
5. `changelog.d/4183-go-host-drain-continues.md`.

## Prediction for ABI.md's READ table (`6bb0c9b5`), suspension by a sleep

| SDK | guest drain (R1: stop) | host drain (R2: continue) |
|---|---|---|
| Go | stops ✓ | stops, later bodies lost ✗ |
| Java | stops ✓ | stops, later bodies lost ✗ |
| TypeScript | stops ✓ | stops ✗ (`await` of a never-settling promise, and `guarded()` refuses) |
| Rust | continues ✗ | continues ✓ |
| Python | stops ✓ | continues ✓ |
| C# | stops ✓ | continues ✓ |

Below the table: the O1 line from Deliver 1 (Python and C# components, an await inside a drain: outside the rule, a departure, cleat#4537).

## Files

- `ABI.md` (§2.10c new, the sentence added to the cleat#4285 paragraph, and §2.10a where it contradicts the rule)
- `engine/defer_suspension_rule_test.go` (new)
- `wasm/exports.go`, and the `wasm/` tests that pin its emitted text
- the Go test guest named in Deliver 3 (`testdata/deferfunc/` or a new `testdata/<dir>/`)
- `changelog.d/4183-go-host-drain-continues.md`, plus `scripts/skip-ledger.d/<new fragment>` if needed
- a CI workflow file, only under the completion gate's terms
- **Not:** any other SDK, `packages/cleat-ts/DIVERGENCES.md`, the engine's non-test code

## Coupling

- cleat-4183-b-typescript-host-drain: MEDIUM. B links to §2.10c and copies the want-lists. Serialised by the edge.
- cleat-4183-c-rust-guest-drain, cleat-4183-d-java-host-drain, cleat-4183-e-python-fixture: MEDIUM. They call the helper. Serialised by the edges.
- cleat-4183-f-csharp-fixture: MEDIUM. F links to §2.10c and copies the want-lists.
- cleat-4183-g-record-measured-conformance: TIGHT. G rewrites the READ block in ABI.md. Serialised by the edge.

## Acceptance

- `go test ./engine/ -run 'DeferSuspensionRule' -count=1 -v` shows `TestGoDeferSuspensionRule` RUN and PASS.
  - Before the Go change, it failed on arm H only. The logged observations of all three arms are shown for both runs.
  - The helper's own known-positive is the unchanged Go SDK failing arm H. Show that output in the PR body: it is the proof the harness can fail.
- `go test ./wasm/ -count=1` is green.
- `go test -list DeferSuspensionRule ./engine/` lists the test.
- The completion gate below is met.
- The engine package suite has no new test failure and no package failure.

## The rule (decided by the parent; do not re-decide it)

**One rule for every SDK. It depends on WHO runs the drain, because only one of the two drains is ever resumed.**

### The trigger: what "a body suspends" means

A defer body **suspends**, for this rule, when one of its calls is answered with a suspension **and the SDK's suspension signal ends the body**. The signal can propagate out of the body: Go's `SuspendSentinel` panic, Java's `SuspendSignal`, Python's `SuspendSentinel`, C#'s suspension exception, a Rust body returning `Err(CallError::Suspended)`, or (in a host drain, after `cleat-4183-b-typescript-host-drain`) TypeScript's `SuspendSignal` rejection. Or the body can never resume: TypeScript's never-settling promise in a guest drain. **The trigger is the signal reaching the drain loop, not the host recording a suspension.** The two can differ, and where they do, the case is outside the rule:

- **O1. A wait that the engine answers with a value inside a drain.** On a component guest (Python, C#), an await on a pending child inside a defer segment, or inside the guest's own drain, is answered with an empty value rather than a stop. That is `engine/component_callbacks.go` `stopAtPendingChildAwait` (cleat#3429), read from the code at `6bb0c9b5`. No signal reaches the drain.
  - In a **guest** drain, the later bodies then run, and the engine lets their calls through (`guestDrainIsExempt`, because the drain began before the suspension). They are recorded behind the pending await. `engine/a_pending_child_row_with_a_guest_drain_behind_it_on_a_real_run_test.go` measured them running again on the wake (cleat#4537: ops `[B A]`, the chain broken).
  - In a **host** drain, the awaiting body itself runs on past its wait.
  - This is a **known departure from the rule's purpose**, tracked by cleat#4537 and produced by the engine, not by an SDK's drain loop. It is pinned by no fixture here. No conformance cell marks it ✓, and this task does not change it, because the engine is out of scope.
- **O2. A body that handles its own suspension** (catches the signal, or discards Rust's `Err`). What that body does next is its SDK's existing **in-body** behaviour, and this task leaves it unchanged:
  - an SDK that latches a suspended state refuses the body's later calls (TypeScript's `guarded()`, and any SDK whose measurement shows a latch);
  - an SDK that does not latch lets them through.

  **The rule decides only what the drain does BETWEEN bodies.** The R2 residue below is stated for a body that the signal unwinds.

**The engine enforces neither R1 nor R2.** In a host drain `inDeferDrain` exempts every body's calls. In a guest drain that began before the suspension, `guestDrainIsExempt` does. Conformance is each SDK's own, and the fixture is what holds it.

### R1 and R2

- **R1 — a drain the GUEST runs stops at the first body that suspends.** This is the SDK's own entry wrapper, running after the workflow body returned or threw, in an ordinary segment.
  - No later body runs in that segment, none of their calls reaches the host, and the segment returns the suspension.
  - On resume, the replay re-registers the table and the suspending body continues past its wait. The later bodies run after it, in LIFO order, once each.
- **R2 — a drain the HOST runs continues past a body that suspends.** This is `__cleat_run_deferred` on a core module, or WIT `run-deferred` on a component: a defer segment, or after a kill.
  - Before each later body, the SDK clears any suspended state the earlier body left, so the later body's calls reach the host. The clear is **per body, never per call**, so O2's in-body behaviour is unchanged.
  - **The R2 residue:** the suspending body's own work after its wait is not done. The signal unwound the body, and nothing resumes a host drain: `cmd/cleat-worker/setup.go` `finishDeferPhase` finalizes the segment whatever it returns.

### Why (read from the code at `6bb0c9b5`)

- **R1, stop.** Continuing does two things:
  - it records the later bodies' calls behind a wait the suspending body has not finished;
  - it runs an older body's cleanup while a newer body is still mid-wait. That breaks LIFO, because a defer releases what the one registered before it acquired.

  What the wake does with those calls depends on the wait. For an await on a child, which records a pending row, cleat#4537's test measured the calls running again. That test is evidence for the **mechanism**, through O1; it is not a measurement of this fixture. **A sleep records no event**: `DurableSleep` is served by the clock on replay. So #4537 does not predict the sleep case. **The sleep case is measured by arms G1 and G2 against the Rust SDK before its change.** `cleat-4183-c-rust-guest-drain` records that measurement, and `cleat-4183-g-record-measured-conformance` writes it into ABI.md. Until then, ABI.md says UNMEASURED for it.
- **R2, continue.** Stopping consumes cleanup that nothing will run, because the table has already been taken (IMPROVEMENT-PLAN 3.81). The drain runs under the bounded defer budget (`runGuestDefersAfterSuspend` and `AfterKill`, `DefaultWasmtimeDeferBudget`). So continuing spends more of a budget that is already bounded, not an unbounded one.
- **Python and C# already implement this split, read from the code:** `run_deferred(propagate_suspend=…)` in Python and `DeferTable.Drain(propagateSuspend)` in C#.

## The fixture (identical in every SDK)

Entry point `defer_suspends_in_drain`, spelled in the SDK's own convention (the test names the spelling). Input `{}`.

1. Register defer **OLDER**: call service `cleanup`, operation `older`, payload `{}`.
2. Register defer **NEWER**: call `cleanup`/`newer_before`, then a durable **sleep of 60000 ms**, then call `cleanup`/`newer_after`.
3. The body calls `work`/`body`, then returns the **JSON object `{"result":"done"}`**, in the SDK's idiomatic way. That is either a value the SDK encodes, or a string containing that JSON where the SDK's entry returns text (ABI.md's result contract: "a string containing a JSON-encoded object").

Each call is checked in the SDK's idiomatic way (`?` in Rust, `await` in TypeScript, an exception elsewhere), so a suspension unwinds the body that saw it. **No fixture body catches anything.** O2 is not exercised.

**Three arms.** Each uses a fresh recording `ServiceCaller`. "ops" means the operation names that reached it, in order. "Reason" is the returned `SuspendResult.Reason`. "result" is the entry's result **decoded as JSON and compared as an object, never as bytes**.

| arm | how | expect |
|---|---|---|
| **H** host drain | `WithDeferPhase()`, empty history | `err == nil`; suspended, with Reason `cleat_sleep(60000ms)`; ops == `[newer_before, older]` |
| **G1** guest drain, first segment | ordinary `Execute`, empty history | `err == nil`; suspended, with Reason `cleat_sleep(60000ms)`; ops == `[body, newer_before]` |
| **G2** guest drain, wake | `Replay` with G1's returned history, and a clock past the sleep (`WithClock` one hour on, or shifted recorded timestamps as `TestPythonDeferRegisteredBeforeASleepDoesNotRunAtTheSuspension` does) | `err == nil`; not suspended; decoded result == `{"result":"done"}`; ops == `[newer_after, older]` |

Also assert that G1's ops followed by G2's ops are exactly `[body, newer_before, newer_after, older]`, so each call happens once across the two segments.

**Why the Reason is asserted.** In arm H the body's own call `work/body` is refused first (the defer phase's `stopBeforeNewWork`), so the execution is already suspended before the drain starts. "Suspended" alone therefore cannot show that NEWER reached its sleep. `DurableSleep` replaces the earlier suspension: `suspendFor` assigns `SuspendError{Reason: "cleat_sleep(60000ms)"}` (`engine/park.go`, `engine/durablecalls.go`, read at `6bb0c9b5`). So the sleep's Reason is the discriminator. If the engine reports it in another field, assert on the field that names the sleep, show the observed value, and say which field in the PR body.

**Observe all three arms, then assert.** The harness runs all three arms and logs each one's full observation before asserting anything. Preconditions go in brackets, for example `[arm=H defer_phase=yes history=0] err=<nil> suspended=true reason=… result=… ops=[…]`. Each departure is then reported with `t.Errorf`, naming the SDK, the arm and the rule (R1 or R2). One red run therefore shows all three arms.

**Preconditions are reported, never passed.** Each of these is `t.Fatalf("PRECONDITION FAILED (UNMEASURED): …")`, not a pass:
- G1 did not suspend (the sleep completed, so nothing was measured);
- H's ops contain `body` (the body's call was not refused).

A build failure is not a measurement either.

**The want-lists have one definition.** They are the package-level vars `deferSuspensionWantH`, `deferSuspensionWantG1`, `deferSuspensionWantG2` and `deferSuspensionWantResult`, in `engine/defer_suspension_rule_test.go`. A package that cannot import them (`tests/typescript`, `tests/csharp`) copies them verbatim, with a comment `// keep in sync: engine/defer_suspension_rule_test.go deferSuspensionWant*`. `cleat-4183-g-record-measured-conformance` diffs the copies against the original by content.

Every test that holds the rule has `DeferSuspensionRule` in its name, so `go test -list 'DeferSuspensionRule' <pkg>` finds it.

## Measure before you change: a completion gate, not advice

1. **The first commit is the fixture and the test only, with the SDK unchanged.** Run it locally. If the toolchain is not available locally, **push that commit to the PR before the behaviour change** and let CI run it. CI's log for that commit is then the baseline: the run id, the job name, and each arm's logged observation line. **A local skip is not a baseline, and a behaviour change is not pushed until a baseline exists.** In the PR body, give the baseline per arm as **MEASURED**, with the date and the command or the run id.
2. **If the baseline disagrees with the prediction, the measurement wins.** Change what the rule needs, and say so under Deviations. If the SDK cannot satisfy the rule without an engine change, stop and report it as a finding. Do not change the engine.
3. **Completion gate.** The child is not done until, on the PR's final head, its `…DeferSuspensionRule` test is **RUN and PASS, not SKIP, in a named CI job**. Quote the `=== RUN` and `--- PASS` lines from that job's log, and show that `go test -list` with that job's `-run` pattern lists the test.
   - If no job selects the test, or a job skips it, the owning child closes the gap in its own PR: a selector, a toolchain step, or a skip-ledger fragment for a job where the skip is environmental while another job runs the test. The workflow file then joins its Files list for that purpose only, and it rebases if a sibling touched the same file.
   - Otherwise it stops and reports BLOCKED. **A child never merges with an unselected or skipped guard recorded as a "finding".**

## Rules every child follows (CLAUDE.md, "Rules every PR follows")

- **Mutate every new guard** (rule 6). Per arm, give:
  - the mutation;
  - the test that went red, for the reason stated (not a compile error);
  - the restore, verified by content (`diff -q`);
  - the unmutated run, green.

  A mutation that no arm turns red is reported as a finding.
- **A skip-ledger fragment** (`scripts/skip-ledger.d/`; read its README) for any new test that can skip in a CI job.
- **Changelog:** a `changelog.d/4183-<slug>.md` fragment when the SDK's behaviour changes. Otherwise, `no-changelog: <reason>` in the PR body.
- **PR body:**
  - `Refs #4183` on its own line, plus a line `Closes nothing.` The PR does not close the issue; check `closingIssuesReferences` after opening.
  - Sections: the rule (a link to ABI.md §2.10c), MEASURED today per arm, the change, the fixture results per arm after the change, the CI job and run that ran the test, mutations, Deviations (or "none"), Not done.
  - Public wording only (rule 4).
- **Build** with CGO on, and run `make wasmtime-archive` in the worktree (rule 8). Read the fail **and** package-fail counts from `go test -json`, not `ok`. Read the skip NAMES.
- **Safety (parent CONTRACT):** the machine is shared.
  - Never run `go clean -cache`/`-modcache`, and never prune.
  - Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container.
  - Never read or print a credential.
  - These tests need no database. If one ever does, use ephemeral ports, and `docker rm -f -v` on every exit path.
- **Commits** are signed off by hand (this clone has no hooks), and the trailers are contiguous and last.
- **The PR is READY, not a draft.** The agent merges it once `mergeStateStatus` is `CLEAN` on two consecutive samples.
- **Time:** 180 minutes.

## Out of scope for every child

- D1 / #4182 (defers lost when the guest never polls).
- Any other DIVERGENCES row, and `tiers.yaml`.
- The engine, including `guestDrainIsExempt` (cleat#3429), `stopAtPendingChildAwait`, and their pinned tests (`TestPythonGuestsOwnDeferDrainSurvivesAPendingChildAwait` and the cleat#4537 test). O1 stays as it is, and is named rather than changed.
- Completing a sleeping body's post-wait work in a host drain (the R2 residue, in every SDK).
- Defining or pinning O2 (a body that handles its own suspension).
