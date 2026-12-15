# Contract: cleat-4183-g-record-measured-conformance-2: the measured record, and the cross-SDK result

**Parent:** cleat-4183-ts-defer-suspension-semantics

Redraft of `cleat-4183-g-record-measured-conformance` (blocked at its gate on 2026-12-15; its artifacts, including the BLOCKED report `artifacts/implementation.md` and `artifacts/plan.md`, are in that task's task state). **Contract amendments (coordinator for the contract owner, 2026-12-15):** (a) the test set is nine names, as check 1 states; (b) gating for the two extras is in checks 2-4; (c) Python's error path is MEASURED, per Deliver 1; (d) Java's "before D" wording is corrected per Deliver 1; (e) the C# PR-run fallback is admitted in check 3; and check 4 accepts a dated PR comment where the merged PR body omits its measured baseline.

Base: `develop` with children A to F merged. The PR targets `develop`.

## Gate first: verify all nine guards ran, or stop

**Before writing anything, establish that every one of the nine tests ran.** The nine are:
- `TestGoDeferSuspensionRule`, `TestRustDeferSuspensionRule`, `TestJavaDeferSuspensionRule`, `TestPythonDeferSuspensionRule`, `TestTypeScriptDeferSuspensionRule` and `TestCSharpDeferSuspensionRule`, one per SDK, on the shared fixture;
- `TestJavaDeferSuspensionRuleOnErrorPaths` (`cleat-4183-d-java-host-drain`), Java's generated error handlers;
- `TestPythonDeferSuspensionRuleErrorPath` (`cleat-4183-e-python-fixture`) and `TestRustDeferSuspensionRuleTermination` (`cleat-4183-c-rust-guest-drain`), added after the original contract was written (amendment (a), 2026-12-15).

1. **The set exists.** `go test -list DeferSuspensionRule ./engine/ ./tests/typescript/ ./tests/csharp/` names exactly these nine: the seven above plus the two extras. Diff the set, not the count.
2. **Each is selected by a job.** For each test, `go test -list '<that job's -run pattern>' <pkg>` lists it. Name the job.
3. **Each ran green after its merge.** The test's RUN and PASS are shown in one of two runs:
   - the latest run of that job on a `develop` commit that contains the child's merge;
   - if a path filter kept the job off `develop`, the child's merged PR's final-head run, as recorded in that PR;
   - **for a workflow with no push or merge-queue trigger on `develop`** (C# Tier 2 runs only on `pull_request` and `workflow_dispatch`), the child's merged PR's final-head run is accepted, verified by: the run's head equals the PR's recorded final head, and the tested SHA (the artifact suffix) is a merge commit whose second parent is that head. A `workflow_dispatch` run on `develop` is the primary evidence for C# and needs no amendment (amendment (e)).

   **The evidence is the console or the run's report artifact, as *Accepted CI evidence* below specifies.** The tier-2 TypeScript and C# jobs print only aggregate counts, so for `TestTypeScriptDeferSuspensionRule` and `TestCSharpDeferSuspensionRule` it is the artifact (`typescript-tier2-postgres-report-<sha>`, `csharp-tier2-report-<sha>`). Re-verify it yourself:
   - fetch it by run id (`gh run download <run-id> -n <artifact> -D "$TMPDIR/…"`);
   - decode it with a JSON decoder;
   - show the test's `"Action":"run"` and `"Action":"pass"` records, with no `skip` or `fail` record for the test and no package-level `fail`.

   Do not rely on the child's quotation alone. Quote the run id, job, artifact, head SHA and tested SHA. A `skip`, a missing `run` record, or an artifact that cannot be fetched (expired, or never uploaded) does **not** satisfy this. An unfetchable artifact is `UNMEASURED`, and blocks.
4. **Each has a measured baseline.** Its child's PR body carries a MEASURED baseline per arm, from a run of the unchanged SDK: local, or CI on the test-only first commit. Where the merged PR body omits it, a dated comment on that PR quoting the same measured per-arm values and their source is accepted in its place (amendment (b), 2026-12-15); cite the comment. For a CI baseline taken from an artifact, the PR records the run id and artifact; spot-check one arm's `output` record against it. This covers D's error-path test, and `TestPythonDeferSuspensionRuleErrorPath` (whose *before* ABI.md cites; baseline run 49565999737). `TestRustDeferSuspensionRuleTermination` tests behaviour #5046 introduced (the defer-segment put-back), so it has no *before* and needs no baseline; cite its after-change observation from `[arm=T …]`.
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
   - **The guest column's header keeps its path:** "after the workflow body returned". That is the path the shared fixture measured.
   - **The error-path line stays below the table, not as a cell.** It covers the guest drain after the workflow body THREW.
     - Java's clause becomes MEASURED, from `TestJavaDeferSuspensionRuleOnErrorPaths`, with the corrected "before D" wording (amendment (d), 2026-12-15): before D, on both error entries, the engine reported the first segment as suspended (`err` nil, Reason `cleat_sleep(60000ms)`) with ops `[body newer_before]`; on the wake the remaining defers ran, ops `[newer_after older]`, **and the segment returned the body's error**, because the replayed body throws it again — an error completion, not a clean one. The same held after D. What D changed on this path is the generated wrapper's raw return (the body's error code before, the suspension marker after), pinned by `CleatEntryProcessorTest`, not by the end-to-end test. Cite D's PR and run; every value is taken from the measured baseline evidence (#5045 and its dated comment); if the measured values differ, the measured values replace these.
     - Python's clause becomes MEASURED, from `TestPythonDeferSuspensionRuleErrorPath` (cleat#5048) (amendment (c)).
     - Every other SDK's clause stays READ, with B's and C's PR bodies as the source for TypeScript and Rust. No fixture here measures those.
   - **The O1 line stays below the table, not as a cell.** Python and C# components, an await on a pending child inside a drain: outside the rule; a departure; not pinned. **The wake re-run is MEASURED for Python only** (cleat#4537 runs a Python component). For C# the inclusion is READ (the shared `stopAtPendingChildAwait`), and the wake outcome is **UNMEASURED**.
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
   - the cross-SDK fixture's results: the nine gate rows above, with job, run id, artifact where used, and the RUN/PASS records;
   - **Deviations.** Go, Java, Rust and possibly others changed besides TypeScript, which the parent CONTRACT's Files did not list. ABI.md gained §2.10c.
   - **Not done:**
     - the R2 residue (a host-drain body that the signal unwinds never does its post-wait work, in any SDK);
     - the kill drain is the same export, and was not separately fixture-tested;
     - a defer body that suspends during a continue-as-new drain;
     - **suspension kinds other than a sleep are pinned by no fixture**, and in particular O1: on Python and C# components, an await on a pending child inside a drain is answered with an empty value by the engine (`stopAtPendingChildAwait`). So a guest drain continues past it, and a host-drain body runs past its wait. Its calls are recorded behind the pending await. On a Python component, they ran again on the wake (MEASURED, cleat#4537). On C#, the wake is UNMEASURED. This is a departure from the rule's purpose, left to cleat#4537;
     - **TypeScript: only suspensions routed through `settle()` reject in a host drain.** `groups/updates.ts` and `groups/continuation.ts` return their own never-settling promises, so a host-drain body suspending through one still stalls the drain (from B's PR body);
     - **the guest drain after the body threw is pinned only for Java and Python.** Go, C#, Rust and TypeScript are READ there;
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

G changes no behaviour. Its completion gate is the gate above, and the shared section below applies to it only where it names a rule every child follows.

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
