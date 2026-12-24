# Design an application on Cleat

For an author building an application on Cleat: the decisions that come before the code, each as a
rule, the reason for it, and a link to the page where the mechanism is documented. This page builds
on [Model a long-lived entity](model-a-long-lived-entity.md) and does not repeat it.

**cleat version:** 0.8.0

The read and write changes listed here are unreleased until the next release. The change feed is
covered in [section 2](#the-change-feed-postgresql-and-off-by-default) (READ: the reference and
operations pages linked there).

Every cost in this page names the test, benchmark or issue it comes from, with the conditions it
was measured under. A cost with no such source is written UNMEASURED and carries no number.
For the claims updated here, READ names code or a document read, MEASURED names a command run
with its output, and UNMEASURED says what would measure it. Measurements cited from another
page are labelled READ here; their original conditions still apply.

## 1. One run per business object, or per step

**Rule.** Use one run per business object whose life people act on over time. The run owns that
object's state machine, its timers and the human actions on it. The application's own tables own
what crosses objects: joins with the application's data, full-text search, reporting, and anything
a run must not hold.

**Why.** A run is the unit that waits, replays and is found by what it published. Putting a whole
population in one run, or the application's reporting in a run, makes the run carry what a table
carries better. See [one run per entity](model-a-long-lived-entity.md#1-one-run-per-entity-and-for-how-long)
and [what stays in your app](model-a-long-lived-entity.md#7-what-stays-in-your-app).

**Per step.** One run per step is for work that has no human-driven life of its own: a batch, a
fan-out. See [child workflows](common-patterns.md#child-workflows) and
[fan-out](common-patterns.md#fan-out-parallel-execution).

**History.** A run that writes many events is continued as new at the worker's `--max-quota-events`,
which defaults to 50,000 events. For a run people act on, that rollover restarts it from its original
input: the claim, the assignee and the seen request ids are lost, and the id your app stored names a
run that is now `done`, so every later update gets a `409`. Design the run to keep its history under
the bound. See
[history, and why this stays one run](model-a-long-lived-entity.md#8-history-and-why-this-stays-one-run).

## 2. Reads

### Lists

**Rule.** Read a list from the list endpoint with the state operators, and ask for each run's
state in the same request with `include=state` or `state_keys`.
`order_by=created_at` is the default and supports cursors for listings without a sealed
state filter. Use `order_by=state.<key>` to order runs by a
published string declared with `--sortable-state-key` on a visible version. Absent values
sort last in either direction. On unsealed deployments, use the previous page's
`X-Next-Cursor` with the same order, filters, and direction. Sharded PostgreSQL
deployments also need explicit ID collations and a validated ID constraint. A worker
sealing locally on a single PostgreSQL store orders the newest configured window and
pages with offsets. Use the window headers to check how much it covered. State
ordering refuses `redact=true`.
[Ordering and shard setup](find-a-run.md#order-by-a-published-state-key).

**Why.** A list item carries the run's input and, with `include=state`, what it published. Without
it, showing a published value for each item is one more call per item (see "Cost in calls" below).

**Where.** [Get each run's state in the same request](find-a-run.md#get-each-runs-state-in-the-same-request),
[order oldest first and page by cursor](find-a-run.md#order-oldest-first-and-page-by-cursor), and
[what it costs, and the index you can add](find-a-run.md#what-it-costs-and-the-index-you-can-add).

### Detail reads and query state

**Rule.** Read one run with `GET /api/workflows/{id}` and its query state with `/query`. To read
state at least as new as a write you have seen, send `min_state_version`; the server answers a
`409` with the detail `state_version_not_reached` (ask again) or `state_version_unreachable` (the run
is settled below that version, so no write can follow).

**The current rule, unreleased.** An update's promise settles only after its handler's query state
is stored (#4546), so a read after a settled promise sees that state. Tests:
`TestAnUpdatesStateIsStoredBeforeItsPromiseSettles` and
`TestAResolvedUpdatePromiseMeansItsStateIsStoredOnARealWorker`. Before #4546 was fixed, query state
could lag the promise; the note in
[Model a long-lived entity, section 3](model-a-long-lived-entity.md#3-each-human-action-is-an-update)
was written then and is not current guidance for that point.

**Where.** [Read state at least as new as one you have seen](find-a-run.md#read-state-at-least-as-new-as-one-you-have-seen).

### Cost in calls

A page of N runs with their state is one call with `include=state`, and N+1 calls without it. That
is arithmetic. Its source is #4541, whose reporter measured that showing two published values for a
page of 50 cost 50 more `GET .../query` calls (the release/v0.6.0 branch, a Python workflow).
Any latency for these reads is UNMEASURED here.

### The change feed (PostgreSQL, and off by default)

**Rule.** Do not make the change feed the only way your application learns that a run changed.
Cleat serves `GET /api/workflows/changes` on PostgreSQL, and only after a database
administrator switches it on; an application author cannot switch it on. On MySQL the read
is merged but the feed must stay off until its sweeper lands, so it answers `409`
(`change_feed_disabled`) there. On SQL Server the read is also merged, but the feed must stay off until its sweeper and retention setter land, so it answers `409`
(`change_feed_disabled`) there too. A sharded worker answers `501`,
and a PostgreSQL deployment with the feed off
answers `409` with the detail `change_feed_disabled` (READ: [the reference page](../reference/change-feed.md#errors), with source measurements in
`TestAShardedWorkerIsRefusedWith501` and `TestADisabledFeedRefusesEveryRead`). The switch is
`SELECT admin.change_feed_enable('<schema>');`, which the table owner, a superuser or `cleat_app`
may call, and `PUBLIC` and tenant roles may not (READ: [switching the feed](../operations/change-feed.md#switching-the-feed), READ: source tests
`TestTheChangeFeedSwitchIsAnOperatorAction`). `cleatctl change-feed` sets retention and resets the
epoch, not the switch (READ: `cmd/cleatctl/changefeed.go`).

**What a consumer may rely on.** Delivery is at least once and, per run, can arrive out of order,
so apply each row by `change_seq` — a per-run counter that moves on every change, a status-only
one included — never by arrival order and never by `state_version` (READ: source tests
`TestTheConsumerRuleOnChangeSeq`; the inversion case is
`TestAnInvertedPairOnOneRunConvergesToTheLaterChange`). A deleted run arrives as a tombstone with
no state and is applied unconditionally; keep its sequence to reject older changes
(READ: the same test). The reference consumer compares `created` rows too, but the ordering
of a `created` row after a tombstone remains UNMEASURED (#4720; a real inverted creation/deletion
test would measure it). Follow [the consumer rule and its caveats](../reference/change-feed.md#the-consumer-rule),
rather than treating the feed as an ordered log. A cursor the feed no longer holds answers `410` with `change_feed_cursor_expired`: take
a fresh `after=latest` cursor **first**, rebuild the projection from the list read (`GET /api/workflows?def_name=…&include=state`), seed each listed run with `change_seq = 0` and its listed `state_version`, then resume
from that cursor (READ: source tests
`TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`; the steps are
[resync](../reference/change-feed.md#resync)). Rows are deleted after the feed's retention, **7
days by default, a proposal that is not derived from any measurement** (READ:
[retention](../operations/change-feed.md#retention); UNMEASURED as a retention choice — measuring
consumer outages and resync cost would assess it). After a database restore an operator must
reset the epoch before consumers resync (READ: [restore caveats](../reference/change-feed.md#the-epoch-and-a-restore));
the safety of resync without that reset is UNMEASURED in the reference page — a restore-and-resync
test would measure it.

**Waiting, and what a wait costs.** With `wait=<ms>` (0 to 30000; absent or 0 reads once, and
`after=latest` never waits) the worker holds the request until there is something to answer or the
bound passes; a value outside the range is a `400` (READ: source tests
`TestABadChangeFeedWaitIs400AndLatestNeverWaits`), and a page with rows is answered as soon as a
change commits (READ: source tests `TestAChangeFeedWaitAnswersAsSoonAsAChangeCommits`). Every poll
is a full feed read (READ: the operations page): on one machine on 2026-12-03, 1.43 % of one core
at one event a second per consumer and 11.98 % at 100 a second. The consumer ran in the
worker's process, so these figures are an upper bound on the worker's serving cost. Its pool was exhausted
at 64 idle waiters (the table and its conditions are [the cap and the poll cost](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost)). Past 256 waiters a worker
answers `429` with `change_feed_waiters_exceeded`, and **256 is a guess as a number** (UNMEASURED:
the policy choice of 256, not its load cost — the same page measures 256 idle waiters;
choosing a cap would require an owner-set resource budget and read-latency target). A long-running transaction anywhere on
the server holds the feed's read back, so a page can be empty with `next` unchanged until it ends
(READ: source tests `TestAFeedReadIsHeldBackByAnOpenTransactionThatHoldsAnXid`). Server-sent
events are a later slice of #4553 and are **not** in this release (READ: the reference page).

**Where (READ).** Because it is optional, a read Cleat cannot serve is still the application's own
table, kept as in [what stays in your app](model-a-long-lived-entity.md#7-what-stays-in-your-app).

## 3. Writes

### Updates versus signals

**Rule.** Use an update when the caller needs an answer, and a signal for a one-way nudge.

**Why.** An update returns a promise the caller can read; a signal does not. Updates are not
idempotent: a retry after a timeout is a second update, so a handler takes a request id and skips
one it has already applied.

**Where.** [Call an update](call-an-update.md),
[updates are not idempotent](call-an-update.md#updates-are-not-idempotent), and
[each human action is an update](model-a-long-lived-entity.md#3-each-human-action-is-an-update).

### Start idempotency: what is compared

**Rule.** Make the start input a pure function of the key and the client's request. Keep fields the
application generates per call (a request id, a timestamp) out of it, derive ids from the run id,
and scope keys by caller.

**Why.** A start with an `Idempotency-Key` compares more than the key. Read from
`IdempotencyInputDigest` and `checkIdempotencyInput` in `engine/idempotency_input_digest.go`:

- The key is held per tenant, and reusing it for another definition is refused with
  `idempotency_key_definition_mismatch` (`TestAKeyReusedForAnotherDefinitionIsRefused`).
- The whole input is compared, as a SHA-256 of the input after it is decoded and encoded again by
  Go's `encoding/json`. Key order and whitespace do not matter; any field the application generates
  per call does. A reuse with a different input is a `409` with the detail
  `idempotency_key_input_mismatch` (`TestAKeyReusedWithADifferentInputIsRefused`).
- Numbers are decoded to floating point before they are encoded again, so `1` and `1.0` compare
  equal, and two integers that differ only beyond 2^53 can too. This is read from the code; no test
  demonstrates it.
- An input that is not valid JSON is compared byte for byte, and a row stored before the digest
  existed is not compared.
- The key is kept for 720 hours (30 days) by default: three tests that need no database assert
  `720*time.Hour`, `TestNewPostgresStoreFactory_Defaults`, `TestMySQLStore_NewStoreDefaults` and
  `TestMSSQLStore_FactoryDefaultTTL`. What happens after expiry is
  `TestAnExpiredIdempotencyKeyStartsANewRun`.

A header that lets the caller choose what is compared is proposed in #4542 (open) and is not part of
Cleat today.

**Where.** [The model page's start](model-a-long-lived-entity.md#1-one-run-per-entity-and-for-how-long).

### Waiting for an update's result

The caller reads the answer from the update's promise, and can hold the read open: `GET /api/workflows/:id/promises/:promiseId?wait=<ms>`. `wait` is **milliseconds**, 0 to 30000; absent
or 0 reads once, and `wait=10s` is a `400` that names the range. The answer comes when the promise
settles, or at the bound with the promise still `pending`: a `200` with `status: pending` is an
answer, not a failure, and carries `X-Run-Status`; a promise of another run, or none, is a `404`
at once and never after the bound (READ: source tests
`TestAWaitAnswersWhenThePromiseSettlesNotAtTheBound`,
`TestAPromiseStillPendingAtTheBoundIsAnswered200Pending` and
`TestAPromiseOfAnotherRunOrNoPromiseIs404AndDoesNotWait`). Past 256 promise waits on a worker the
route answers `429` with `promise_waiters_exceeded`, and a pending promise on a run that has
settled is answered about a second later; **256 and the second are guesses in the PR that added
the route, not measurements**, and so is the cost at N waiters — what would measure it is N
concurrent promise waits against one worker, reading its goroutine and connection counts
(UNMEASURED: #4751 records them as such; `TestThePromiseWaitCapIsItsOwn` and
`TestAPendingPromiseOnASettledRunIsAnsweredAfterTheGrace` measure the behaviour the figures set).
See [get the answer](call-an-update.md#get-the-answer) for the client loop.
The start response carries `created_at` and `status` (#4548), so no second read is needed after a
start, except when the status is `"unknown"` (the worker could not read the run back), which carries
no `created_at`.

## 4. Time

**Rule.** A timer or a deadline is a durable wait with a timeout. For an escalation that can meet a
human action, make one wait for the signal or the deadline, whichever comes first, with the timeout
set to the time left, and have the update handler decide against the current state. Do not loop on
waits short enough for the worker to hold in memory.

**Why.** An update sent to a run suspended in a wait is handled when the run wakes for it, and the
run then goes back to the same wait with its original deadline, so an update does not extend a
timeout (#4511, fixed in 0.6.1). Tests:
`TestAnUpdateThatArrivesWhileARunIsSuspendedInOneLongWaitIsHandledOnEveryDialect` and
`TestTheWaitAfterAnUpdateKeepsTheDeadlineOfTheWaitTheUpdateInterrupted`. The cost of a long wait is
the other half of the trade: the code after the wait sees a decision that an update made only when that
wait ends, so the length of a wait bounds how soon that code acts on it. If the run must act sooner, end the wait with a
signal, or choose a wait length on purpose.

Two cases need their own timing:

1. **A wait the worker holds in memory.** The worker holds a wait that is due within its residency
   window, and residency is on by default. Such a wait is not woken by the update: it handles the update when it ends (READ: the
   measurement below). A held slice of a resumable `WaitForEvent` is the exception; case 2 states it. Measured in
   #4511 (the comment of 2026-11-27, case H2): an 8 s wait was held, an update was sent 2.0 s in,
   and its promise settled at 8.2 s, 6.2 s after it was sent. One run, a Go guest, a real worker with
   default flags, PostgreSQL; held-ness was read from the worker's `cleat_resident_runs` metric. The
   window is set by [`--resident-window-floor`](../reference/worker-config.md#--resident-window-floor)
   and [`--resident-window-cap`](../reference/worker-config.md#--resident-window-cap). The boundary of
   the window was not located in that measurement, so this page gives none.
2. **Python event waits and held resumable `WaitForEvent` slices.** On a worker of this
   release, in a wait the worker does not hold, an update that arrives during a `WaitForEvent` in Go, Rust, Java, TypeScript or Python is handled at
   the wake that follows it, and the wait keeps its deadline. This is engine-measured for Go and
   measured for the Rust, Java, TypeScript and Python SDKs by each one's own test; the tests are named in
   [Call an update](call-an-update.md#known-issues). In Python, `HostCalls.wait_for_event`/
   `wait_for_event_ms` handle one at the wake that follows it, measured through a real component
   (`TestPythonAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`) -- cleat#4539. `Plugins.await_event` remains the Python
   exception: an update that arrives during it is not handled until it returns (read).
   What remains in Go is the held case, and the fix for cleat#4750 (PR #4770) changed it — it inverts the limit #4749
   recorded. A held slice of a resumable `WaitForEvent` is now woken by a pending update like any
   other held signal wait, so an update that arrives during the slice is handled at its arrival,
   within one recheck: within one `--poll` on a dialect without NOTIFY, and on PostgreSQL within
   `NudgeMinInterval` of the arrival, because the update's own NOTIFY nudges the hold (the wiring
   is READ: `CreateUpdateRequest` calls `pgNotify`, `engine/store_promises.go`, and the worker's
   NOTIFY listener calls `ResidentSet.Nudge`). The wait still ends at its original deadline, and
   the update is applied once. An update that arrives after the hold's last recheck and before the
   slice's deadline is handled at that slice's expiry. Both are READ from the source measurement in
   an engine test with a real resident set and a Go guest, for the wait's first slice, with fake
   stores (`TestAnUpdateDuringAHeldWaitForEventSliceIsHandledAtArrival` and
   `TestAnUpdatePlacedAfterTheLastRecheckOfAHeldWaitIsHandledAtTheSliceExpiry`, cleat#4750); a real
   worker and store, a held later slice, and the nudge latency itself are UNMEASURED; a
   real-worker/store run with a later held slice and arrival-to-handler timestamps would measure
   them. A Python guest built with this release's SDK links the resumable import, so the same holds
   for it (READ: `python-sdk/cleat_sdk/host_calls.py` calls `durable_wait_for_event_resumable`, and
   `updateRecheckFor`'s `resumable` gate is in `engine/signaller.go`). Two limits remain. The first
   slice is 6 s at default flags (READ: `eventRecheckMs` in `engine/wait_for_event.go`), so it is
   inside the 10 s window and eligible to be held for every wait, whatever its total timeout;
   residency off, a full memory budget or a worker over `--memory-soft-limit` refuses the hold
   (READ: `--resident-max-runs`, `--resident-memory-percent` and `--memory-soft-limit` in
   `cmd/cleat-worker/config.go`; the refusals are in `engine/resident.go`), and a slice past the
   window is not held. And the arrival handling needs a guest built with the resumable import
   (`cleat_wait_for_event_resumable`): an older Go guest calls `cleat_wait_for_event`, is never
   handed the interruption, and its updates still wait for the slice's end (READ: the resumable
   gate in `engine/wait_for_event.go` and `engine/signaller.go`). The worker holds only Go, Python
   and C# runs (READ: `--resident-max-runs` in `cmd/cleat-worker/config.go`), so a Rust, Java or
   TypeScript run never meets this. The TypeScript SDK has further limits, listed on the same page.

**A held wait no longer takes a concurrency slot.** Before the fix for #4684, a worker whose
`--concurrency` slots were all held runs claimed nothing: on the parent build, 50 runs
held-started and 10 held (settled), and **0 of 1,000 other runs had finished 125 s after the burst
began** (READ: source measurement, #4757's row R0, which reproduces the issue's row A). On the
merged fix at `--concurrency` 10 with the default flags, 50 were held-started and **a median of 17
stayed held** — the memory budget binds: 20 % of a 2 GiB container, charged at 24 MiB for a Go run (the figure before cleat#4426; a Go run is now charged its measured memory, so more of them stay held)
(READ: [`#sizing-a-worker-by-language`](../reference/worker-config.md#sizing-a-worker-by-language)
and [`--resident-memory-budget-mb`](../reference/worker-config.md#--resident-memory-budget-mb)) —
while **1,000 other runs finished in 8.4 s, repeated at 8.0 s**, timed from the start of the
1,000-run burst and including it (READ: source measurement, row R1-A of
`docs/benchmarks/held-runs-and-concurrency.md`; one shared macOS arm64 host, PostgreSQL only, a 2
GiB / 4 CPU container, `--rate-limit` 0, residency on, and a guest that waits 8 s on a signal
nobody sends, one run per row unless the row says otherwise). Whether the model page's own loop of
30 s to 300 s slices is held at the default flags is **UNMEASURED**: #4757 ran an 8 s signal wait,
never that loop, so those rows do not measure that workflow. What the flags say is narrower: a
signal wait is held only if its own timeout is within the window, and at the default flags the
window is the 10 s floor, because `--resident-replay-per-event` defaults to 0 and the window never
grows with a run's history (READ: `--resident-max-runs` and `--resident-replay-per-event` in
`cmd/cleat-worker/config.go`; the `window` calculation in `engine/resident.go`) — so a 30 s slice
is not held when it is claimed. What would measure the loop is that workflow on a worker at
default flags, reading `cleat_resident_runs` and the memory budget the worker logs at start-up.
See the changelog entry for #4684 (a fragment in the changelog directory until release prep) and
[`--concurrency`](../reference/worker-config.md#--concurrency).

**Where.** [The workflow in the model page](model-a-long-lived-entity.md#2-the-workflow), the
[state machine](model-a-long-lived-entity.md#4-the-state-machine-and-when-the-run-ends), the
[0.6.1 notes](../../CHANGELOG.md#061---2026-12-01), and, for testing a timeout,
[testing timeouts with AdvanceTime](test-workflows.md#testing-timeouts-with-advancetime).

## 5. Failure

**Rule.** Retry what is idempotent, and make the rest so. A start with the same key and the same
input is a replay: the response says `idempotent_replay`. An update is not idempotent, so its handler
takes a request id. A durable call follows its retry policy.

**What a replay does.** It re-runs your workflow code and takes each durable call's result from
history instead of running it again, so the code must be deterministic. See
[determinism](../determinism.md) and [retry policies](common-patterns.md#retry-policies).

**An update handler's result must be JSON** (#4611, fixed in 0.6.1). Returning plain text used to
leave the request pending and run the handler again. `TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect`
records, from a run on the 0.6.1 release branch before the fix with PostgreSQL, about 88 handler runs a
second with the caller's promise pending for the whole 400 s. Now an update whose handler returns plain text fails at once: its promise is `rejected`
and the handler is not run again (READ: `TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect`).

**An update to a finished run is answered with a code that says which case it is.** An update sent
to a run that has finished is refused at admission, before the body is read, with `409`, `detail: "workflow_terminal"` and the run's `status` (`done`, `failed`, `terminated`, `dead_lettered`,
`cancelled` or `terminating`) — no handler runs. An update accepted (`202`) before the run
finished, and still pending when it does, is rejected on its promise instead, with an `error_msg`
that starts `update_stranded status=<status>: ` — unless the run ended by a path that never
reaches the worker's terminal sweep, in which case the promise can stay `pending` and will not
settle by itself (READ: `call-an-update.md`, the paragraph after the `202`). Both the `409` body
and the stranded message carry the run's status, and the code says which case it is:
`workflow_terminal` was refused at admission, before any handler ran, and `update_stranded` was
accepted while the run was live and will never be handled — so a caller reads the code, not the
status, to distinguish admission refusal from an accepted request stranded before completion.
READ: source tests `TestAnUpdateAgainstATerminalWorkflowIsRefused`,
`TestAStrandedUpdatesPromiseCarriesACodeAndTheTerminalStatus` and
`TestAnUpdateWhoseRunFinishesAfterItsPromiseIsCreatedIsRejectedWithTheStrandedCode` (#4729).
Branch on `detail` and on the `update_stranded status=` prefix, never on the prose, which may be
reworded. READ: `TestAnUpdateAgainstATerminalWorkflowIsRefused` pins the `detail` code, and
`TestAStrandedUpdatesPromiseCarriesACodeAndTheTerminalStatus` pins the stranded prefix. The long form is [an update to a run that has finished](../reference/sdk-api.md#an-update-to-a-run-that-has-finished).

**How to test a kill.** Replay a recorded run with the testing guide's
[replay testing](test-workflows.md#replay-testing). For a worker that dies, the header of
`TestACrashedTenantsRunIsReclaimedUnderRLS` records two real workers and a SIGKILL: a run of the
survivor's own tenant was reclaimed about 50 s after the kill (as `cleat_app`, measured before the #3570
fix). The `--reclaim-timeout` default of about 47 s is from
[`--reclaim-timeout`](../reference/worker-config.md#--reclaim-timeout), not from that header. A run held in memory through a wait is
reclaimed sooner in develop after 0.6.1 (#4275).

## 6. Upgrading open runs

A run stays on the version it started on (see
[workflow versioning](../explanation/workflow-versioning.md)), and a run can move itself to a new
version with `ContinueAsNewWithVersion` (`TestContinuationVersion`). That is not a fit for a run
people act on: continue-as-new starts a new run with a new id, an update sent to the old id gets a
`409`, and a replayed start returns the first run's id (read from the code, see
[history, and why this stays one run](model-a-long-lived-entity.md#8-history-and-why-this-stays-one-run)).

A tested pattern for upgrading open runs that wait on people is not yet documented. Read #4696, and
#4545 for the related redeploy limit on Python.

## 7. Anti-patterns

| Anti-pattern | What it costs, and the conditions | Source |
|---|---|---|
| A call to `/query` for each item of a list | 50 more calls for a page of 50; measured on the release/v0.6.0 branch, a Python workflow | #4541 |
| A polling barrier on `/query` after a write, instead of `min_state_version` | 60 to 70 ms more per submit, and 53 barrier timeouts in one acceptance run on a stack that had run about 900 requests; release/v0.6.0 branch | #4552 |
| Reading a list right after a start and expecting the run | 32 of 32 list reads right after a `201` missed the new run; release/v0.6.0 branch. #4552 added `min_state_version` to the run read and to `/query` only, so a list has no such wait; read the run by its id, or use the run's `created_at` from the start response | #4552, #4548 |
| Ordering by the application's own clock instead of `created_at` | The clock disagreed with `created_at` order for 80 of 200 requests; release/v0.6.0 branch | #4548 |
| Generated fields in a start input that has an idempotency key | Every legitimate retry is refused with a `409` (a behaviour, no figure) | #4542, `TestAKeyReusedWithADifferentInputIsRefused` |
| A plain-text update result | The handler ran about 88 times a second and the promise stayed pending 400 s; the 0.6.1 release branch before the fix, PostgreSQL (READ: the cited test). Now fails at once; the handler is not run again and the promise is `rejected` (READ: the same test) | `TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect` |
| Designing as if every wait is held | READ: row R1-A reports a median of 17 of 50 held-started runs stayed held at `--concurrency` 10 in a 2 GiB / 4 CPU container, PostgreSQL, residency on, `--rate-limit` 0, Go guest looping on an 8 s signal wait; 1,000 other runs finished in 8.4 s (repeat 8.0 s), including the burst. READ: the default budget is 20 % with a 24 MiB Go charge at the time of that measurement (a Go core module is now charged its measured memory, cleat#4426); runs not held suspend and replay on wake | [R1-A](../benchmarks/held-runs-and-concurrency.md#the-table); [budget and replay](../reference/worker-config.md#sizing-a-worker-by-language) |
| An application table projecting every list | UNMEASURED | none |

## 8. Using the agent skill

The skill, named cleat-app-design, is [skills/cleat-app-design/SKILL.md](../../skills/cleat-app-design/SKILL.md). It is a thin
layer over this page: decision rules, patterns, anti-patterns and a checklist, each a link into it,
and a starter template for Go and for Python. [tiers.yaml](../../tiers.yaml) lists Go, Python and
TypeScript as tier 1; Go and Python have a template here and TypeScript does not yet; the other SDKs are tier 2 and have none. The skill
holds no fact this page does not, and it states which cleat version it describes.

To install it in a project, copy the directory into the project's own skills directory:

```
mkdir -p <your-project>/.claude/skills
cp -R <cleat checkout>/skills/cleat-app-design <your-project>/.claude/skills/
```

The skill's links into this page are absolute GitHub URLs, so they work from the copy. Only its
"In a cleat checkout" link and its links between its own files are relative.

These are the steps that were run. With the skill copied into a new project's `.claude/skills`, an agent
tool (Claude Code, run as `claude -p`) was asked to list its skills. With the copy the answer named cleat-app-design; the same request in a
project without the copy did not name it. That is one run of each on one tool, and it
shows only that the tool lists a skill placed there. Other tools, and whether an agent applies the skill
well, are not measured here.

This page does not claim that an agent given only these documents can build an application; that
exercise is run separately (#4696).

## See also

[Model a long-lived entity](model-a-long-lived-entity.md), [Call an update](call-an-update.md),
[Find a run](find-a-run.md), [How to test workflows](test-workflows.md).
