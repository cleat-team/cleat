# Design an application on Cleat

For an author building an application on Cleat: the decisions that come before the code, each as a
rule, the reason for it, and a link to the page where the mechanism is documented. This page builds
on [Model a long-lived entity](model-a-long-lived-entity.md) and does not repeat it.

**cleat version:** develop after v0.6.1 (unreleased)

The read and write changes listed here are unreleased until the next release. The change feed is
not part of this page: see [the stub in section 2](#the-change-feed-not-available-in-this-release).

Every cost in this page names the test, benchmark or issue it comes from, with the conditions it
was measured under. A cost with no such source is written UNMEASURED and carries no number.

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

**Rule.** Read a list from the list endpoint with the state operators, and ask for each run's state
in the same request with `include=state` or `state_keys`. Page oldest first with a cursor. Do not
order by a published state key: that is not supported (#4647, open).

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

### The change feed (not available in this release)

The change feed is a design, written up in [change-feed.md](../design/change-feed.md), and not a
feature of this release. Its implementation is in progress under #4553. Until it ships, a read
Cleat cannot serve is the application's own table, kept as in
[what stays in your app](model-a-long-lived-entity.md#7-what-stays-in-your-app).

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

The caller reads the answer from the update's promise, and can hold the read open with `?wait=<ms>`: see
[get the answer](call-an-update.md#get-the-answer).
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

Two exceptions, where an update is handled only when the wait ends (for a held Go `WaitForEvent`, when its slice ends):

1. **A wait the worker holds in memory.** The worker holds a wait that is due within its residency
   window, and residency is on by default. Such a wait is not woken by the update. Measured in
   #4511 (the comment of 2026-11-27, case H2): an 8 s wait was held, an update was sent 2.0 s in,
   and its promise settled at 8.2 s, 6.2 s after it was sent. One run, a Go guest, a real worker with
   default flags, PostgreSQL; held-ness was read from the worker's `cleat_resident_runs` metric. The
   window is set by [`--resident-window-floor`](../reference/worker-config.md#--resident-window-floor)
   and [`--resident-window-cap`](../reference/worker-config.md#--resident-window-cap). The boundary of
   the window was not located in that measurement, so this page gives none.
2. **The event wait in Python, or a Go `WaitForEvent` slice the worker holds.** On a worker of this
   release, in a wait the worker does not hold, an update that arrives during a `WaitForEvent` in Go, Rust, Java, TypeScript or Python is handled at
   the wake that follows it, and the wait keeps its deadline. This is engine-measured for Go and
   measured for the Rust, Java, TypeScript and Python SDKs by each one's own test; the tests are named in
   [Call an update](call-an-update.md#known-issues). In Python, `HostCalls.wait_for_event`/
   `wait_for_event_ms` handle one at the wake that follows it, measured through a real component
   (`TestPythonAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake`) -- cleat#4539. `Plugins.await_event` remains the Python
   exception: an update that arrives during it is not handled until it returns (read). What remains in Go is the held case
   (#4539, open for it): a slice the worker holds takes an update that arrives during it only at that
   slice's end, up to one slice late. That is measured for a held first slice with a Go guest, a real
   resident set and fake stores
   (`TestKnownLimitCleat4747AnUpdateDuringAHeldWaitForEventSliceIsHandledOnlyAtTheSliceEnd`, #4749;
   tracked in #4750). Only Go, Python and C# runs are held (read), so a Rust, Java or TypeScript run
   never meets it. The TypeScript SDK has further limits, listed on the same page.

**A held wait no longer takes a concurrency slot.** Before the fix for #4684, a worker whose
`--concurrency` slots were all held runs claimed nothing: at the default 10, 10 held runs and 0 of
1,000 other runs done in 306 s (one run per scenario, a worker built from develop, PostgreSQL 16, as
the issue reports it). The fix is in develop after 0.6.1: see the changelog entry for #4684 (a fragment in the changelog directory until release prep) and
[`--concurrency`](../reference/worker-config.md#--concurrency). Whether the model page's own loop of
30 s to 300 s slices is held at the default flags is UNMEASURED; what would measure it is that
workflow on a worker at default flags, reading `cleat_resident_runs`.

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
second with the caller's promise pending for the whole 400 s. Now the update is refused at once.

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
| A plain-text update result | The handler ran about 88 times a second and the promise stayed pending 400 s; the 0.6.1 release branch before the fix, PostgreSQL. Now refused at once | `TestAPlainTextUpdateResultFailsTheUpdateOnEveryDialect` |
| An application table projecting every list | UNMEASURED | none |

## 8. Using the agent skill

The skill, named cleat-app-design, is [skills/cleat-app-design/SKILL.md](../../skills/cleat-app-design/SKILL.md). It is a thin
layer over this page: decision rules, patterns, anti-patterns and a checklist, each a link into it,
and a starter template for each tier 1 SDK. [tiers.yaml](../../tiers.yaml) lists Go and
Python as tier 1, so those two have a template; the other SDKs are tier 2 and have none. The skill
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
