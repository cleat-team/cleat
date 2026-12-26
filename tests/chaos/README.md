# Fault-injection harness (cleat#4169)

For every step boundary of a scripted workflow: inject a fault, let the system recover, compare against a fault-free run.

**Black box.** A real `cleat-worker` subprocess, a real PostgreSQL, a recording service in the test process. It imports no engine internals, so
it can be pointed at a build from before a fix (`CLEAT_CHAOS_TREE`) and does not move when the replay logic is refactored.

**Workflows are data.** `testdata/chaosscript` is one Go guest that interprets a JSON list of operations (`call`, `call_retry`, `side_effect`,
`sleep`, `defer`). `testdata/chaosscript_py` implements the same list as a Python component; `testdata/chaosscript_cs` (cleat#4187) is a C#
component that implements the four ops the latency benchmark's rows drive and refuses the rest by name (see "The C# guest" below). The
scenario table in `chaos_test.go` is the list; seeds and a generator come later (step 4 of the plan).

**Boundaries.** Every request the fault-free run makes to the recording service, held `before` its effect (arrived, nothing performed) or `after`
it (performed, reply withheld).

| fault | what is injected |
|---|---|
| `TestChaosSigkillThenReclaimAtEveryBoundary` | SIGKILL at the boundary, then the next worker reclaims (lease aged, see below) |
| `TestChaosSigkillThenTerminateAtEveryBoundary` | SIGKILL, then the run is terminated before anyone reclaims it; the defer segment must run the registered cleanups and nothing else |
| `TestChaosEventWriteRefusedThenReclaimAtEveryBoundary` | INSERT on `event_history` revoked from the worker's roles for `CLEAT_CHAOS_DBHOLD` (default 5 s) from the boundary; no further effect may be performed |

**Oracle.** Counts at the recording service, not inferences from history: every effect exactly once, except the documented at-least-once window
(an effect performed whose event never became durable, which a reclaim may perform once more); a side effect's held value identical in every
observation; the final status as in the fault-free run (or `terminated` for the terminate fault). A fault that never fired is reported
`UNMEASURED`, not as a pass.

**Simulated reclaim.** After a kill the harness ages the dead worker's heartbeat in the database. The real reclaim window cannot go below
~37 s (`minimumReclaimAfter`), which at ~10 s per run would make the sweep unaffordable. The lease row ends up in the state the wait would have
left it in; the reaper's own timing is not exercised.

## Limits of the faults, stated

- A `before` hold that is aborted after the kill still counts as an ARRIVAL at the service: for a call with a scripted failure (`call_retry`) the aborted request consumes one of the failures. Measured against #4152 it hides nothing, but "nothing was performed" is a description of the effect, not of the service's counters, so the fault is weaker than the word suggests.
- A comparison across two checkouts (`CLEAT_CHAOS_TREE`) needs a FRESH database: each run applies the migrations of the tree under test to the database it is given, and `CREATE TABLE IF NOT EXISTS` never adds a column.

## Run

The full fixed sweep needs the [Rust fetch fixture prerequisites](#kill-after-a-recorded-fetch-cleat4281).

    CLEAT_CRASH_DB='postgres://cleat:cleat@localhost:55432/cleat?sslmode=disable' \
      go test -tags chaos ./tests/chaos -count=1 -timeout 60m -v

**Running the PR sample at a seed of your choosing.** `workflow_dispatch` of the Chaos workflow with `mode=pr-sample` runs the `Chaos sample` job itself (not the full sweep): the same step, command line, runner image and PostgreSQL service container as on a pull request, with the `seed` input standing in for the PR number (`CLEAT_CHAOS_SEED`, `SAMPLE=60`, `SCRIPTS=4`). Its log opens with a `chaos-sample config:` line printing exactly what the test run was given; read it before counting a dispatched run as evidence, because a seed is a PR number and re-pushing one PR repeats the same sample. `resident_max_runs` is refused in this mode (the sample runs the product default). `mode=sample` and `mode=full` are unchanged and run the full-sweep job, whose seeded step uses 8 scripts and 12 cases.

**Residency.** `CLEAT_CHAOS_RESIDENT_MAX_RUNS=N` starts every worker with `--resident-max-runs N`, to run the whole fault suite at a value other than the product's default (cleat#4162, PR 3; an unset knob already runs it the way 0.6.0 ships); a `workflow_dispatch` of the Chaos workflow takes it as the `resident_max_runs` input. Unset, the harness passes nothing and a worker runs at the product's own default. A row that is *about* residency being off (the kill-while-held control, the held-vs-off `off` arm, the parked-run executor) says so with an explicit `--resident-max-runs 0` (`residencyOff`) and is never overridden by the knob; a caller's own flag always wins. `TestChaosTheResidencyKnobPassesOnlyWhatItWasGivenAndNeverOverridesACaller` and `TestChaosAWorkerIsStartedWithTheResidencyTheKnobAndTheCallerSay` pin that.

**The guest is read from the bytes.** `CLEAT_CHAOS_GUEST=python` builds a component and every row that deploys `env.wasm` runs it (the kill-while-held row included: both its arms pass on the Python guest, the held arm reading `cleat_resident_runs=1`). `CLEAT_CHAOS_GUEST=csharp` builds the C# component the same way; for it the version word is necessary and not sufficient, because an UNSTAMPED C# component has the same component header and is detected as Python, so that arm also asserts `cleat.metadata` reads back `csharp` and holds a known-positive (the same bytes with the language stripped must NOT be detected as csharp). `TestChaosTheDeployedScriptGuestIsTheLanguageThatWasAskedFor` checks the deployed binary's version word (core module `01 00 00 00`, component `0d 00 01 00`), the C# stamp, and the negative control; the nightly's Python step runs the held row and that check, each required to report a pass. A name outside `go`, `python` and `csharp` is refused by name: it used to fall through to the Go build while the row said whatever was typed.

One case: `-run 'Reclaim/retry/sigkill@before:R#1'` with `CLEAT_CHAOS_SCENARIO=retry`. A failure prints the scenario, the fault, the request order,
and the worker log. Against another commit: `CLEAT_CHAOS_TREE=<checkout>` (copy `testdata/chaosscript` into it).

## Proof it works

See the table on cleat#4169: against the builds before the fixes it finds #4143 (4 of 4 cases), #4152 (2 of 10) and #4160 (3 of 4), and the same
cases pass on develop (#4143, #4152) and on #4166 (#4160).

## Flake log

`scripts/chaos-flake-log.py` re-derives a table of every ATTEMPT of every Chaos run from the API (a re-run that passed after a failure is two rows and a flake; `gh run list` alone shows only the latest attempt). `--self-test` checks it offline, and the live known-positive is a run whose attempt 1 failed and attempt 2 passed:

    scripts/chaos-flake-log.py --workflow "Ecosystem CI" --since 2026-11-19T19:55:00Z --limit 40   # run 44604503158: failure, then success

`scripts/chaos-failed-cases.py` reads the failed cases out of a `go test -json` job log; its known-positive is a real failing CI log in `testdata/`.

## Promise ops (cleat#4207)

`promise_create`, `promise_resolve` and `promise_reject` (both guests) create a promise `p-<name>` and, for the last two, settle it. The recording service
cannot see a promise-store write, so the oracle is the `workflow_promises` rows after the run (`promiseRows`, `promiseViolations`): **each op's promise exists
exactly once, in the scripted status** (pending, resolved, rejected). Two rows under one name is a create that ran twice; the wrong status is a settle that did
not take. The fault-free run asserts it unconditionally, so an op that did not do what it claims reads as a failed precondition, not a green; a run that ended
`done` after a fault asserts it too. The scenario `promises` (call, resolve, reject, create, call) puts the kill boundaries on the calls AROUND the three ops,
so a kill after them and before the last call forces a replay of all three.

**What this cannot reach, stated so it is not discovered later:** a fault INSIDE one of the three calls (since cleat#4335, between its store write and its
event being recorded; until then, between the event and the write, the other way round). The boundaries are service requests, and these calls make none. A fault there now
leaves a promise row with no event, so the replay runs the call again and the row check above would read it as a create that ran twice: that is the crash window the change moved
it to on purpose, and a `dbwrite` row for it needs a boundary that is not a service request, which this harness does not have. A mutant where a replayed `CreatePromise` runs fresh was caught here, but by the
final-status check (a replay divergence), not by the row check; the row check's two branches were each proven by a guest mutant (a resolve that never happens;
a create made twice).

## A signal across continue-as-new (cleat#4381)

`a_signal_across_continue_as_new_test.go`. The script is `call A`, then `continue_as_new` into a continuation (the op's new `next` list, both guests) that awaits the signal `go`, then calls `HIT` (or `MISS` on a timeout) and `B`. The harness sends `go` to the **first run's id through the worker's HTTP API**, not a table insert, which would bypass the forwarding under test.

| timing | what it exercises |
|---|---|
| control | the signal to the successor's own id, so a harness that could not deliver does not read green |
| before | the first run is held at `A`, alive; the signal is stored on it and the continue must CARRY it |
| after | the continue has committed and the successor is parked in its await; the signal must be FORWARDED |
| racing | 16 rounds, the signal sent from 12 ms before the release of `A` to 18 ms after it, in 2 ms steps |

The oracle reads the **chain's END** (`workflow_leases.continued_from`, walked from the first run), not the run addressed: the chain is two runs, the first is closed, the END is `done`; `HIT` once and `MISS` never; no `workflow_signals` row left under ANY run of the chain; `A` and `B` once. The one allowance (`HIT` twice) applies only at a kill at HIT's `after` boundary, the documented at-least-once window, and `TestTheChainOracleRefusesWhatItIsMeantToRefuse` pins that it widens nothing else.

`TestASignalAcrossAContinueAsNewSurvivesAKillAtTheSuccessorsHit` kills the worker at HIT's before/after boundary for the before, after and racing timings. Each case takes about 52 s: the successor is HELD (residency is on by default) and a held run is reclaimed on the slow path, which `ageLease` does not shorten (cleat#4490 shortens it).

**The Python guest runs both tests** in the nightly's Python step (`CLEAT_CHAOS_GUEST=python`), each required to report a pass there; the kill cases take about 62 s each on it for the same held-reclaim reason. **A slow start is logged, not failed:** on the Python guest, and only there, a started run was sometimes not claimed for 9 to 60 s while the worker's log showed nothing (measured 2026-11-26 on a loaded laptop: six rounds of 9 to 60 s in the first five runs of the timings test, none in the next fourteen, and none in the Go guest's sweep), and a 60 s wait ended one round as UNMEASURED. The step wait is now 180 s and a start slower than 10 s is logged as `NOTE: call A arrived ... after the run was started`. **The cause is not confirmed.** A likely one (cleat-review's reading of `cmd/cleat-worker/setup.go`, unmeasured on the worker): on macOS the worker's memory monitor then read `source=goheap` (the stalled run's worker log says so), and at `--concurrency 1` a heap fraction above about 0.875 closes the claim gate without logging. **That source is gone as of cleat#4196**: macOS now reads `procrss` (this process's RSS against the machine total), where a laptop's own footprint is a few percent, so the hypothesis cannot be retested as written and the cause stays unconfirmed. Not done: `/metrics` read during a stall (`cleat_concurrency_limit` 0, `cleat_memory_pressure` above 0.5), and the known-negative with `--memory-soft-limit 1.0 --memory-hard-limit 1.0`, because the stall does not reproduce on demand.

**Known positives, each made by mutating the engine on Postgres and restored by content:** dropping the carry-over (`UPDATE workflow_signals SET workflow_id` in `store_lifecycle.go`) fails `before` and the racing rounds whose signal precedes the continue (`MISS performed 1`, a signal left under the first run), and passes control and `after`; delivering a forwarded signal to the addressed run instead of the END (`deliverForwardedTx`) fails `after` and the late racing rounds (`HIT performed 0`, `MISS performed 1`), and passes control and `before`. A green sweep says nothing about whether the oracle could see; those two runs do.

## Ops whose effect the recording service cannot see (cleat#4241)

`signal`, `cron_create`, `cron_delete`, `cron_list` (both guests) and `send` (both guests). Their effect lands in a table or on a goroutine, so each has an oracle of its own,
and each oracle was proven by an engine mutant that makes the specific double effect real (below); a clean sweep alone says nothing about whether the oracle could see.

| op | where the effect lands | what is read back |
|---|---|---|
| `signal` (a signal `sig-<name>` to the run itself) | `workflow_signals` | exactly one row per send, across a kill and a reclaim (scenario `signals`) |
| `cron_create`, `cron_delete` | `workflow_schedules` | see the next paragraph (scenario `crons`) |
| `cron_list` | the recorded list, answered on replay | the count the guest held, reported on two calls (scenario `cron_list`) |
| `send` (fire-and-forget to the service as `send_<name>`) | the service, from a goroutine | AT MOST once; never repeated by a reclaim, never made by a terminated run (scenarios `sends`) |

**A row count cannot see a replay that re-ran a cron call,** and this is why the cron scenarios change the world between the run and its replay. `schedule_cron` derives its id from
`(tenant, workflow, step)` and creates the row idempotently, so a replay that ran it fresh finds the row it made and the count stays at one. In `crons` the harness deletes cron C's row
after the run created it and puts cron D's row back after the run deleted it, and the run must end with C absent and D present: a replay that re-created C or re-deleted D leaves a
mark a count never would. In `cron_list` the harness adds a schedule only AFTER the run's `list_crons` event is durable, so any later answer that includes it was read from the table and
not from the record. Every wait in these helpers is on what is DURABLE (a row, an event in `event_history`), never on what the worker merely did: a worker killed before its event was
flushed owes the replay nothing, and acting earlier would make a legitimate fresh read look like a bug.

**`send` has its own scenario list** (`fireAndForgetScenarios`) because the engine records a send BEFORE it dispatches it and a replay dispatches nothing, so a kill in between loses the send
for good. The generic oracle demands exactly once and would call that a failure; the two verifiers read the exemption off the scenario's own `send` ops (`atMostOnceOps`), which leaves every other
scenario as it was. The terminate sweep skips the send's OWN boundaries, for a measured reason: the send's request is made by a goroutine concurrently with the body, which has already moved on,
so with the send held the body made `B`, `send_T` and `C` within 14 ms, before the kill, and "what the body had done at the kill" cannot be read off the golden order there.

**The reclaim sweep does not skip those boundaries, but it allows for the same fact (cleat-review3, measured on a loaded machine).** With the send held, the body may already have PERFORMED the next call
(`B`) before the kill, and its event is not yet durable, so the reclaim repeats it: the ordinary at-least-once window, for the call the kill actually interrupted. `verifyReclaim` therefore allows ONE extra
success in total across the plain `call` ops scripted after the send, because the body moves past a call only once its record is durable and so at most one call is in that state. Everything else stays
exact: a call before the send, two calls, a call three times, or the send itself repeated are still violations. **A retried call after a send gets no allowance** (it can show more than one success in that
window), so a scenario that puts one there fails loudly until the allowance is extended on purpose. The window is milliseconds wide, so `a_send_boundary_reclaim_oracle_test.go` drives the verifier with the
measured request sequences instead of waiting for the machine to be loaded enough.

**A worker that exits before the boundary ends the case at once** (cleat#4291). Workers run until the harness kills them, so one that exits on its own (it refused to start, or died) can never reach a boundary. `execute` selects on that, returns in about a second, and `runFault` reports `UNMEASURED` with the exit status and the worker's last ERROR line, and `pg_stat_activity` as it was at that moment. Before this, such a case waited `runBudget` twice (240 s) and reported "the run did not reach the boundary", which read like a generator problem; four in a row cost 16 minutes in the 2026-11-21 nightly seeded step, where the worker had refused to start for want of a connection slot (53300). `connSnapshot` is also logged before each case and at the boundary (a worker is alive then), so a count that grows from case to case shows as a leak. **Its limit:** it cannot tell the harness's own idle connections from a worker's (neither sets `application_name`), so read it as the total against `max_connections`, not as a per-owner count.

**A hook that drives a scenario (`Scenario.Drive`) returns the reason it did not act**, and a reclaim run that finished with a Drive that did not act is reported UNMEASURED (a failure of the check, not a
finding about the engine), as is the golden run. The two cron hooks report; `resolveWhenSuspended` still returns `""` always, which is unchanged behaviour on purpose.

**Known positives, each made by mutating the engine and reading the failure (all restored by content afterwards):**

| mutant | caught by | boundaries that fail | that pass |
|---|---|---|---|
| a replay of `signal_workflow` delivers again | `signal:S: 2 row(s)` | the four at or after the first signal | the two before it (nothing replayed) |
| a replay creates the schedule again at the SAME id | `cron:C: 1 row(s), want 0` and nothing else | all four | none |
| a replay deletes the schedule again | `cron:D: 0 row(s), want 1` | the two after the delete was recorded | the two before it |
| a replay of `list_crons` reads the table afresh | `carried held value "n=2", want "n=1"` | the four where a replayed list feeds a fresh request | the two after both calls |
| a replay dispatches the recorded send again | `succeeded 2 time(s), at most 1`, in both sweeps | every boundary after the first send | the two before it |

The fourth row needed a stronger oracle than the harness had. "One op reported two different held values" cannot see a replay that is wrong EVERY time it is asked: in a `before` case the
aborted first arrival is not in the request list, so the only value the service sees is the wrong one, and the first version of this scenario passed that mutant at three boundaries of
four. The count is deterministic, so `heldExpect` compares it with the right answer.

## Kill after a recorded fetch (cleat#4281)

`TestChaosARecordedFetchIsNotRepeatedByAReclaim` uses a Rust fixture that imports
`env.cleat_fetch` directly. The Go and Python script guests route fetch through
`call("http", "fetch")`. The Rust fixture runs in the fixed PostgreSQL sweep
and needs Cargo, the `wasm32-unknown-unknown` target, and a prewarmed crate cache.

```sh
make wasmtime-archive
rustup target add wasm32-unknown-unknown
cargo fetch --locked --target wasm32-unknown-unknown --manifest-path testdata/chaosscript_rust_fetch/Cargo.toml
go test -tags chaos ./tests/chaos -run '^TestChaosARecordedFetchIsNotRepeatedByAReclaim$' -count=1 -timeout 15m -v
```

Set `CLEAT_CRASH_DB` as for the other chaos cases. The fixture builds offline
from the selected checkout, which must contain the Rust fixture and worker
test launcher. The executing workers run from a worker test binary with
`--enable-workflow-fetch`. Its test-only dialer maps one pinned IPv6 documentation
address and port to an ephemeral loopback listener after the normal egress checks. The tenant gets an explicit grant for that address.

The control and crash run each return the fetched body and perform one
checkpoint carrying that body. Both arms hold the checkpoint before its
effect and verify the committed fetch event and one HTTP arrival. The control
releases the checkpoint. The crash arm kills the first worker at the gate and
waits for the stock reaper to reclaim the lease. The replacement must complete
with the same body and the fetch counter must still read one.

Kills inside a host call before its event commits remain uncovered here, as do
`schedule_invoke` and these scenarios on MySQL and SQL Server.

## Kill while a run is held (cleat#4162)

`TestChaosSigkillWhileAHeldRunSleepsThenReclaim`. The other faults land on a request to the recording service, and a run held in memory through a sleep makes none, so none of
those boundaries is "while held". This one kills the worker in the middle of a hold: `call A`, `sleep 8s`, `call B`, residency on (`--resident-max-runs 2`), SIGKILL once A has
happened and the run is asleep in memory, then the lease is aged and a second worker (residency off) reclaims. **Oracle:** the run ends `done` with A and B each exactly once.
What it pins: holding a run adds no durable state, so crash recovery is the same as for any run in flight (a sleep records no event and its deadline is served by the clock on
replay). A change that made a held run depend on something only memory had would fail here.

**The precondition is the hard part, and it is checked, not assumed.** A kill that lands after the run was *suspended* would pass for the reason a kill of an idle worker does and
measure nothing about residency. So the worker is killed only once it says it is holding the run: `cleat_resident_runs` on its `/metrics` (the case starts it with
`--api-addr` on a free loopback port) reads at least 1 AND the store does not have the run parked (`parkedNow`). The **control** is the same scenario with residency off, and has to
read the opposite on the same detector: `cleat_resident_runs` 0 and the run parked. A case whose run was never in the state it needs reports `UNMEASURED`, which fails.

**Two facts about the detector.** A worker with residency on exports `cleat_resident_runs` at 0 from start-up (cleat#4474); one with residency off, the control, exports no series at all (an instrument is written out only after its first measurement, and that worker records none), so "the page
is real (it carries other `cleat_` series) and the series is absent" is zero, and a series reading 0 is zero too, and an unreadable page is unknown, not zero (the first version treated absence as unreadable and could
not tell its own control from a broken scrape, and waited out the whole budget). And **the 8 s sleep is not there for the cold-start compile**: in this scenario the compile happens before call A, not during the sleep (WS-cleat1's review of #4273), and the sleep's
deadline is anchored at A's recorded event, not at the claim (`DurableSleep` takes `max(s.nowMs, s.Now(ctx))`, and `Now` is the last history event's timestamp; cleat-review3's reading of the
code at `3c662e32`, consistent with one measurement and **not measured directly**). So 8 s only has to outlast the detection (a 100 ms poll plus a metrics scrape) and the kill.

**What a kill costs, with the lease aged (cleat-review3 on #4273, from the recording service's own `request.At` timestamps, not by the author of this section):** the time from effect A to effect B was
**9.2 to 9.5 s with residency off** and **40 to 41 s with it on**. With residency off the sleeping run is a *parked row* (ready, unassigned, a wake time ahead), so the next worker claims it
at its wake time. A held run is still `running`, assigned to the dead worker, so nothing claims it until the reaper does, after its start-up grace. This case ages the dead worker's
lease (`ageLease`) instead of waiting out the real reclaim window, because that window cannot go below about 37 s and a sweep over it would be unaffordable, so **its 40 to 41 s is NOT the production delay
and the real window does not come on top of it: it is a different measurement.** **These timing figures are from cleat-review3's machine alone, under heavy load (load average 15 to 40), and have not been reproduced on another.** Exactly-once holds either way.

**What a kill costs for real, measured with no lease ageing (cleat#4275, PostgreSQL, three runs each, an 8 s sleep between two effects, the surviving worker's reaper already past its start-up grace, the defaults except the harness's `--poll 100ms --concurrency 1`):**
without the held-run fast path the second effect came **49 to 50 s** after the first (the same on `release/v0.6.0` `7d283ee2`); with it (`--held-reclaim-after`, about 17 s at a 5 s heartbeat) **19 to 20 s**. `TestChaosSigkillWhileAHeldRunSleepsIsReclaimedAtTheHeldWindowWithoutAgeingTheLease` is that case in this suite, at the harness's 1 s heartbeat and with a warm reaper: B ran 19.7, 21.0 and 20.0 s after the kill, and 49.7 s with the held arm removed from `ReapStaleInstances`. It asserts B within 30 s of the kill, because the ordinary window cannot be shorter than about 37 s. Where in the heartbeat and in the reaper's 10 s tick a kill falls was not sampled (expect up to about 10 s more, derived).

**Why the second worker has residency off, and what a residency-on second worker needs.** The reclaim lands about 40 s after A (the lease is aged; for real it is about 49 s, or about 19 s with the fast path), so a replayed 8 s sleep is already due and would never
park: a residency-on reclaimer would measure nothing about residency. A row for it needs a sleep longer than the reclaim delay.

**Not covered, stated so it is not discovered later:** a kill at the instant the timer fires (the wake and the claim check); a held run with real defers or a long history; a signal
wait (the signal wake source is a later change); a second worker with residency on; MySQL and SQL Server. About 75 s with the harness's build, so it runs in the nightly full sweep
(`chaos-full`), not in the pull-request sample.

## Not yet

Signal and promise polls (#4153), `continue_as_new` (#4159), cancel, a slow-service op (a response longer
than the instance timeout), seeds, the CI sample/full split, MySQL and SQL Server.

## Residency latency benchmark (cleat#4187)

`residency_bench_test.go`, tags `chaos bench`: a repeatable latency benchmark of the resident-run path, over a real worker binary, a real PostgreSQL and this harness's recording service. It asserts nothing about the numbers; it prints them, and fails only when a cell could not establish what it measures (`UNMEASURED`). **It changes no residency constant and tests none.**

| row | measures |
|---|---|
| `start` | the API start request to the guest's first call arriving at the service |
| `signal` | the signal's HTTP commit to the guest's next call, after the run parked: a wait inside the 10 s window (held with residency on, suspended with it off) and one past it (suspended either way) |
| `timer` | a `sleep` of D: the next call's arrival minus the previous one's, minus D, for D inside and past the window |
| `history` | the signal row with K calls in the history before the wait: what replay costs as a run grows, and what holding it saves |
| `queries` | statements the worker's role executes over one WAKE WINDOW (the counter is read just before the signal and again at the guest's next step), from `pg_stat_statements` (the run's own container must preload it; otherwise the row prints `UNMEASURED`, never a zero), with the idle rate and the counter read's own cost printed so the per-wake figure can be read net of both. The older per-RUN-CYCLE figures (`statements_per_wait_raw`, …) are kept beside them: that is a different quantity over a different window and the row says so |
| `breakdown` | one wake SPLIT into claim, WASM load, replay and finalize, from the instruments that already exist, plus a store-side history-load proxy, at each `CLEAT_BENCH_K`. Instantiation and the worker-path history load are `UNMEASURED` in every cell with the reason (no instrument is reachable without a production edit), and no residual is ever published. See "The per-wait breakdown row" below |

### The per-wait breakdown row (cleat#4187)

`breakdown` is the row that says what a wake's cost is MADE OF, rather than how much it is; `signal` and `history` measure the whole wake and this one splits it. One signal run per trial, three `/metrics` scrapes and one log slice:

| snapshot | taken | its delta over S0 contains |
|---|---|---|
| S0 | after the run is parked (or held), after the store proxy and a 150 ms settle, immediately before the signal POST | — |
| S1 | when the post-wake step (`HIT`) reaches the recording service | claim (suspended arm only) and WASM load |
| S2 | when this run's `workflow completed` line appears in the worker log after S0 | replay and finalize |

S2 keys on the **log line**, not on a store read: the finalize commits, then its metric is recorded, then the line is logged, so waiting for the line orders S2 after both observations.

| component | number | instrument | gate before it is published |
|---|---|---|---|
| claim | ms | `cleat_claim_latency_seconds_sum`/`_count` delta, `workflow_name=""` | delta == 1 **and** exactly one `claimed workflow` line for this run after S0 |
| WASM load | ms | `cleat_wasm_load_latency_seconds_sum`/`_count` delta, `def_name="chaosscript"` | delta == 1 (a WARM CACHE hit by construction: the same worker ran the same definition earlier in the trial) |
| replay | ms | `cleat_replay_duration_seconds_sum`/`_count` delta, plus the run's own `replay_ms` | delta == 1 and the two readings agree within 2 ms. **Includes compile+link+instantiate and the post-wake guest step**; it is not a leaf component |
| finalize | ms | `cleat_db_query_latency_seconds_sum`/`_count` delta, `operation="finalize"`, plus `finalize_ms` | delta == 1 and the two readings agree within 2 ms |
| history load (store proxy) | ms | `WorkflowStore.LoadEventHistory(ctx, id)` through the dialect's own store factory, median of 5 reads while the parked/held run sits there | the read must return **K+3** events: call A, K calls H, call Z and the await. A mis-pointed connection returns 0 with no error, so the count is the gate |
| history load (worker path) | **UNMEASURED** | none exists; `execStore.LoadEventHistory` has no duration instrument (a count under `CLEAT_DEBUG_TIMING` only) | — |
| instantiation | **UNMEASURED** | the Go wasip1 branch returns at `engine/backend_wasmtime.go:1219` before the `TIMING-WASMTIME` print at `:1288-1296`, and the component path returns at `:930` with no timing | — |

`_sum`/`_count` rather than buckets: with a delta of one observation the mean IS the observation, with no bucket interpolation. That is what lets the replay/finalize agreement check refuse: both readings derive from the same `engineElapsed` / `finalizeElapsed`, so a gap larger than the log's millisecond truncation (2 ms is the tolerance) means the observation was mis-attributed.

**The arms mean different things here.** On the suspended (`off`) arm all four components are real wake costs. On the held (`on`, `on2`) arm there is no claim, no WASM load and no replay: claim is a **derived zero** (no `claimed workflow` line for this run on a held path — the raw claim delta is printed and is *not* attributable, because every empty poll call is an observation), WASM load is a **measured zero** (the series is present and its delta is 0), replay is **UNMEASURED by absence** (an initial execution records `cleat_fresh_duration_seconds`, not the replay metric; the row's `replay_log_ms` is that fresh run's park-spanning `engineElapsed` and is printed for context only), and finalize is measured. The store proxy is published on both arms: on the held arm it is the cost the hold avoided.

`CLEAT_DEBUG_TIMING` is **not** set: the only timing line it adds for these guests is unreachable, and it would write per-durable-call `TIMING:` lines into the same process whose rows are published. The header records `debug_timing: unset`.

The live-scrape control runs once per cell before any published trial: a fresh start-to-completion run must move the claim series by at least one observation and the WASM-load, fresh-duration and finalize series by exactly one. If the scrape cannot see those, **every** breakdown cell in the invocation is `UNMEASURED` with that reading. For the three exact series (WASM load, fresh duration, finalize) the control refuses a move of 2 just as it refuses one that does not move: `>=` would pass a scrape that double-counted a single run. The claim series is the exception and says so in the code (`roseAtLeast`): it counts every poll call, so a fresh run legitimately moves it by one or more.

Rows carry `claim_ms`, `claim_count` (the raw window deltas, per trial), `claim_log_lines`, `claim_attribution`, `wasm_load_ms`/`wasm_load_count`, `replay_ms`/`replay_count`/`replay_log_ms`, `finalize_ms`/`finalize_count`/`finalize_log_ms`, `history_load_ms`/`history_load_events`/`history_load_expected_events`/`history_load_reps`, `dispatch_ms`, `events_prior_calls`, `paths` (a path→count map: how many trials took `held` or `suspended`) and the reasons for every component left out. `claim_attribution` counts the trials that contributed to the claim median, so a rep whose claim gate refused one trial says "measured on 4 of 5 trials" rather than "exactly one". On the gate cell (Go × PostgreSQL, `CLEAT_BENCH_K=0,10,100,500`) the suspended arm also carries `replay_per_event_us`, `replay_fixed_ms` and the residuals; with fewer than 3 distinct event counts the fit is `UNMEASURED`, never a two-point line through noise. Every other cell writes `replay_fit: "n/a: gate cell only"`.

Three worker arms per rep: `on` (product defaults), `off` (`--resident-max-runs 0`), and `on2`, the same configuration as `on`. `on` against `on2` shows how far two runs of one configuration differ on this machine tonight; it is printed as a description and **is not a threshold**, because under no effect `off` and `on2` are exchangeable and a gap larger than the on/on2 one then occurs about half the time. What decides whether a difference is claimed is the **separation line**: with R reps per arm, do all R `off` rep medians lie on one side of all 2R `on`/`on2` rep medians? Under no effect that has probability 2/C(3R,R), 1/42 at R = 3 (it needs R >= 3 and says nothing otherwise). The arms rotate across reps, trial 0 of every cell is discarded, and in **every** row a trial that took a different path than the cell is about (held when it should be suspended, or the reverse) is excluded and counted; the per-trial path is read, never assumed. The load average is read before and after every cell and a cell above `CLEAT_BENCH_NOISY_LOAD` (default: the core count) is marked `NOISY`.

    CLEAT_CRASH_DB='postgres://…' CLEAT_BENCH_IMAGE='postgres@sha256:…' \
      go test -tags 'chaos bench' ./tests/chaos -run TestBenchResidencyLatencyOnPostgres -count=1 -timeout 170m -v

`CLEAT_BENCH_IMAGE` is required on this cell too (it names the server and digest, and it is recorded in the header): a PostgreSQL row that does not name its server cannot be attributed.

Knobs: `CLEAT_BENCH_TRIALS` (30), `CLEAT_BENCH_REPS` (3), `CLEAT_BENCH_POLL` (the workers' `--poll`, default `500ms`, the product default; the dispatch loop backs off up to six poll intervals when idle, so the suspended rows depend on it), `CLEAT_BENCH_ROWS` (`start,signal,timer,history,queries,breakdown`), `CLEAT_BENCH_K` (`0,10,100,500`), `CLEAT_BENCH_OUT` (a JSON-lines file: a config header, then one object per cell and rep, with every sample). `CLEAT_CHAOS_GUEST=python` runs the Python guest (it needs `componentize-py` on PATH, the version `python-sdk/componentize-py-requirements.txt` pins; `scripts/install-componentize-py.sh` installs it), and `CLEAT_CHAOS_GUEST=csharp` the C# one (see the C# guest section below). **A knob that is set and does not parse (a mistyped row, a poll with no unit) fails the run** instead of running a different benchmark from the one asked for. When fewer than 3 reps measured every arm the separation line says `CANNOT SAY` and claims neither a difference nor none. A p99 over fewer than 100 samples is the maximum, and the line says so. Read the results with the load beside them; run `uptime` first.

Not measured here: a loaded or multi-worker deployment, x86-64. MySQL and SQL Server are measured by the file below.

### The same rows on MySQL and SQL Server (cleat#4187)

`residency_bench_dialects_test.go`, tags `chaos bench`: the rows above, on the two dialects that have no `NOTIFY` and no `workflow_leases` table. The row bodies, the arms, the path checks, the noise marking and the report are shared with the PostgreSQL file (`residency_bench_common_test.go`); only the store underneath differs. One cell is one dialect × guest, one cell per invocation, and each cell gets its own fresh database.

    CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
    CLEAT_BENCH_DIALECTS=mysql CLEAT_BENCH_IMAGE='mysql@sha256:…' \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/latency-mysql-go.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 170m -v

Knobs in addition to the ones above: `CLEAT_BENCH_DIALECTS` (`mysql`, `mssql`; unset means every dialect whose DSN is set, and `postgres` is refused by name because its row is the file above), `CLEAT_BENCH_IMAGE` (required: the image and digest the server runs, recorded in the header — a raw row that does not name its server cannot be attributed). A DSN that is set and does not connect **fails**; so does a dialect asked for by name with no DSN. `CLEAT_BENCH_OUT` should be absolute: the binary runs with `tests/chaos` as its working directory. One `CLEAT_BENCH_OUT` file takes one selected cell: a run that selects more than one cell with `CLEAT_BENCH_OUT` set is refused, because each cell creates its own file and the second would truncate the first's rows with no error (leave `CLEAT_BENCH_OUT` unset to run several cells in one invocation).

What is different on these dialects, stated here so a row is not read as its PostgreSQL counterpart:

- **`queries` counts a different thing, and says which.** MySQL reads `Questions` (client statements) and SQL Server reads `Batch Requests/sec` (batches — one batch may carry more than one statement). Both are **instance-wide**, so the row measures the wake window and subtracts, per cycle, both the counter's own read and the idle rate over that cycle's own length; a batch is never equated with a statement. Each source is validated once per cell against 20 known statements before any row is published, and a source that fails is `UNMEASURED` naming what it read.
- **On these dialects the HELD arm may be the slower one.** With `--poll 500ms` a held wait rechecks the store every poll, so the held signal row may be SLOWER than the suspended one. That is the number the "is the MySQL/SQL Server wake path worth it" question turns on, not a defect in the harness; the separation line decides the direction and nothing here assumes `on < off`.
- **The rows run as the OWNER** (root / sa): the engine's RLS startup refusal is PostgreSQL-only, so there is no app role here. The header records `db_role` and `rls_applied`, and every statement runs on one pinned connection with the SQL Server tenant set (`SESSION_CONTEXT`), without which an RLS-filtered table reads zero rows even as `sa`.
- **A MySQL statement must name the tenant database.** The base database carries the same schema with no rows, so an unqualified probe reads "never parked" and an unqualified `DELETE` deletes nothing, both without an error. The statements are built from `dlDialect` in `residency_bench_dialects_units_test.go`, and a unit test pins the qualification — but a query typed by hand at a prompt is the hazard.
- **`CLEAT_CHAOS_RESIDENT_MAX_RUNS` is not applied here**: the arm's own flags decide residency, so a stale knob cannot turn the `on` arm into something other than the product default. The header records the knob's value either way.

A Python cell builds its component the ordinary way when the host has the toolchain (`python3.12 -m venv`, then `componentize-py==0.25.1`, the version `python-sdk/componentize-py-requirements.txt` pins; measured working on macOS on 2026-12-18), and otherwise in the `cleat-py-toolchain` container. A prebuilt component can be passed in with **both** knobs — the override builds nothing, so it cannot say what it built, and `CLEAT_CHAOS_GUEST_WASM` without `CLEAT_CHAOS_GUEST` is refused:

    CLEAT_CHAOS_GUEST=python CLEAT_CHAOS_GUEST_WASM=/absolute/path/chaos_script.wasm …

### The C# guest (cleat#4187)

`testdata/chaosscript_cs/` is a C# component that interprets the same list of operations as the Go and Python guests, so a benchmark row is
one script in three languages. `CLEAT_CHAOS_GUEST=csharp` builds it with `cleat build --target csharp` in the digest-pinned .NET SDK container
the repo locks in `packages/cleat-csharp/toolchain.env` — natively `linux/arm64` on an arm64 host, `linux/amd64` under emulation elsewhere —
and the cell's header records which: `guest_build_platform` and `guest_sdk_image` (the image and digest) are required keys for a C# row and
`n/a` on a Go or Python one, so a C# row that does not name the toolchain that produced it is refused rather than published. The build needs
docker and the image; the caller ASKED for this guest by name, so a missing toolchain or a failed build is a `Fatal`, never a skip. No CI job
builds this arm (`-tags 'chaos bench'` is run by hand), which is why the raw rows' provenance is the only record of what built them.

**It is a BENCHMARK guest, not an interchangeable sibling of the other two.** It implements the four ops its contract names — `call`,
`side_effect`, `await_signal`, `sleep`. The five rows above drive three of them; `side_effect` is driven by no row on ANY guest, so
`TestChaosEveryScriptGuestRunsTheBenchmarkOpsItClaims` runs each of the four once through a real worker, for whichever guest
`CLEAT_CHAOS_GUEST` selects, and asserts the effects the recording service received, in order — an op that is documented, compiled and
never run would otherwise go on being claimed through a rename or a broken host call with nothing noticing. Any other op is refused by
name, so the seeded fault-injection suite (its retries, promises, cron, send, signal, set_scope, continue_as_new and defer ops) cannot
run on this guest: `CLEAT_CHAOS_GUEST=csharp` is for the benchmark, and running the seeded suite on it fails naming the op instead of
silently measuring a different workflow.

Not measured here: a loaded or multi-worker deployment, x86-64, the Rust guest, and any residency flag's *value* (the arms are the product
defaults against `--resident-max-runs 0`; the flags' range is not swept).
