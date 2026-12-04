# Contract: cleat-4514-rem-poll-sites: the poll sites copy the row's caller onto the event, the every-real-store companion guard, and the run-to-run caller (item 6, and the companion guard of item 4)

**Parent:** cleat-4514-caller-remaining

Base is current `develop`. This contract is the reviewed contract `CONTRACT-cleat-4514-caller-poll-sites.md` of the parent decomposition (two review rounds), re-parented here with its consumption rewritten for what has since merged; nothing else changed except the corrections marked CORRECTION. Read `docs/design/attested-actor.md` section 1, rows 1, 2, 4 and 8, and "The caller's representation" in `CONTRACT-cleat-4514-rem-pg-store.md` (binding). Estimate: about 80 minutes (planner's judgement, UNMEASURED).

## Consumes

- From `develop` (merged as #4763/#4764, do not recreate): `EventRecord.Caller string` (in the checksum only when non-empty, a JSON string in the payload, mirrored in compaction for both event types; classified as egress DATA); `engine.Caller` and `Document()`, `engine.CallerRecordingStore`, `UpdateRequestInfo.Caller string`, `SignalDelivery.Caller string`, `SignalReceipt.SignalID`, `ShardedStore` forwarding, and the test helpers `callerRoundTripStore` / `assertCallerRoundTrip`.
- From `cleat-4514-rem-pg-store`, `cleat-4514-rem-mysql-store`, `cleat-4514-rem-mssql-store`: each real store implements `CallerRecordingStore` and its readers return `.Caller`. The companion guard below is red until every real store implements, which is why this child waits for all three.

## What this child delivers

1. **Companion guard (item 4).** `TestEveryRealStoreCanRecordACaller` in a new `engine/caller_every_store_test.go`, mirroring `TestEveryRealStoreCanAbsorbADuplicateSignal` (`engine/signal_idempotency_test.go` about :223). It fails on an empty `registeredBackends` and fails for any real store that does not implement `CallerRecordingStore` (a run-time assertion). Mutant: rename one store's `WithCaller` method in the working tree (not a compile error — no `var _` line exists) → red. Ledger it per dialect.
2. **Poll sites (item 6).** `engine/updater.go:181`, the `update_received` `Record` (READ at `2a5693f1`; re-read at your head), gains `Caller: upd.Caller`, before the handler runs. `engine/signaller.go:138`, in `deliverIfWaiting`, the `signal_received` `Record` gains `Caller: d.Caller`, **before `s.consumeDelivered`** — the row is deleted when consumed, so the event is then the only durable copy. Re-run `grep -n 'EventTypeSignalReceived\|EventTypeUpdateReceived' engine/*.go` at your head and cover every DELIVERY record site: READ at `2a5693f1` the two above are the only ones; `engine/signaller.go:738` is `Op: SignalOpSend`, the SEND side of a run-to-run signal, and gets **no** caller (the merged event-key child pinned that with `eventCallerGoldenSend`); `engine/updater.go:287` is `update_completed`; the other `PollSignal`/`GetPendingUpdateRequests` callers (`signalRecheckFor` :249, `updateRecheckFor` :281, `wait_for_event_interrupt.go`, `an_update_interrupts_a_wait.go`) are reads with no record and need no caller. A delivery site left out is a finding in the PR. On replay the caller comes from the event, never from the row.
3. **Run-to-run `workflow:<sending run id>` (item 6 sub-item, CUT FIRST).** READ `execSession.deliverSignal` (`engine/signaller.go:652`, `s.engine.signalStore.DeliverSignal(...)`). If `signalStore` type-asserts `CallerRecordingStore` and `DeliverSignalReceiptWithCaller(ctx, targetRunID, signalName, payload, "", engine.Caller{Subject: "workflow:" + s.workflowID}.Document())` keeps the same delivery semantics as `DeliverSignal` on every real store (forwarding to a successor, and the error classification below the call: `ErrWorkflowNotFound` and the signal refusals a missing or settled target gives), use it with the plain call as the fallback, and test it. Otherwise put it in "Not done" with what it would cost. Both this contract and the parent's cut order name it first.

## Tests (each falsified; never cut except where marked; prefix `PollCaller`/`pollCaller` plus the fixed name `TestEveryRealStoreCanRecordACaller`; new file `engine/caller_poll_test.go`)

- **Row to event.** On a real store (PostgreSQL locally; the others in CI where a test iterates `registeredBackends`): an update request and a signal written through `CreateUpdateRequestWithCaller` / `DeliverSignalReceiptWithCaller` with a caller, then delivered to a running workflow, each produce an event whose `Caller` equals the string written. Use `{"sub":"x","obo":"y"}` for one of them, so a re-encode anywhere on the path would show. A handler-side read of the history shows it. Mutant: drop `Caller:` at each poll site → red.
- **No caller, no key.** A request written through the plain method produces an event with no `caller` key in its stored payload (assert the raw payload, not only the field), so its checksum is today's. Mutant: at the poll site, substitute a non-empty default (`"null"`) when the row has none → red.
- **Replay reads the event, not the row.** For an update: after the event is recorded and while the row is still pending, edit the row's `caller` by raw SQL, and the replay still hands the guest, and keeps in history, the original caller. For a signal: the row is deleted when consumed (`consumeDelivered`), so assert the replay reproduces the caller with the row gone. Mutant: read the row on replay → red.
- The companion guard above.
- The run-to-run `workflow:<id>` test, only if deliverable 3 is built.

Every database-backed test is ledgered; any that iterate `registeredBackends` are UNMEASURED LOCALLY for MySQL and SQL Server and measured by CI. `check-skip-budget.sh` is fed a whole-package report, never a `-run`-filtered one (see the mssql child's contract for the reason).

## Files

`engine/updater.go`, `engine/signaller.go`, new `engine/caller_every_store_test.go`, new `engine/caller_poll_test.go`, skip-ledger fragments named for this child. NOT any store file (the store children own them; a store fix this child seems to need is a finding in the PR, not a diff), NOT `cmd/cleat-worker/` (the handlers child), NOT any doc or changelog fragment.

## Coupling

- `cleat-4514-rem-pg-store`, `cleat-4514-rem-mysql-store`, `cleat-4514-rem-mssql-store`: TIGHT, edges (consumed; the guard and the row→event tests read their implementations). Disjoint files.
- `cleat-4514-rem-handlers`: TIGHT, edge (the handlers child consumes these poll sites for its end-to-end HTTP test). Disjoint files; it cannot start before this child merges.

## Cut order

Deliverable 3 (run-to-run, to "Not done" with its cost). Never cut the companion guard, the row-to-event test, the no-caller test or the replay test.

## Rules this child inherits

Same binding rules as `CONTRACT-cleat-4514-rem-pg-store.md`'s "Rules this child inherits" section, with: branch `feature/cleat-4514-rem-poll-sites`; `no-changelog: part of #4514; the user-visible change and its fragment land with the handlers child` on its own line; one PostgreSQL container at most, named for this child; no migration (no migration guards); hard limit 180 minutes.
