# Contract: cleat-4183-g-record-measured-conformance: the measured record, and the cross-SDK result

**Parent:** cleat-4183-ts-defer-suspension-semantics

Base: `develop` with children A to F merged. The PR targets `develop`.

## Gate first: verify all six guards ran, or stop

**Before writing anything, establish that every one of the six tests ran.** The six are `TestGoDeferSuspensionRule`, `TestRustDeferSuspensionRule`, `TestJavaDeferSuspensionRule`, `TestPythonDeferSuspensionRule`, `TestTypeScriptDeferSuspensionRule` and `TestCSharpDeferSuspensionRule`.

1. **The set exists.** `go test -list DeferSuspensionRule ./engine/ ./tests/typescript/ ./tests/csharp/` names exactly these six. Diff the set, not the count.
2. **Each is selected by a job.** For each test, `go test -list '<that job's -run pattern>' <pkg>` lists it. Name the job.
3. **Each ran green after its merge.** The job's log shows the test's `=== RUN` and `--- PASS` lines in one of two places:
   - the latest run of that job on a `develop` commit that contains the child's merge;
   - if a path filter kept the job off `develop`, the child's merged PR's final-head run, quoted from that PR.

   Quote the run id and the lines. `--- SKIP`, or no `=== RUN` line, does **not** satisfy this.
4. **Each has a measured baseline.** Its child's PR body carries a MEASURED baseline per arm, from a run of the unchanged SDK: local, or CI on the test-only first commit.
5. **The want-lists agree.** Extract `deferSuspensionWantH/G1/G2/Reason/Result` from `engine/defer_suspension_rule_test.go`, `tests/typescript/typescript_defer_suspension_rule_test.go` and `tests/csharp/defer_suspension_rule_test.go`, and compare them **by content**. Use a parse that knows Go composite literals (`go/ast`, or `go run` of a tiny program), not a line grep. Prove the comparison can disagree: change one element in a scratch copy, and show the check reports it.

**If any check fails, G stops.** It reports **BLOCKED**, naming the failing check, the SDK and the owning child (`cleat-4183-b` … `-f`, or `-a` for Go and the harness). It does **not** write a conformance cell for that SDK, and it does not merge a table with a gap recorded as a "finding". Closing the gap is the owning child's work. G's Files are docs only.

Print each check's result with its preconditions, for example `[sdk=Rust job=… run=… listed=yes] RUN+PASS`. A check that could not be established is `UNMEASURED`, and UNMEASURED blocks.

## Deliver (only once the gate passes)

1. **ABI.md §2.10c:** replace the READ-from-the-code block that A wrote with the **MEASURED** one.
   - **Heading.** The table's heading keeps the qualifier: **"for a suspension by a durable sleep, the only suspension the fixture exercises"**.
   - **Cells.** For each of six SDKs and two drains, give:
     - what the SDK did before cleat#4183 (from that child's PR body: its run against the unchanged SDK, with the date);
     - the PR that changed it, or "already conformed".

     Write in the past tense, so the table survives later changes.
   - **The O1 line stays below the table, not as a cell.** Python and C# components, an await on a pending child inside a drain: outside the rule; departure; cleat#4537; not pinned.
   - **Keep** the predicate line (`go test -list DeferSuspensionRule …`), and add no census.
   - **The R1 reason.** Replace A's "UNMEASURED" for the sleep case with what `cleat-4183-c-rust-guest-drain`'s baseline G1/G2 measured on the wake. Cite that PR and its run.
2. **Sweep stale prose.** Grep for prose that still states the old behaviour, and fix what is stale:

   ```
   git grep -n -i "remaining bodies still run\|later bodies' calls\|D2" -- '*.md' '*.rs' '*.py' '*.cs' '*.java' '*.ts' '*.go'
   ```

   **Comments in code files are in scope; code is not.** A stale doc comment or line comment in a `.rs`/`.py`/`.cs`/`.java`/`.ts`/`.go` file is fixed here. A statement, expression or test assertion is not touched, and a defect found in one is a finding in the PR body. Leave IMPROVEMENT-PLAN-CLOSED.md alone; it is history.
3. **The PR body is the parent's acceptance body.** It carries:
   - the rule, including the trigger, O1 and O2;
   - each SDK's measured "today", cited to each child PR;
   - the changes;
   - the cross-SDK fixture's results: the six gate rows above, with job, run id and RUN/PASS lines;
   - **Deviations.** Go, Java, Rust and possibly others changed besides TypeScript, which the parent CONTRACT's Files did not list. ABI.md gained §2.10c.
   - **Not done:**
     - the R2 residue (a host-drain body that the signal unwinds never does its post-wait work, in any SDK);
     - the kill drain is the same export, and was not separately fixture-tested;
     - a defer body that suspends during a continue-as-new drain;
     - **suspension kinds other than a sleep are pinned by no fixture**, and in particular O1: on Python and C# components, an await on a pending child inside a drain is answered with an empty value by the engine (`stopAtPendingChildAwait`). So a guest drain continues past it, and a host-drain body runs past its wait. Its calls are recorded behind the pending await and run again on the wake (cleat#4537). This is a departure from the rule's purpose, left to cleat#4537;
     - O2 (a body that handles its own suspension) is not pinned.
4. `no-changelog: documentation of measurements; the behaviour changes carried their own fragments`.

## Files

- `ABI.md` (§2.10c's conformance block and R1 reason only, plus stale sentences found in Deliver 2)
- **comments** (doc comments and line comments) found stale in Deliver 2, in any file, including code files
- **Not:** code statements, tests, fixtures or CI workflows. A defect found there is a finding in the PR body, and a gate failure is BLOCKED; neither is a fix.

## Coupling

- cleat-4183-a-rule-go-harness: TIGHT. G rewrites A's block in ABI.md; this is the edge.
- cleat-4183-b … -f: MEDIUM. G reads each PR's measurements and gates on each test's CI run; these are the edges.

## The gate replaces the shared "Measure before you change" section for this child

G changes no behaviour. Its completion gate is the six-check gate above, and the shared section below applies to it only where it names a rule every child follows.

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
