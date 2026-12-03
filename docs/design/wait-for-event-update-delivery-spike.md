# An update that arrives during `WaitForEvent`: evidence for a choice between two engine designs (cleat#4539, step 2 spike)

**Status (2026-12-02): a spike.** It carries tests, a guest fixture and this record. It changes no engine or SDK source and fixes nothing: cleat#4539 stays open. It does not choose a design. **A maintainer chooses between P and H** (section 6).

Labels: **READ** means read in the code at develop `215e80e2`. **MEASURED** means run, with the command given. **UNMEASURED** means not run, with what would measure it.

## 1. The wake path (item 1, READ)

**An update's arrival wakes a run that is suspended in a slice, on all three dialects. The "bigger defect" case (the run would not even replay) does not apply.**

- PostgreSQL: `CreateUpdateRequest` (`engine/store_promises.go`) inserts the `workflow_update_requests` row, then calls `bumpLeasePromiseSeqAndWake`, which runs `UPDATE workflow_leases SET promise_seq = promise_seq + 1, next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN now() ELSE next_wake_at END`, then `pgNotify`.
- MySQL: `MySQLStore.CreateUpdateRequest` (`engine/mysql_ops.go`) runs the same `CASE` on `workflow_instances` with `NOW(6)`.
- SQL Server: `engine/mssql_signals_promises.go`, the same `CASE` on `workflow_instances` with `SYSUTCDATETIME()`.

So a suspended run is claimable at once and replays. What an update then meets is the issue's cause, shown in section 2.
`engine/an_update_in_one_long_wait_is_handled_on_every_dialect_test.go` already shows that wake end to end for a plain `AwaitSignals`.

**UNMEASURED:** whether a worker that holds the run resident takes the same wake (`engine/park.go`, `docs/design/resident-suspended-runs.md`). A worker test with a wake source would measure it.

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

**Not shown here:** a real worker, a real store, or a held resident run (UNMEASURED; a worker test with a store would measure them). These are numbers on the engine's logic on a virtual clock.

Side note (MEASURED, same run): `WARN poll_update: a pending request this execution already completed is not offered again` is logged by the test's `fakeUpdateStore`, which removes a completed request from its queue without a stored outcome. It does not change a row.

## 3. The hazard in P (item 4, MEASURED)

`TestAGuestsOwnClaimAndAwaitWriteTheRowsTheWaitForEventLoopWrites` runs the same guest in two modes, to its first suspension: `WaitForEvent` (default) and `{"mode":"own"}`, which polls at a dispatch point, makes its own `PluginCall(claimplug, claim)` and its own `AwaitSignals` of the loop's first slice (6000 ms).

**The two histories carry the same rows.** Both are `[update_handler, plugin_call, await_signals]`. Compared over every `EventRecord` field with `reflect` (so a field added later is compared too), the only field that differs is `TimestampMs`, which is the wall clock. The per-row `computeEventChecksum` chain over the two histories (with timestamps zeroed) is identical: `[00b28839e17489dc d869c5c549e91f76 fe62b386e4a04392]` for both. No `EventRecord` field holds the entry's input, so the mode string is not what a comparison could show (READ: `engine/types.go`; `executeWithBackend` records no row of its own).

**Falsified** (MEASURED): changing the guest's own `AwaitSignals` to 7000 ms turns the test red with `a field tells the two shapes apart: [row await_signals #2: TimeoutMs] (chains equal: false)`; the third checksum becomes `ae0ac45cc270e22d`. Restored and verified with `git diff --exit-code`.

**What this means for P (derived).** Nothing recorded tells a guest's own `[plugin_call found:false, await_signals]` from the loop's, when the guest uses the loop's first-slice timeout. The only field that can differ is `TimeoutMs`, and a guest chooses its own, so it could tell them apart only for a guest that picks a different value. A hook that crossed "any such pairs" therefore could not tell them apart from the rows alone. P could use a new persisted field or marker to tell them apart (section 7).

**Where a poll sits today** (MEASURED, `TestAnUpdateCreatedWhileAGuestsOwnClaimAndAwaitAreSuspendedIsDeliveredButNotWhileWaitForEventIs`): the same update, created once each shape suspended and woken at +2000. In the `WaitForEvent` shape it is not delivered (0 rows appended). In the own-call shape it is delivered at that wake (`[update_received, update_completed, await_signals]`), because the SDK's `AwaitSignals` dispatch point puts a poll directly in front of the last row, a wait row, and `pollOverWait` fires. Derived consequence: a hook that crossed any pair would, in the own-call shape, take the guest's own claim row before the guest's `PluginCall` replays it. That is a reading of the code, not a run.

## 4. P and H side by side

The designs, as the task describes them.

- **P, engine-only.** Extend the `OverWait` hook so a poll crosses a loop prefix `[plugin_call found:false, await_signals]*` that ends in an unanswered, unexpired `await_signals`, consumes it, and delivers at the frontier, recorded with the existing `UpdateInterruptsWait` marker. The replay arm crosses a variable number of pairs. The carried deadline becomes the loop's deadline and attempt count.
- **H, host-side interruption.** At each wake the host loop checks for a pending update. If there is one it returns an "interrupted: update pending" outcome to the SDK with the deadline and next attempt number. The SDK runs its ordinary `DispatchUpdates()` (a poll at the real frontier) and calls the host again. On replay the host decides from the history and never reads the store for a recorded decision.

*Sections 4 (side by side), 5 (the prototype's evidence) and 7 (what P would need) are filled in below as they were measured; a row marked UNMEASURED was not run.*

PENDING-SECTIONS

## 6. Who chooses, and the prototype branch

**A maintainer chooses between P and H.** Nothing in this record states a preference. **A maintainer deletes the branch `feature/cleat-4539-spike-h-prototype` after that choice is made**, so an unmerged branch is not left orphaned. The branch has no pull request and is never merged.

## 8. Not done

- merging any engine or SDK change;
- the P prototype;
- the Rust, Java and TypeScript halves of H;
- the recheck schedule (`eventRecheckMs`, `eventRecheckMaxMs`);
- `Plugins::await_event` and `Plugins::await_webhook`;
- any workaround for the issue;
- cleat#4535 (a different defect on the same replay path, merged).
