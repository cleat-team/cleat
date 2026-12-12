# An update that arrives during `WaitForEvent`: evidence for a choice between two engine designs (cleat#4539, step 2 spike)

**Status (2026-12-02): a spike.** It carries tests, a guest fixture and this record. It changes no engine or SDK source and fixes nothing: cleat#4539 stays open. It does not choose a design. **A maintainer chooses between P and H** (section 6).

Labels: **READ** means read in the code at develop `215e80e2`, except in section 5, where it means read at the prototype's head `b86e70b7` (code that exists only there). **MEASURED** means run, with the command given. **UNMEASURED** means not run, with what would measure it.

## 1. The wake path (item 1, READ)

**An update's arrival wakes a run that is suspended in a slice, on all three dialects. The "bigger defect" case (the run would not even replay) does not apply.**

- PostgreSQL: `CreateUpdateRequest` (`engine/store_promises.go`) inserts the `workflow_update_requests` row, then calls `bumpLeasePromiseSeqAndWake`, which runs `UPDATE workflow_leases SET promise_seq = promise_seq + 1, next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN now() ELSE next_wake_at END`, then `pgNotify`.
- MySQL: `MySQLStore.CreateUpdateRequest` (`engine/mysql_ops.go`) runs the same `CASE` on `workflow_instances` with `NOW(6)`.
- SQL Server: `engine/mssql_signals_promises.go`, the same `CASE` on `workflow_instances` with `SYSUTCDATETIME()`.

So a suspended run is claimable at once and replays. What an update then meets is the issue's cause, shown in section 2.
`engine/an_update_in_one_long_wait_is_handled_on_every_dialect_test.go` already shows that wake end to end for a plain `AwaitSignals`.

The engine half of whether a worker that holds the run resident takes the same wake is **MEASURED** in section 8: a held slice (measured for slice 0; slice 1+ is not shown, the mechanism is slice-independent by reading) is not woken by an update, and the update is handled at the slice's own end. The worker's wake path is **READ** there, not measured: no worker test was run.

## 2. T0: the end-to-end known-positive on develop (item 2, MEASURED)

**Shape.** A real guest (`testdata/updatewaitforevent`) on real wasmtime registers an update handler (`bump`, which counts), then calls `WaitForEvent("claimplug", "claim", …, ["__evt:claim"], 60 s)`. The claim function answers `{"found":false}` until the test sets a flag. No database is used: the update store is `fakeUpdateStore`, the signal store is `awaitWorld`, and a wake is one `Replay` of the history the previous segment wrote (the shape of `an_update_in_one_long_wait_is_handled_on_every_dialect_test.go`, without the store). Why no database: the question is what the engine does with a history, and nothing in it reads a store's own behaviour. The dialects' wake is section 1.

**Time.** A 60 s wait must not take 60 s, and no engine seam serves a test (READ: `eventRecheckMs` and `eventRecheckMaxMs` are consts, `engine/wait_for_event.go`; fresh rows are stamped `time.Now()` in `recordEvent`, `engine/lifecycle.go`; the frontier await's expiry reads `realNowMs()`, `engine/signaller.go`). So the driver keeps a virtual instant `V` per wake. Before each wake it rewrites every recorded row's `TimestampMs` to `A + its virtual instant`, with `A = time.Now() - V`, and builds the engine with `WithWorkflowStartTime(A)`. `TimestampMs` is in no checksum (READ: `eventRecordToPayload`, `engine/store_events.go`, writes none). Inside a segment, virtual time is real time minus `A`. Every segment's own wall time (`eps`) is printed and bounded at 1000 ms. Wake instants are the frontier await's own computed deadline (`virt + TimeoutMs`), never a nominal 6000, 18000 or 42000. The loop's deadline is `virt[update_handler] + 60000`, because it is taken at the loop's first host call, after the `update_handler` row has moved the durable clock (READ: `deadline := s.nowMs + timeoutMs`, `engine/wait_for_event.go`).

**Deviation from the task's wording for row b, recorded.** The task prescribes a shortened schedule through a test seam, or UNMEASURED if none exists. No seam exists and none was added. Row b is measured by waking at each recorded slice's own deadline through the real 6, 12 and 24 s schedule on the virtual clock.

**Results** (MEASURED, 2026-12-02, `go test ./engine/ -run TestKnownLimitCleat4539 -count=1 -v`; virtual milliseconds; the bound is the wait's own 60000; `eps` is each segment's wall time):

| row | update created | wakes between creation and handling | handled | wait returned | latency |
|---|---|---|---|---|---|
| a-event: update at 2000, the event at 4000 | +2000 | 1 (the update's own wake, +0 rows, 0 claims) | +4000 | +4000 | 2000 |
| a-timeout: update at 2000, no event | +2000 | 4 | +60001 | +60001 | 58001 |
| b: update at 50000, after three expired slices | +50000 | 1 | +60001 | +60001 | 10001 |

Max `eps` was 1 ms on every row. **On develop the update waits for the wait to return.** A wake created for the update at +2000 replays the claim and the await, finds nothing for the wait, appends **0 rows**, makes 0 claim calls and suspends again. Each pre-existing wake that does not end the wait appended exactly `[plugin_call, await_signals]`; the fresh segment appended `[update_handler, plugin_call, await_signals]`.

The first-position claim in a-timeout's last wake is `[plugin_call, update_received, update_completed]`: the guest's own dispatch point after the wait is where the update is handled.

**The pin.** `TestKnownLimitCleat4539AnUpdateArrivingDuringWaitForEventIsHandledOnlyWhenTheWaitReturns` asserts, per row, at least one wake in which the update waited, `handledAt == waitReturnedAt`, exactly one `update_received`, and the guest completed with `n = 1` (so it does not pass for a guest that crashed). Its comment says it pins a known limitation of cleat#4539 and tells a fix to delete or invert it. Nothing sleeps; the only bound is the resident backend's 30 s execution fence.

**Not shown here:** a real worker or a real store (UNMEASURED; a worker test with a store would measure them). A held resident run is measured in section 8, on the engine's own resident set and real time. These are numbers on the engine's logic on a virtual clock.

Side note (MEASURED, same run): `WARN poll_update: a pending request this execution already completed is not offered again` is logged by the test's `fakeUpdateStore`, which removes a completed request from its queue without a stored outcome. It does not change a row.

## 3. The hazard in P (item 4, MEASURED)

Command: `go test ./engine/ -run 'TestAGuestsOwnClaimAndAwaitWriteTheRowsTheWaitForEventLoopWrites|TestAnUpdateCreatedWhileAGuestsOwnClaimAndAwaitAreSuspendedIsDeliveredButNotWhileWaitForEventIs' -count=1 -v` (2026-12-02: both `PASS`).

`TestAGuestsOwnClaimAndAwaitWriteTheRowsTheWaitForEventLoopWrites` runs the same guest in two modes, to its first suspension: `WaitForEvent` (default) and `{"mode":"own"}`, which polls at a dispatch point, makes its own `PluginCall(claimplug, claim)` and its own `AwaitSignals` of the loop's first slice (6000 ms).

**The two histories carry the same rows.** Both are `[update_handler, plugin_call, await_signals]`. Compared over every `EventRecord` field with `reflect` (so a field added later is compared too), every field except `TimestampMs` is equal; `TimestampMs` is zeroed on both rows before the diff, as wall clock, so it is excluded rather than measured. The per-row `computeEventChecksum` chain over the two histories (with timestamps zeroed) is identical: `[00b28839e17489dc d869c5c549e91f76 fe62b386e4a04392]` for both. No `EventRecord` field holds the entry's input, so the mode string is not what a comparison could show (READ: `engine/types.go`; `executeWithBackend` records no row of its own).

**Falsified** (MEASURED): changing the guest's own `AwaitSignals` to 7000 ms turns the test red with `a field tells the two shapes apart: [row await_signals #2: TimeoutMs] (chains equal: false)`; the third checksum becomes `ae0ac45cc270e22d`. Restored and verified with `git diff --exit-code`.

**Part 2's falsification (MEASURED, 2026-12-02).** Part 2 pins develop's outcome, so no engine mutant makes it red; the mutant is on the expectation, `{"", false}` to `{"", true}` for the loop shape. Result: `shape waitforevent: delivered=false, want true. appended []`, `--- FAIL`, with the `=== RUN` lines present and no `[build failed]`; the `own` subtest stays green. Restored by content (`diff -q` against a copy), then both tests `ok`. The same assertion going red the other way is the prototype's, which delivers in the loop shape (commit `e5320a0c`, not re-run here).

**What this means for P (derived).** Nothing recorded tells a guest's own `[plugin_call found:false, await_signals]` from the loop's, when the guest uses the loop's first-slice timeout. No recorded field *necessarily* differs: a guest's own pair against another plugin, operation or input would differ in `Service`, `Op` or `Request`, but a guest can reproduce every field, `TimeoutMs` included, and the measured guest does. A hook that crossed "any such pairs" therefore could not tell them apart from the rows alone. P could use a new persisted field or marker to tell them apart (section 7).

**Where a poll sits today** (MEASURED, `TestAnUpdateCreatedWhileAGuestsOwnClaimAndAwaitAreSuspendedIsDeliveredButNotWhileWaitForEventIs`): the same update, created once each shape suspended and woken at +2000. In the `WaitForEvent` shape it is not delivered (0 rows appended). In the own-call shape it is delivered at that wake (`[update_received, update_completed, await_signals]`), because the SDK's `AwaitSignals` dispatch point puts a poll directly in front of the last row, a wait row, and `pollOverWait` fires. Derived consequence: a hook that crossed any pair would, in the own-call shape, take the guest's own claim row before the guest's `PluginCall` replays it. That is a reading of the code, not a run.

## 4. P and H side by side

The designs, as the task describes them.

- **P, engine-only.** Extend the `OverWait` hook so a poll crosses a loop prefix `[plugin_call found:false, await_signals]*` that ends in an unanswered, unexpired `await_signals`, consumes it, and delivers at the frontier, recorded with the existing `UpdateInterruptsWait` marker. The replay arm crosses a variable number of pairs. The carried deadline becomes the loop's deadline and attempt count.
- **H, host-side interruption.** At each wake the host loop checks for a pending update. If there is one it returns an "interrupted: update pending" outcome to the SDK with the deadline and next attempt number. The SDK runs its ordinary `DispatchUpdates()` (a poll at the real frontier) and calls the host again. On replay the host decides from the history and never reads the store for a recorded decision.

*Sections 4.1 to 4.4 below are the side-by-side; section 5 is the prototype's evidence, 5.5 the guards (item 6); section 7 is what P would need (item 7).*

### 4.1 What each design changes

| | P | H |
|---|---|---|
| Where the change is | the engine only (READ, section 7) | a new host import and a new outcome (engine), plus a half in every SDK |
| Guests already built | served (READ-derived, UNMEASURED: P is not built, so no guest was run against it): they link no new import, and the hook would cross their history | they link only `cleat_wait_for_event` and are never handed the outcome (MEASURED, section 5, the old-guest test); an update then waits as today |
| Rows written | the existing marker (`UpdateInterruptsWait`) on the delivery, plus whatever P needs to tell a guest's own pair from the loop's | the existing marker, or an unmarked `update_received` after the claim (check F); no new row type and no new persisted field (MEASURED, section 5) |
| ABI | none | one import `cleat_wait_for_event_resumable` (13 parameters) and one call-error code (9); `ABI.md` gains a section |

### 4.2 What each risks

**P**

- **The two shapes are the same rows (MEASURED, section 3).** A hook that crosses `[plugin_call found:false, await_signals]*` cannot tell the loop's pairs from a guest's own by the recorded fields, when the guest picks the loop's first slice. Where the guest's own pairs sit in front of a poll, the hook would consume a guest's own claim row before the guest's `PluginCall` replays it (derived from section 3's measurement of where polls sit; not run).
- **Replay position accounting (READ).** The replay arm crosses a variable number of pairs, and operator audit rows (cleat#4535) are skipped at consumption, so the arm must count visible rows.
- **A new persisted field, if one is chosen to tell the shapes apart (READ, section 7)**, has an old-worker consequence. UNMEASURED: nothing was run against an old worker.

**H**

- **The handler case (READ-derived; MEASURED by the gate's mutant).** Inside an update handler's own `WaitForEvent`, the open-update gate stops an interruption, so a second update arriving during that wait is handled when that wait returns, as today. Without the gate, the handler's own pending request interrupts its own wait: mutant, `TestCleat4539PrototypeHAHandlersOwnWaitIsNotInterruptedByItsOwnRequest` red with `the handler's own wait was interrupted by its own request`.
- **Two decisions that can disagree (MEASURED).** If check I and `pollOverWait` each read the clock, the slice deadline passing between them leaves the await row unconsumed. Mutant (handoff removed): `delivered=false … history [plugin_call await_signals]`. With the handoff, a stop arriving in that window is ordered after the delivery (READ-derived, not run).
- **An SDK that is handed the outcome and does not poll** would meet the unconsumed await row on its next call. READ-derived for the Go SDK half (it always polls: `cleat/runtime_signals.go`); UNMEASURED for Rust, Java and TypeScript, which are not built.
- **Check F's window (MEASURED).** With F disabled, an update pending at a slice-expiry wake is handled at +60000 (`TestCleat4539PrototypeHAnUpdatePendingAtASliceExpiryWake`), the same as on develop. With F built it is handled at the wake itself (+6000).
- **A guest built with the H SDK on a worker that lacks the import (READ-derived).** The host registers the imports a module asks for (`skipIfNotNeeded`) and registers none it does not know, so such a guest would fail to instantiate. UNMEASURED: no old worker was run.
- **It makes `wait_for_event.go` not composite (MEASURED, section 5.5):** `TestWaitForEventStaysComposite` fails, because the loop now reads the session for a replay decision. The guard's own message says what a fix is: give the call a step spec.

### 4.3 What each costs, in files and guards

**H as built on the prototype (MEASURED, `git diff --stat`):** 13 source files (engine 8: `an_update_interrupts_a_wait.go`, `backend_wasmtime.go`, `callerrors.go`, `imports.go`, `types.go`, `wait_for_event.go`, `wasmtime_hostfuncs_workflow.go`, and the new `wait_for_event_interrupt.go`; `cleat/` 2: `runtime.go`, `runtime_signals.go`; `wasm/` 3: `adapter_metadata.go`, `generator.go`, `usage.go`), plus `ABI.md`. Not built: Rust (`crates/cleat-sdk/src/host_calls.rs`, `updates.rs`; `crates/cleat-js-plugin/src/groups/plugins.rs`, `updates.rs`), Java (`crates/cleat-java/src/main/java/cleat/HostCalls.java`) and TypeScript (`packages/cleat-ts/groups/plugins.ts`) name the call (READ: `grep -rln wait_for_event crates packages`); what each would change is UNMEASURED.

**P (READ, section 7):** `an_update_interrupts_a_wait.go`, `updater.go`, `step_dispatcher.go`, `step_dispatcher_run.go` and `replayer.go`; `store_events.go` and `compaction.go` (both directions) if a field is added. No SDK, ABI or `ABI.md` change.

**Guards H trips as built (MEASURED, section 5.5):** eight tripped. Three were fixed on the prototype with one change each (an `ABI.md` section, one row in `generated_adapter_compiles_test.go`'s table, one entry in `cleattest`'s unwired map). Five were left failing, as findings: `TestWaitForEventStaysComposite`, the three stop-site guards (`TestEveryHostStopSiteIsClassifiedForTheStoppableSet`, `TestTheThreeStopSurfacesAgree`, `TestEverySDKCoversEveryHostStopSite`) and `TestPythonWasmAbiBoundary`.

### 4.4 What is UNMEASURED, for each

- **P:** everything that needs P built. Whether the marker alone can tell a guest's own pair from the loop's (needs a P prototype); what an old worker does with a P-written history (needs a run against an old worker); the counts in section 7 are READ.
- **H:** the Rust, Java and TypeScript halves; a real worker with a real store; the held-resident path; an old worker given a new guest; the defer-segment and stop paths by a test (READ only, section 5.5); the handler case on a real run (measured at session level only).
- **Both:** a real worker and a real store (all numbers are on a virtual clock).

## 5. The prototype's evidence (item 5)

**Branch `feature/cleat-4539-spike-h-prototype`, head `b86e70b7744e77808c56923e64de4f7462db8b5f`.** Not merged, no pull request. The push was accepted. The variant built is **H1 with the frontier check F**, an open-update gate and the one-decision handoff.

**Design as built (READ: `engine/wait_for_event.go`, `engine/wait_for_event_interrupt.go`, `engine/an_update_interrupts_a_wait.go`).**

- A new import `cleat_wait_for_event_resumable` takes `timeout_ms`, `deadline_ms` and `start_attempt`. The old export calls the same loop with `resumable=false`, so a guest that links only the old import is never handed the outcome.
- Check I (inside a slice): the claim answered `found:false`, the await row is the last row and unexpired, no update is open, a request is pending. The loop returns call-error 9 **without consuming** the await row; the SDK's poll then lands on the wait row and `pollOverWait` delivers it, marked. The decision is handed to `pollOverWait` (`s.waitInterrupt`) so the delivery does not read the clock, the stop flag or the store again.
- Check F (at the frontier): a fresh claim answered `found:false` and a request is pending; the loop returns before recording an await, and the SDK's poll is a plain fresh poll.
- Replay keys, read from the history and never the store: F is "the claim is followed by an `update_received`"; I is "the claim is followed by an `await_signals` which is followed by an `update_received` marked `UpdateInterruptsWait`".
- **Deviations, recorded.** (1) The outcome carries the **absolute durable deadline `D`**, not the remaining budget: a remaining value re-added to a later durable clock overshoots by the time between the claim and the resume. (2) It is written as decimal text `D,K` (`K` is the next attempt), not JSON, so the generated guest adapter parses it without a JSON decoder. (3) "Go SDK" was read as `cleat/` plus its generator in `wasm/`.

### 5.1 The same T0, inverted: red on develop, green on the prototype (MEASURED, 2026-12-02)

`TestCleat4539PrototypeHAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake` (file `engine/cleat4539_prototype_h_e2e_test.go`, which uses only the driver of the pin and so compiles on develop).

- **On develop** (the spike branch plus that one file, `go test ./engine/ -run TestCleat4539PrototypeHAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake -count=1 -v`, unfiltered): `a-event`: `handledAtMs=4000, want createdAtMs=2000: the update waited for the wait (cleat#4539)`, then `--- FAIL`. `b`: `handledAtMs=60001, want createdAtMs=50000`. The `=== RUN` lines are present and there is no `[build failed]`.
- **On the prototype**, the same command: `PASS`. `a-event`: created +2000, handled +2000, the update's wake appended `[update_received update_completed plugin_call await_signals]`, the resumed await's `TimeoutMs=4000`, ending at +6001, the interrupted slice's own deadline. `b`: created +50000, handled +50000, the resumed await ends at +60001, the original budget, and the wait returns at +60001.

The develop pin is red on the prototype by design (its update-wake precondition names develop's shape: 0 rows). The prototype removes the pin's test function in its own commit, as the pin's comment tells a fix to do, and keeps the old-guest test for the same expectations.

### 5.2 The deadline test and its mutant (MEASURED)

`TestCleat4539PrototypeHAnInterruptedWaitEndsAtItsOriginalDeadline`: an update at +40000 (slice 2, which ends at +42003) is handled at +40000, and the timeout reaches the guest at +60001, not near +100000. The first resumed await's `TimeoutMs` is 2002.

**Mutant:** in `cleat/runtime_signals.go`, `deadlineMs, attempt = 0*d, k` (the resumed call restarts its budget). The test goes red, **by the driver's precondition**, before the timeout assertion: `the await at row 12 has TimeoutMs 57998, want 17998 (attempt 4, budget 60001 …)`. That is the same fault read at the first await after the restart, and it is why this mutant is not shown red on the assertion the plan named. Restore verified with `git diff --exit-code HEAD -- cleat/runtime_signals.go`, then green.

(An earlier mutant that dropped the argument by deleting the variable did not compile (`declared and not used: d`); it printed `[build failed]` in the test's output and was rewritten to keep the tree compiling.)

### 5.3 The old guest and its mutant (MEASURED)

`TestCleat4539PrototypeHAGuestBuiltBeforeTheOutcomeIsNeverHandedIt`: `engine/testdata/updatewaitforevent_develop.wasm` (4,910,115 bytes, built from develop `215e80e2` plus the spike's fixture, on the prototype branch only) runs on the prototype's host with an update pending. It behaves as on develop: the update's wake appends 0 rows and the update is handled at +4000, with the wait.

**Mutant:** the old export passes `resumable=true`. Red, visibly: `PRECONDITION FAILED: segment 1 at V=2000 … appended [update_received update_completed], 0 claim call(s), 1 promise(s) resolved, done=true`: the old guest was handed the outcome, did not know it, and the run ended. Restore verified by content, then green.

### 5.4 `h-expiry`, the session-level tests and their mutants (MEASURED)

Command, on the prototype branch at `b86e70b7`: `go test ./engine/ -run 'TestCleat4539Prototype' -count=1 -v`. Each mutant below is applied to the one named file or condition, and `-run` selects the one test it names.

- **F built:** an update created at +5900 with no wake of its own is handled at the slice-expiry wake at +6000, which appended `[plugin_call update_received update_completed plugin_call await_signals]` with 2 claim calls. **F disabled (mutant):** `wake +18001 … 0 promise(s) resolved`, `wake +42002 … 0`, `wake +60000 appended [plugin_call update_received update_completed], 1 promise(s) resolved`: handled at +60000, as READ-predicted. Restored by content.
- **`D` and `K`** (`TestCleat4539PrototypeHTheOutcomeCarriesTheSameDeadlineAndAttemptOnReplayAndOnAResumedCall`): the fresh interruption, its replay with the store emptied, and a resumed call with a clock 3000 ms later all report the same `D` and `K` (`K=1`). **Mutant** (ignore the passed deadline): `the resumed call reports D=…638702, want the passed deadline …635702 unchanged`.
- **One decision** (`…TheDeliveryHonoursTheDecisionEvenIfTheSliceExpiresBetweenTheTwo`): the clock moved past the slice's end between check I and the poll, and the poll still delivered. **Mutant** (handoff removed): `delivered=false … the await row is still unconsumed at the step … (history [plugin_call await_signals])`.
- **The open-update gate** (`…AHandlersOwnWaitIsNotInterruptedByItsOwnRequest`): with one request open and still pending, the loop suspends as on develop, history `[plugin_call await_signals]`. **Mutant** (gate dropped): `the handler's own wait was interrupted by its own request`.

Every mutant was applied to the working tree only and restored from the commit; each restore was checked by `git diff --exit-code HEAD -- <file>`, and the unmutated run was shown green after it.

### 5.5 The guards H must pass, on the prototype (item 6)

MEASURED 2026-12-02 on the prototype at `b86e70b7`: `go test ./engine/ -count=1 -json -timeout 40m` with no DSN, then the other trees named below. One line per guard; "passes" means it was in the run and did not fail, and the run's failures are listed in full.

| guard | on H as built |
|---|---|
| `engine/abi_pack_property_test.go` (`TestTheABIProperty…`, `TestThePackExtractParityCheckCanFail`) | passes |
| `engine/callerrors_test.go` (`TestCallErrorConstantsMatchGuestTable`), `cleat/callerror_contract_test.go` | passes. Note what that proves: both compare three named constants (`Unknown`, `Unavailable`, `InvalidRequest`); the new code 9 is in neither table, so neither checks it |
| `engine/java_sdk_stop_bit_parity_test.go`, `engine/rust_sdk_stop_bit_parity_test.go` | pass |
| `engine/an_event_is_stoppable_only_if_a_host_site_can_refuse_it_test.go` (`TestEveryHostStopSiteIsClassifiedForTheStoppableSet`) | **fails**: `host stop site(s) interruptForUpdate, waitForEventLoop are in neither stopSiteEvents nor stopSiteNotStoppable`, and `entries for WaitForEvent name no host stop site any more`. Cause: the loop body, which consults `stopBeforeNewWork`, moved out of the method the table names |
| `engine/stop_correspondence_guard_test.go` (`TestTheThreeStopSurfacesAgree`) | **fails**: `engine method "interruptForUpdate" can answer a guest with the stop sentinel … and is not in stopSurfaces` (and `waitForEventLoop`); `stopSurfaces names "WaitForEvent", which no longer consults stopBeforeNewWork`. Same cause |
| `engine/sdk_stop_site_coverage_test.go` (`TestEverySDKCoversEveryHostStopSite`) | **fails**: `java: the host can refuse interruptForUpdate and this SDK's list does not cover it` (and `waitForEventLoop`), and `java: entry "waitForEventMs" names host site "WaitForEvent", which does not consult stopBeforeNewWork`. Same cause. A fix would add the new method names to the three tables and the Rust, Java and TypeScript lists, which are not built here |
| `engine/a_signal_wait_has_one_site_that_supplies_its_recheck_test.go` | passes |
| `engine/a_wait_for_event_stays_composite_test.go` (`TestWaitForEventStaysComposite`) | **fails**: `wait_for_event.go is no longer composite: uses s.interruptForUpdate … s.waitInterrupt: not something a composite call takes from the session`. Cause: the loop now reads the session for a replay decision. The guard's own text says a replay decision is a step and should have a spec |
| the other `a_wait_for_event_*` guards, `engine/hostabi_runtime_parity_test.go`, `engine/guest_duration_bounds_test.go`, `engine/a_step_spec_declares_the_layout_its_guest_decodes_test.go`, `engine/a_spec_result_matches_the_abi_return_packing_test.go` | pass (the parity test sees the new import registered on both runtimes) |
| `engine` `TestPythonWasmAbiBoundary` | **fails**: `the engine exports 1 host function(s) the Python SDK does not bind … cleat_wait_for_event_resumable`. A fix is a Python binding or a baseline entry with a reason; neither was made |
| `cmd/cleat/` whole (`TestEveryHostCallIsExercisedByTheCompileFixture` and the SDK wiring and fixture tests) | **failed once, then passes**: `testdata/allhostcalls/main.go does not call 1 host method(s): [WaitForEventResumable]`. Fixed with one table row in `generated_adapter_compiles_test.go`; `go test ./cmd/cleat/ -count=1` then `ok` (265.978 s) |
| `cleat/` module whole | **failed once, then passes**: `cleattest does not implement HostCallsOptions.WaitForEventResumable`. Fixed with one entry in the test's map; then `ok` |
| `wasm/` whole | passes (`ok … 87.611s`) |
| `scripts/check-doc-consistency.sh` | **failed once, then passes** (exit 0 after): `engine/imports.go exports host calls ABI.md does not document: cleat_wait_for_event_resumable`. Fixed with an `ABI.md` section 2.60a |

**The whole `engine` package, no DSN (MEASURED):** 12 test failures, 1 package failure (the package's own `FAIL` line, which carries those 12), 0 `build failed`. Seven are `no backend ran, so this test measured nothing`, all needing a database and identical on develop's run of the spike branch: `TestAHeldSignalWaitInARealGuestIsWokenByARealDeliveryAndTheGuestContinuesInPlace`, `TestAHeldSignalWaitIsWokenByARealDeliveryAndTheRecheckDoesNotConsumeIt`, `TestASignalLandingAfterTheLastRecheckIsNotLostWhenTheHoldIsSentBack`, `TestAReReplayedRunReplaysPastItsOperatorRowsOnEveryDialect`, `TestAnUpdateThatArrivesWhileARunIsSuspendedInOneLongWaitIsHandledOnEveryDialect`, `TestAnUpdatePayloadReadsBackTheSameOnEveryDialect`, `TestAnUpdateResultReadsBackTheSameOnEveryDialect`. **The other five are H's guard failures in the table above**: `TestWaitForEventStaysComposite`, `TestEveryHostStopSiteIsClassifiedForTheStoppableSet`, `TestTheThreeStopSurfacesAgree`, `TestEverySDKCoversEveryHostStopSite`, `TestPythonWasmAbiBoundary`. They were left failing on purpose: each is a finding about what H costs, and fixing the stop-site tables would need the three unbuilt SDKs. UNMEASURED: whether keeping the stop check inside the method named `WaitForEvent` would pass the three stop-site guards.


**`refuseIfSuspendedWith` and the defer-segment paths (READ).** `refuseIfSuspendedWith` (`engine/durablecalls.go`) refuses a call made after the run has already suspended. The interruption is returned only when `s.suspendErr == nil`, and it records nothing of its own: the interrupted iteration's claim row is already written, and the outcome is not a suspension. Both checks test `stopBeforeNewWork()` (a defer segment, a stopping worker, an unwritten event) before returning the outcome, and a fresh `WaitForEvent` is refused at its entry in a defer segment, so the loop is not reached. The SDK's poll after the outcome carries the poll's own refusals. **No test of this was built (UNMEASURED); a test with a defer-phase session and a pending request would measure it.**


## 6. Who chooses, and the prototype branch

**A maintainer chooses between P and H.** Nothing in this record states a preference. **A maintainer deletes the branch `feature/cleat-4539-spike-h-prototype` after that choice is made**, so an unmerged branch is not left orphaned. The branch has no pull request and is never merged.

## 7. What P would need (item 7, READ, nothing built)

Beyond what H touches. H already changes `engine/an_update_interrupts_a_wait.go` (section 4.3: the `s.waitInterrupt` handoff into `pollOverWait`), so for that file P adds the multi-pair crossing on top of H's handoff, not a first change. The other files below are not in H's diff:

- `engine/an_update_interrupts_a_wait.go`: `pollOverWait` and `unansweredWaitRow`, which today require the row at the poll's step to be a wait row; P would cross `[plugin_call found:false, await_signals]*`.
- `engine/updater.go` (`pollUpdateStep`, the `ForeignFirst` rule and `Fresh`), `engine/step_dispatcher.go` and `engine/step_dispatcher_run.go` (the OverWait hook consumes one row today; P consumes N).
- `engine/replayer.go` (`consumeReplayRecord`) and `engine/operator_audit_rows.go` (`nextVisible`): the replay arm crosses a variable number of pairs, and operator audit rows (cleat#4535) are skipped when a row is consumed.
- `waitCarry`: it carries one deadline today; P must carry the loop's deadline and attempt count. The attempt count can be derived from the number of pairs crossed if every pair is the loop's, which is the question section 3 leaves open.
- **If a persisted field or marker is added to tell a guest's own pair from the loop's:** `engine/store_events.go` (the marker travels in the event's `payload` JSON column: `update_interrupts_wait` is written at `store_events.go:379` and read at `:904`; no dialect's events file mentions it, and READ finds no migration column for it), `engine/compaction.go` in both directions (`uiw` is mirrored at `:271`, `:743`, `:965`), and the precedent test `TheMarkerIsInTheChecksumOnlyWhenSetAndSurvivesTheStoreAndCompaction`. Whether a payload-borne field needs a migration on any dialect is READ as no; UNMEASURED on all three.
- **The rollback property (READ-derived, UNMEASURED).** An old worker replaying a P-written history meets a marked `update_received` after a `[plugin_call, await_signals]` pair that its loop expects to be followed by `plugin_call`. Its poll crosses only one wait row at the history's last position, so the old worker's loop would diverge. A field the old worker does not know is dropped on read and the checksum chain then differs (the same precedent test). Nothing was run against an old worker.
- **Guards P would touch (READ, UNMEASURED):** none is named by a run. P adds no import and no ABI change, so the ABI and parity guards of section 5.5 (`hostabi_runtime_parity_test.go`, the stop-site tables, `TestPythonWasmAbiBoundary`, `ABI.md`) are untouched. A persisted field would touch the precedent test `TheMarkerIsInTheChecksumOnlyWhenSetAndSurvivesTheStoreAndCompaction`, and the pin of section 2 and `TestAnUpdateDuringAWaitForEventIsNotDeliveredYetBecauseThePollSitsInFrontOfItsClaimRow` go red by design when P works.
- The hazard of section 3.

## 8. Held runs, measured 2026-12-03 (cleat#4747)

**READ in this section means read at develop `f799b384`**; the legend at the top pins `215e80e2` and does not apply here. MEASURED means run, with the command given.

**Command (MEASURED, 2026-12-03):**

    go test ./engine/ -run '^(TestAHeldWaitForEventIsWokenInPlaceByItsEvent|TestKnownLimitCleat4747.*|TestAnUpdatePendingWhenAHeld.*|TestAParkedWaitForEventInTheHeldHarness.*)$' -count=1 -timeout 4m -v

**Harness (`engine/a_held_wait_for_event_meets_an_update_test.go`).** The real guest `testdata/updatewaitforevent` on real wasmtime, a real `ResidentSet` wired as `runSignalGuest` wires it (`RecheckInterval` 50 ms, where the worker's default is the 500 ms `--poll`; the shorter interval only strengthens "the hold did not see the update"; default window, no `HoldAdmitted`/`HoldEnded` gate), real time for the first segment, fake stores, no database, no worker. "Held" is observed, not assumed: `ResidentSet.Len()==1` while the first `Execute` has not returned, and `cleat_resident_parks_total`, `cleat_resident_rechecks_total` and `cleat_resident_refusals_total` (all `kind="signals"`). Only **slice 0** (6000 ms) is held: at the default window of 10 s, slice 1 (12000 ms) is refused with reason `window` (`refusals{window}`=1) and the run suspends. Everything after the first `Execute` is a **parked replay**, and the table says so.

| row | run | measured (ms since the run's start) | intended | result |
|---|---|---|---|---|
| a | **held**, no update, the awaited event delivered | held observed +5, delivered +5, `Execute` returned +52 (slice-0 deadline +6002); `parks{woke}`=1, `rechecks{found}`=1; rows `[... await_signals signal_received plugin_call]`, completed in place | woken in place | INTENDED = MEASURED |
| b | **held**, update placed at +1006 inside slice 0 | slice-0 deadline +6001; handled at +6001 by the held execute, row `[plugin_call update_received update_completed plugin_call await_signals]`, **unmarked** (check F); `parks{deadline}`=1, `parks{woke}`=0; between the add and the next claim the log has 0 reads of the update store and `rechecks{none}` grew after the add (the hold kept looking at the signal store; a signal-store poll after the hold returns is no evidence, since every add before the deadline has one); wait returned +60001 against a budget of +60001; one `update_received` | handled at the wake that follows its arrival (as row d-b, at +2001), by check I | **GAP**: handled at the slice's end, up to one slice (6000 ms at slice 0) late; the wait still ends at its original deadline |
| c | **held**, update placed at +5505, 500 ms before the slice's end | handled at +6001, the same rows, unmarked; wait returned +60001 of +60001 | handled at that expiry, by check F | INTENDED = MEASURED, by the **same mechanism** as b (no wake exists for an update in a held run, so any update placed in a held slice is pending when it expires); b and c differ only in arrival time |
| d-a | **parked** (residency off, `parks_total`=0), event at +2000 with a wake | `[signal_received plugin_call]` at +2000, completed | as part 1 | INTENDED = MEASURED |
| d-b | parked, update at +2000 with a wake | handled at +2001, marked (check I), then the wait ends at +60001 of +60001 | as part 1 | INTENDED = MEASURED |
| d-c | parked, update at +5900 with no wake | handled at the +6000 wake, unmarked (check F); wait ends +60000 of +60000 | as part 2 | INTENDED = MEASURED |

**Why (READ).** `ResidentRun.Wait` admitted only the timer and signal kinds at this read (`engine/resident.go`; since cleat#4301 it also admits a promise wait, which reads the promise store and still not the update store); the hold — `holdForSignal` at this read, renamed `holdForRecheck` in cleat#4301 — runs only `req.Recheck`, which for an await is `signalRecheckFor` (`engine/signaller.go`), a `PollSignal` per awaited name, so the hold never reads the update store. A slice of `WaitForEvent` is one `await_signals`. Check I (`checkIAt`, `engine/wait_for_event_interrupt.go`) is reached only from the step's Peek, which runs on a replayed row, and a held run does not replay; check F (`freshWaitInterrupt`) is the Fresh arm at the loop's next claim, which is where the update was handled.

**Mutants (MEASURED 2026-12-03, working tree only, reverted; after each edit `go test ./engine/ -run '^(TestAHeldWaitForEventIsWokenInPlaceByItsEvent|TestKnownLimitCleat4747.*|TestAnUpdatePendingWhenAHeld.*|TestAParkedWaitForEventInTheHeldHarness.*)$' -count=1 -timeout 2m -v`; the unmutated run of the same command was green after the restores (`ok … 16.3s`, 2026-12-03, at the head after the review-round-2 edit); the command selects all four tests, not one, which deviates from CONTRACT.md's single-test `-run` and is bounded by the 2-minute timeout; no `GOMEMLIMIT` was set, since the harness is one small guest and no run grew).** Residency off in row a: red at once, `the run was never held ... set.Len()==0, parks_total=0`. The update placed one slice later (after the held execute): b and c red on `update_received at row 6 (tail segment, virt +18005)`. Check I off: **b and c stay green** (they do not depend on check I) and d-b goes red. Check F off: b and c go red (`update_received ... (tail segment, virt +60002)`) and d-c goes red (`appended [plugin_call await_signals] ... want [... update_received ...]`).

**The store and worker half is READ, not measured.** The harness has no worker and no store. `CreateUpdateRequest` makes a run claimable through `bumpLeasePromiseSeqAndWake` (`engine/store_promises.go`), which sets `next_wake_at` only `WHEN status IN ('ready', 'suspended')`. A held run's lease is neither: the claim sets `status = 'running'` (`engine/store_lifecycle.go:339`) and the held marker only sets `held_generation` on that lease, fenced on `assigned_to` (`engine/store_held_marker.go`). `pg_notify` reaches the worker's listener, which calls `ResidentSet.Nudge()` (`cmd/cleat-worker/main.go`), and a nudge only triggers the same signal-only recheck. So on a real worker nothing wakes a held run for an update either (READ-derived, UNMEASURED); this section measures that the hold itself returns only at its deadline.

**Nothing differs at this head** from the places read at develop `f799b384`: no cited file changed between that commit and current develop `7e21beed` (checked 2026-12-03 with `git diff --stat f799b384 7e21beed -- <cited files>`).

**Not shown:** holding slice 1 and later (needs a window of at least 12 s); a real worker or store; the Rust, Java and TypeScript halves. No product code changed.

## 9. Not done

- merging any engine or SDK change;
- the P prototype;
- the Rust, Java and TypeScript halves of H;
- the recheck schedule (`eventRecheckMs`, `eventRecheckMaxMs`);
- `Plugins::await_event` and `Plugins::await_webhook`;
- any workaround for the issue;
- cleat#4535 (a different defect on the same replay path, merged).

**Re-run at the review-round-2 head (MEASURED 2026-12-03).** The M-delay mutant (`heldDelayMutant = true`) was re-run on the edited test: b and c red on `update_received at row 6 (tail segment, virt +18004)` / `+18006`. The other three mutants were not re-run after the precondition edit; the edit only adds a `Fatalf` that the mutant paths skip or do not reach (assertion 1b is skipped under `heldDelayMutant`; the engine mutants leave the hold's rechecks untouched).

**Precondition 1b, known-positive (MEASURED 2026-12-03).** Row c placed 10 ms before the slice-0 deadline (working tree only, reverted): 3 of 3 runs stop with `PRECONDITION FAILED: rechecks{none} did not grow after the add (118 before, 118 after; placed +5996ms, slice-0 deadline +6001ms)`, not with an assertion. At the shipped placement (500 ms before) both rows pass.
