# Contract: cleat-4183-d-java-host-drain: Java matches the rule, on the host drain and on the wrapper's error paths

**Parent:** cleat-4183-ts-defer-suspension-semantics

Base: `develop` with `cleat-4183-a-rule-go-harness` merged. The PR targets `develop`.

## What Java does today, READ from the code at `6bb0c9b5` (measure it)

`crates/cleat-java/src/main/java/cleat/Defer.java`:

- `runDeferred()` takes the table and rethrows `SuspendSignal` at the first suspending body.
- `runDeferredForHost()` wraps `runDeferred()` and swallows every throwable, returning 0. So the bodies after a suspending one have been taken off the table and never run.

**`runDeferredForHost()` has three callers in the code `CleatEntryProcessor.java` generates, and only one of them is the host:**

| caller | which drain | today |
|---|---|---|
| the `CleatDeferRunner` export (`__cleat_run_deferred`), ~l.592 | **host** (R2) | stops, later bodies lost ✗ |
| the generated wrapper's `catch (cleat.TerminalError e)`, ~l.402 | **guest**, after the body threw (R1) | stops at the suspending body, swallows the suspension, reports the body's error ✗ |
| the generated wrapper's `catch (Exception e)`, ~l.408 | **guest**, after the body threw (R1) | same ✗ |
| the wrapper's success path calls `runDeferred()`, ~l.368 | **guest**, after the body returned (R1) | stops and suspends ✓ |

The two error handlers are guest drains: they run in an ordinary segment, after the body. Today they do stop at the suspending body. But they swallow the suspension and report the error, so the later bodies are lost for good, and the run reports a failure where R1 says it suspends. The comment above them ("a defer that suspends here has no segment left to suspend: the result is already decided") states the reason for that. Under R1 it is wrong: the segment is ordinary, and the wake replays the body, which throws again. Go, Python and C# all return the suspension on this path (READ: Go's `writeRunDeferred` re-panics, Python's `entry.py` ~l.695 returns SUSPENDED, and C#'s `EntryHost.cs` ~l.101 returns `Outcome.Suspended()`).

**The hazard to avoid** (both decomposition reviewers, round 2): pointing `runDeferredForHost()` at a continuing drain and leaving the error handlers calling it. That would make the two guest error paths CONTINUE past a suspending body. Then the engine lets OLDER's calls through (`guestDrainIsExempt`, because the drain began before the suspension) and records them behind the pending sleep. That is the R1 hazard itself. The normal-return fixture would stay green.

## The decision for this child (made here; do not re-decide it)

**Only the host export continues. Both error handlers stop, and return the suspension sentinel.** That is option (b) of the review, chosen because it is what every other SDK's error path does, and because R1 names no exception for a body that threw.

## Deliver

1. **`Defer.java`**: one private `drain(boolean propagateSuspend)`.
   - `runDeferred()` calls `drain(true)`. Its behaviour is unchanged: it stops, and rethrows `SuspendSignal`, at the first suspending body. It is the GUEST drain, used on every wrapper path.
   - `runDeferredForHost()` calls `drain(false)`, which catches `SuspendSignal` **per body** and continues with the next. It still swallows anything else that escapes the drain itself, and returns how many bodies ran. **Its only caller is the `CleatDeferRunner` export.** Say so in its Javadoc.
   - If `HostCalls` latches a suspended state that refuses the later bodies' calls, clear it **at the start of each body**, in the host drain only, never per call (O2 stays unchanged).
   - Rewrite both methods' Javadoc to cite ABI.md §2.10c, with the justification in the past tense.
2. **`CleatEntryProcessor.java`, the two generated error handlers.** Each stops calling `runDeferredForHost()`. Instead it drains with the guest drain, and returns the sentinel if a defer body suspends:
   ```java
   } catch (cleat.TerminalError e) {
       try {
           cleat.Defer.runDeferred();
       } catch (cleat.SuspendSignal s) {
           return cleat.Memory.SUSPEND_SENTINEL;
       }
       // ... error JSON and TERMINAL_ERROR_CODE exactly as today
   } catch (Exception e) {
       try {
           cleat.Defer.runDeferred();
       } catch (cleat.SuspendSignal s) {
           return cleat.Memory.SUSPEND_SENTINEL;
       }
       // ... error JSON and code 1 exactly as today
   }
   ```
   - The nested `try` is required. An exception thrown inside a `catch` clause is not caught by that `try`'s sibling `catch (cleat.SuspendSignal e)`.
   - Rewrite the emitted comment above them ("Drained for the host rather than plainly …") to state R1 for this path and cite ABI.md §2.10c, in the past tense where it justifies the change.
   - The `CleatDeferRunner` export keeps calling `runDeferredForHost()`.
   - Do not change the success path or the `SuspendSignal` handler.
3. **Check every caller.** Run `git grep -n 'runDeferredForHost\|runDeferred()' -- crates/cleat-java engine '*.java'` and name each caller in the PR body as a guest drain (R1) or a host drain (R2). After this change, exactly one caller of `runDeferredForHost()` is in generated code (the export), plus any tests. If another caller turns up, classify it and treat it the same way.
4. **Fixtures**, in the Java guest that `buildJavaWasm` (`engine/java_workflow_e2e_test.go`) builds, next to the existing `defer_order` fixture:
   - `defer_suspends_in_drain`: the shared fixture. It returns `{"result":"done"}` the Java SDK's way.
   - **`defer_suspends_in_drain_after_terminal_error`** and **`defer_suspends_in_drain_after_exception`**: register OLDER and NEWER exactly as the shared fixture does, call `work`/`body`, then throw `new TerminalError("defer-suspension-rule: terminal")` and `new RuntimeException("defer-suspension-rule: exception")` respectively. Neither catches anything.
5. **Tests**, in `engine/java_defer_suspension_rule_e2e_test.go` (new, cgo):
   - **`TestJavaDeferSuspensionRule`**: the shared fixture through `runDeferSuspensionArms`/`assertDeferSuspensionRule`.
   - **`TestJavaDeferSuspensionRuleOnErrorPaths`**: one subtest per error entry (`terminal_error`, `exception`). Each calls `runDeferSuspensionArms` with that entry, logs all three arms (the helper does), and then asserts with this file's own checks, because the shared `assertDeferSuspensionRule` expects G2's `{"result":"done"}`:
     - **H** (the host export; the refused body call raises `SuspendSignal` before the throw, so the error handler is not reached): as the shared table, `err == nil`, suspended, Reason `cleat_sleep(60000ms)`, ops == `deferSuspensionWantH`.
     - **G1** (the error handler's drain): `err == nil`; **suspended**, with Reason `cleat_sleep(60000ms)`; ops == `deferSuspensionWantG1` (`[body, newer_before]`). The failure messages name the path and the rule. "Not suspended, reported the body's error" is today's departure. "ops contain `older`" is the continuing-drain hazard.
     - **G2** (the wake): not suspended; ops == `deferSuspensionWantG2` (`[newer_after, older]`); and the outcome is the body's error, carrying the thrown message. Assert it on whichever field the engine reports a workflow error in (`err`, or the result's error JSON), read off the baseline. Name the field in the PR body.
     - G1's ops followed by G2's ops are exactly `[body, newer_before, newer_after, older]`.
     - **Preconditions, `t.Fatalf("PRECONDITION FAILED (UNMEASURED): …")`:** H's ops contain `body`; G1's ops lack `newer_before` (the drain never reached NEWER); G1's ops contain `newer_after` (the sleep completed, so nothing was measured). "G1 did not suspend" is **not** a precondition here, because it is exactly today's departure. That is why this test has its own checks.
   - `TestJava` is what `e2e-cross-language.yml`'s `E2E_SELECTOR` selects. Show with `-list` against that selector that **both** tests are listed, and meet the completion gate for both in that job.
6. **JVM unit tests**, in `crates/cleat-java/src/test/java/cleat/`:
   - `DeferTest`: add `theHostDrainContinuesPastASuspendingBody`. Register OLDER (it records that it ran) and then NEWER (it throws `SuspendSignal`). `runDeferredForHost()` returns 2 and OLDER ran. Keep `runDeferredLetsASuspendSignalThrough`. Add, or confirm there is, a guest-drain case where OLDER does **not** run after NEWER suspends. `theHostDrainSwallowsASuspendSignal` stays green.
   - `CleatEntryProcessorTest`: `testGeneratedWrapperDrainsDefersButNotOnSuspension` asserts today (~l.351) that the generated source contains `cleat.Defer.runDeferredForHost()`. Change it to pin the new shape:
     - the wrapper class's `TerminalError` and `Exception` handlers call `cleat.Defer.runDeferred()` inside a `try` whose `catch (cleat.SuspendSignal …)` returns `cleat.Memory.SUSPEND_SENTINEL`;
     - the wrapper class contains no `runDeferredForHost`;
     - the generated `CleatDeferRunner` does call it.

     This is a text-level pin, and it supplements the behavioural test rather than replacing it.
   - Name the CI job that runs `crates/cleat-java`'s unit tests, and quote its result for these tests.
7. `changelog.d/4183-java-defer-suspension.md`, covering both behaviour changes:
   - the host drain now runs the defers after a suspending one;
   - a workflow whose body threw, and one of whose defers then suspends, now suspends and reports the error on the wake. Before, it reported the error at once and lost the later defers.

## Mutations (rule 6), one per guard, each red for its stated reason

| mutation | must turn red |
|---|---|
| `runDeferredForHost()` back to stop-at-first (`drain(true)` + swallow) | `TestJavaDeferSuspensionRule` arm H (R2), and `DeferTest.theHostDrainContinuesPastASuspendingBody` |
| the generated error handlers call `runDeferredForHost()` again (the hazard) | `TestJavaDeferSuspensionRuleOnErrorPaths` G1, both subtests: `older` in ops, not suspended |
| the error handlers' inner `catch (SuspendSignal)` falls through to the error report instead of returning the sentinel | `TestJavaDeferSuspensionRuleOnErrorPaths` G1, both subtests: not suspended |
| `runDeferred()` continues (`drain(false)`) | `TestJavaDeferSuspensionRule` G1/G2 (R1) |

Each mutation must keep the tree compiling. Verify each restore by content, then run green. Any mutation that no test turns red is a finding in the PR body.

## Files

- `crates/cleat-java/src/main/java/cleat/Defer.java` (and `HostCalls.java` only if a latch must be cleared)
- `crates/cleat-java/src/main/java/cleat/CleatEntryProcessor.java` (the two generated error handlers and their comment, nothing else)
- `crates/cleat-java/src/test/java/cleat/DeferTest.java`, `crates/cleat-java/src/test/java/cleat/CleatEntryProcessorTest.java`
- the Java fixture source that `buildJavaWasm` compiles: `examples/saga-java-port/` (read at `6bb0c9b5`, `defer_order` lives in `src/main/java/com/cleat/saga/MoneyTransfer.java`), three new entries
- `engine/java_defer_suspension_rule_e2e_test.go` (new)
- `changelog.d/4183-java-defer-suspension.md`, plus a skip-ledger fragment if needed
- a CI workflow file, only under the completion gate's terms
- **Not:** `ABI.md`, `engine/defer_suspension_rule_test.go` (read only; a needed change there is a finding), other SDKs, the engine

## Coupling

- cleat-4183-a-rule-go-harness: MEDIUM (the helper; the edge).
- cleat-4183-b, -c, -e, -f: LOOSE (disjoint files).
- cleat-4183-g-record-measured-conformance: MEDIUM. G gates on both of this child's tests, and writes the Java guest-drain cell and Java's clause in the error-path line from this PR's measurements.

## PR body, beyond the shared sections

- The caller table above, re-derived after the change.
- Per test and per arm: the MEASURED baseline on the unchanged SDK, and the result after the change. For the error-path test, the baseline is predicted to show G1 **not suspended**, reporting the body's error, with ops `[body, newer_before]`. If it shows otherwise, the measurement wins.
- The field the engine reports a workflow error in, as observed in G2.

## The rule (decided by the parent; do not re-decide it)

**One rule for every SDK. It depends on WHO runs the drain, because only one of the two drains is ever resumed.**

### The trigger: what "a body suspends" means

A defer body **suspends**, for this rule, when one of its calls is answered with a suspension **and the SDK's suspension signal ends the body**. The signal can propagate out of the body: Go's `SuspendSentinel` panic, Java's `SuspendSignal`, Python's `SuspendSentinel`, C#'s suspension exception, a Rust body returning `Err(CallError::Suspended)`, or (in a host drain, after `cleat-4183-b-typescript-host-drain`) TypeScript's `SuspendSignal` rejection. Or the body can never resume: TypeScript's never-settling promise in a guest drain. **The trigger is the signal reaching the drain loop, not the host recording a suspension.** The two can differ, and where they do, the case is outside the rule:

- **O1. A wait that the engine answers with a value inside a drain.** On a component guest (Python, C#), an await on a pending child inside a defer segment, or inside the guest's own drain, is answered with an empty value rather than a stop. That is `engine/component_callbacks.go` `stopAtPendingChildAwait` (cleat#3429), read from the code at `6bb0c9b5`. No signal reaches the drain.
  - In a **guest** drain, the later bodies then run, and the engine lets their calls through (`guestDrainIsExempt`, because the drain began before the suspension). They are recorded behind the pending await.
  - **What the wake does with them is MEASURED for Python only.** `engine/a_pending_child_row_with_a_guest_drain_behind_it_on_a_real_run_test.go` runs a **Python** component, and measured them running again on the wake (cleat#4537: ops `[B A]`, the chain broken).
  - **For C#, the wake outcome is UNMEASURED.** That C# is in O1 at all is READ from the code: the engine callback is shared by every component (`stopAtPendingChildAwait`), and C#'s `HostCalls.AwaitChild` (`packages/cleat-csharp/src/Bindings/HostCalls.Children.cs`) passes the host's answer through. No test runs a C# component through this case, and no child of this task adds one. Never write the #4537 result as a C# measurement.
  - In a **host** drain, the awaiting body itself runs on past its wait.
  - This is a **known departure from the rule's purpose**, tracked by cleat#4537 and produced by the engine, not by an SDK's drain loop. It is pinned by no fixture here. No conformance cell marks it ✓, and this task does not change it, because the engine is out of scope.
- **O2. A body that handles its own suspension** (catches the signal, or discards Rust's `Err`). What that body does next is its SDK's existing **in-body** behaviour, and this task leaves it unchanged:
  - an SDK that latches a suspended state refuses the body's later calls (TypeScript's `guarded()`, and any SDK whose measurement shows a latch);
  - an SDK that does not latch lets them through.

  **The rule decides only what the drain does BETWEEN bodies.** The R2 residue below is stated for a body that the signal unwinds.

**The engine enforces neither R1 nor R2.** In a host drain `inDeferDrain` exempts every body's calls. In a guest drain that began before the suspension, `guestDrainIsExempt` does. Conformance is each SDK's own, and the fixture is what holds it.

### R1 and R2

- **R1 — a drain the GUEST runs stops at the first body that suspends.** This is the SDK's own entry wrapper, running after the workflow body returned or threw, in an ordinary segment.
  - **Both paths are R1.** A drain the wrapper runs after the body THREW is a guest drain too: it stops at the suspending body and the segment returns the **suspension**, not the body's error. The error is reported on the wake, when the replayed body throws it again. Read at `6bb0c9b5`, Go, Python and C# do this. Java's generated error handlers did not: they drained through the host's entry, which swallowed the suspension. `cleat-4183-d-java-host-drain` owns that.
  - The fixture's body RETURNS, so it exercises only the first path. A conformance cell says which path it measured.
  - No later body runs in that segment, none of their calls reaches the host, and the segment returns the suspension.
  - On resume, the replay re-registers the table and the suspending body continues past its wait. The later bodies run after it, in LIFO order, once each.
- **R2 — a drain the HOST runs continues past a body that suspends.** This is `__cleat_run_deferred` on a core module, or WIT `run-deferred` on a component: a defer segment, or after a kill.
  - Before each later body, the SDK clears any suspended state the earlier body left, so the later body's calls reach the host. The clear is **per body, never per call**, so O2's in-body behaviour is unchanged.
  - **The R2 residue:** the suspending body's own work after its wait is not done. The signal unwound the body, and nothing resumes a host drain: `cmd/cleat-worker/setup.go` `finishDeferPhase` finalizes the segment whatever it returns.

### Why (read from the code at `6bb0c9b5`)

- **R1, stop.** Continuing does two things:
  - it records the later bodies' calls behind a wait the suspending body has not finished;
  - it runs an older body's cleanup while a newer body is still mid-wait. That breaks LIFO, because a defer releases what the one registered before it acquired.

  What the wake does with those calls depends on the wait. For an await on a child, which records a pending row, cleat#4537's test measured the calls running again, **on a Python component** (C#: UNMEASURED). That test is evidence for the **mechanism**, through O1; it is not a measurement of this fixture. **A sleep records no event**: `DurableSleep` is served by the clock on replay. So #4537 does not predict the sleep case. **The sleep case is measured by arms G1 and G2 against the Rust SDK before its change.** `cleat-4183-c-rust-guest-drain` records that measurement, and `cleat-4183-g-record-measured-conformance` writes it into ABI.md. Until then, ABI.md says UNMEASURED for it.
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

1. **The first commit is the fixture and the test only, with the SDK unchanged.** Run it locally. If the toolchain is not available locally, **push that commit to the PR before the behaviour change** and let CI run it. CI's evidence for that commit is then the baseline: the run id, the job name, and each arm's logged observation line, taken from the console or from the job's report artifact (see **Accepted CI evidence** below). **A local skip is not a baseline, and a behaviour change is not pushed until a baseline exists.** In the PR body, give the baseline per arm as **MEASURED**, with the date and the command or the run id.
2. **If the baseline disagrees with the prediction, the measurement wins.** Change what the rule needs, and say so under Deviations. If the SDK cannot satisfy the rule without an engine change, stop and report it as a finding. Do not change the engine.
3. **Completion gate.** The child is not done until, on the PR's final head, its `…DeferSuspensionRule` test is **RUN and PASS, not SKIP, in a named CI job**. Quote the test's RUN and PASS records (see **Accepted CI evidence**), and show that `go test -list` with that job's `-run` pattern lists the test.
   - If no job selects the test, or a job skips it, the owning child closes the gap in its own PR: a selector, a toolchain step, or a skip-ledger fragment for a job where the skip is environmental while another job runs the test. The workflow file then joins its Files list for that purpose only, and it rebases if a sibling touched the same file.
   - Otherwise it stops and reports BLOCKED. **A child never merges with an unselected or skipped guard recorded as a "finding".**
4. **Accepted CI evidence: the console, or the job's report artifact. Record which.**
   - Some jobs print per-test lines (`=== RUN`, `--- PASS`, `t.Log` output) to the console. **The tier-2 TypeScript and C# jobs do not.** They write `go test -json` to a file and upload it. Their console shows aggregate counts only, and the C# failure summary names only failing tests. So for those jobs, the evidence is the matching run's **report artifact** (read at `6bb0c9b5`):
     - TypeScript: workflow `TypeScript Tier 2` (`.github/workflows/typescript-tier2.yml`), job `TypeScript Tier 2 (Linux x86_64)`, artifact `typescript-tier2-postgres-report-<sha>`.
     - C#: workflow `C# Tier 2` (`.github/workflows/csharp-tier2.yml`), job `C# Tier 2 (Linux x86_64)`, artifact `csharp-tier2-report-<sha>`.
     - Any other job that writes a `-json` report may be evidenced the same way.
   - Fetch it with `gh run download <run-id> -n <artifact-name> -D "$TMPDIR/<dir>"`. Read it with a JSON decoder, never a line grep (`Output` strings contain quotes).
   - **The records that count:**
     - the test's `"Action":"run"` and `"Action":"pass"` records, each carrying its `"Test"` name, with no `"Action":"skip"` or `"Action":"fail"` for that test, and no package-level `"Action":"fail"` (no `"Test"` field) for its package. `go test -json` names a TEST's start `run`; `start` is the PACKAGE's start record, and does not show that a test ran;
     - for a baseline, the `"Action":"output"` records of that test carrying each arm's observation line.
   - **Record in the PR body, for each run used:** the run id, the workflow and job name, the artifact name (or "console"), the PR head SHA, and the SHA the run tested. On a `pull_request` run, `github.sha` (the artifact name's suffix) is the MERGE commit, not the head, so give both, from `gh run view <run-id> --json headSha,event` and the artifact name. Quote the decoded records.
   - That record is what `cleat-4183-g-record-measured-conformance` re-verifies, by run id, without a workflow change. No child changes a workflow to make its evidence printable.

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
