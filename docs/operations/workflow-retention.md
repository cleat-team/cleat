# Workflow data retention

READ (`cmd/cleat-worker/retention_policy.go`, `setup.go`): three per-tenant retention
windows run in the background loop, once at startup and then every 24 hours by default.
The flags supply defaults and implicit ceilings. The change feed keeps its separate switch
and retention setting.

| Flag | Deletes | Default |
|---|---|---|
| `--retention-days` | Terminal event history and compaction state | 30 days |
| `--completed-workflow-retention-days` | Completed run records and remaining children | 0: no default window |
| `--dead-letter-retention-days` | Dead-lettered run records and remaining children | 0: no default window |

## Per-tenant windows

READ (`retention_policy.go`, `resolveRetentionArm`): for each arm, F is the flag,
T is the tenant value, and Lo/Hi are written operator bounds. The ceiling C is Hi
when written, otherwise F when positive, otherwise none.

| Tenant value | Effective window | Source |
|---|---|---|
| Unset, F = 0 | Off, even with bounds | `off` |
| Unset, F > 0 | F, lowered to written Hi and raised to Lo | `flag`, `ceiling`, or `floor` |
| N days, no C | N, raised to Lo | `tenant` or `floor` |
| N days, C present | min(N, C), raised to Lo | `tenant`, `flag`, `ceiling`, or `floor` |
| Keep forever, no C | Off | `off` |
| Keep forever, C present | C, raised to Lo | `flag`, `ceiling`, or `floor` |
| Resolved window above 20,000 days | Keep forever; warning, no deletion | `max` |
| Bounds or tenant policy unreadable | Flags, unclamped; warning on a read error | `flag` or `off`, with `unread` |

READ: source identifies the input that decided the window; equality does not change
source. A floor above the flag ceiling wins because the longer window deletes less;
this is S6's conservative interpretation of the design, with a warning once per sweep
per affected arm. A floor never starts an arm: F=0, T unset, Lo=90 stays off.
Writing Hi above F replaces the flag cap for tenants with their own value: T=365,
F=30, Hi=1000 resolves to 365 days.

READ: on stores with a readable bounds row, a tenant can opt its own arm in while
its flag is 0. With no tenant value and no bounds, cutoffs still come from the flags. With tenant value 60 and no written
bounds, workers with flags 30 and 90 use 30 and 60 days respectively, on each arm:
the shortest window wins across workers. Keep worker flags consistent if that is
not desired.

READ: the sweep reads the operator's bounds once per sweep. That row is database-wide
and shared by the tenants served through that database. Use `cleatctl set-policy-bounds`
with `--events-floor-days`, `--events-ceiling-days`, `--completed-floor-days`,
`--completed-ceiling-days`, `--dead-letter-floor-days` and
`--dead-letter-ceiling-days` to set the bounds. Stored tenant values are not rewritten.

READ: the loop visits each other tenant through its own store when
`--claim-across-tenants` is enabled and the store can enumerate tenants. Workers
without that capability sweep only their own tenant.
**`POST /api/admin/retention/sweep` is not the loop:** manual sweeps and previews
cover the worker's own tenant only. When bounds are readable, a positive
`older_than` below any written floor returns 400 naming the arm and floor, before deletion. A window shorter than the
tenant value is an allowed operator override, but cannot enable an off arm.

READ: if bounds are unavailable, a positive `older_than` returns 503 before deletion,
including dry runs. Without an override, unread bounds fall back to flags.
`engine.ShardedStore` has no bounds reader: per-tenant windows and floor validation
are unavailable there, policies are not read by retention, and duration overrides
are refused with 503. Selecting or reconciling bounds across shards is deferred.

READ: the additive `windows` response object contains `events`, `completed`, and
`dead_lettered`, each with `on`, `source`, and, when enabled and not overridden, `days`.
It may also report `forever`, `unread` (`bounds` or `policy`), and `refused_days`.
Enabled arms report their actual `cutoff`. An override reports source `override`
and its cutoff, omitting `days` because a duration need not be an integral day.
A dry run only counts rows and does not move the last-run clock.

READ: the 20,000-day saturation limit is a policy choice, checked before date
arithmetic; cutoffs use calendar days in UTC rather than nanosecond multiplication.
It fixes a latent overflow in the existing operator-flag path as well as protecting
tenant and bound inputs. MySQL timestamp(6) begins at 1970-01-01 00:00:01 UTC;
PostgreSQL timestamptz spans 4713 BC to 294276 AD and SQL Server datetimeoffset spans
years 1 to 9999. The day limit keeps release-era automatic cutoffs within these ranges.
Longer windows keep forever. Manual duration overrides retain their existing arithmetic.

UNMEASURED: the extra bounds read, one policy read per tenant per sweep, and tenant
enumeration when all flags are zero have not been benchmarked. A benchmark over
representative tenant counts would measure this cost; the loop still wakes when no
resolved arm deletes anything.

READ (`cmd/cleat-worker/setup.go`): `--retention-days` still deletes a failed
run's event history. A sweep leaves no audit event; see the operator record below.

READ: the first sweep after upgrading removes eligible data that was never removed,
including arms newly enabled by a tenant value. Nothing here is reversible.

## What a sweep records

READ (`engine/*retention_sweep.go`, `cmd/cleat-worker/retention_policy.go`):
`workflow_retention_sweeps` holds one row per `(tenant_id, arm)`. The arms are
`events` (event history and compaction state), `completed`, and `dead_lettered`.
The change feed has its own retention and does not write this record.

READ: `cutoff` is a running maximum. A row means **"rows older than this MAY
have been deleted"**. The record commits before deletion, so it can overstate
what was deleted; it cannot understate the cutoff used by deletion. A shorter
later cutoff cannot lower it. READ, DERIVED from this
ordering: a failed record write stops that arm. The Error log
"could not record the sweep; not deleting" means the arm made no deletion
attempt because its record could not be committed. Apply the migration before
starting the new worker.

READ: `swept_at` identifies the latest record write. `rows_deleted` and
`rows_cleared` (the second events counter) are written after a successful arm,
best effort. NULL means not recorded; zero means recorded and removed nothing.
A crash between deletion and the count write loses the counts, not the cutoff.
A concurrent sweep can also replace `swept_at` before the count UPDATE, losing
the superseded counts; NULL is not evidence of a crash. The counts describe the
latest sweep, whose cutoff may be earlier than the stored running maximum.
They are not an exact count of rows older than the stored cutoff.
UNMEASURED: a real process kill between these statements; a subprocess kill
and a subsequent SQL read would measure it.

READ: this record is **NOT tamper-evident**. A requirement for a tamper-evident
record needs option 2 of the tenant-policy design, a separate decision.
There is no tenant-facing route or API to read it (row 29). The tenant database
role can access its own row, including the operator drop-plan count.
A `cleatctl` reader is not part of this change.

READ: operators query it with SQL. PostgreSQL, using a role subject to RLS:

```sql
SELECT set_config('cleat.tenant_id', '<tenant UUID>', false);
SELECT tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared
FROM workflow_retention_sweeps WHERE tenant_id = '<tenant UUID>' ORDER BY arm;
```

READ: a PostgreSQL role that bypasses RLS can query all tenants. MySQL is
single-tenant; its tenant drop removes the database. MySQL operator SQL:

```sql
SELECT tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared
FROM workflow_retention_sweeps WHERE tenant_id = '<tenant UUID>' ORDER BY arm;
```

READ: SQL Server operator SQL, with tenant context on the same connection:

```sql
EXEC sys.sp_set_session_context @key=N'tenant_id', @value=N'<tenant UUID>';
SELECT tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared
FROM dbo.workflow_retention_sweeps WHERE tenant_id = '<tenant UUID>' ORDER BY arm;
```

READ: stores without `RetentionSweepRecorder`, including `ShardedStore`, log
when unsupported and continue retention without a record.


## `--retention-days` -- what it finds depends on how the workflow stopped

**This section used to say the flag finds nothing to delete, because
`finalize_workflow_status` already purges a workflow's events the moment it
reaches `done` or `failed`. That is true for `done` and WRONG for `failed`,
and the error was about which code path a real failure takes, not about what
the stored procedure does.** `finalize_workflow_status` -- the stored
procedure `FinalizeWorkflowSegment` calls -- ends its `done` branch with

```sql
-- ILLUSTRATION: the engine's finalization procedure.
-- Delete this workflow's events -- they are no longer needed
-- for replay once the workflow has reached a terminal state.
-- This keeps event_history bounded to active workflows only,
-- preventing unbounded table growth that slows per-step INSERTs.
DELETE FROM event_history WHERE workflow_id = p_workflow_id;
```

**A production failure never calls it that way.** `cmd/cleat-worker/setup.go`'s
own comment on `FinalizeWorkflowSegment`'s one production call site says
`finalStatus` there is "only ever 'done' or 'ready' ... never 'failed'" --
the real failure path is `store.FailWorkflow`
(`engine/store_lifecycle.go`), which never calls
`finalize_workflow_status` and purges no event_history at all. Found via
cleat#2038, while grounding cleat#1999's TLA+ model in source; confirmed
empirically by `engine/store_admin_rereplay_test.go`'s
`TestAdminReReplay_ResetsAStoppedWorkflowAndKeepsItsHistory`, which fails a
claimed workflow through `store.FailWorkflow` and asserts a preserved call
event survives.

**cleat#1973: the procedure no longer has a `finalStatus = 'failed'` branch
at all, in `finalize_workflow_status` (`migrations/postgres/003_procedures.sql`,
originally removed by `migrations/postgres/101_the_finalize_procedure_stops_deleting_failed_history.sql`)
and its MySQL/SQL Server equivalents.** It was dead code -- the paragraph
above already establishes nothing ever called it that way -- and was removed
rather than left as a landmine one call-site change could silently
reactivate. Calling `FinalizeWorkflowSegment` with `finalStatus = "failed"`
now returns an error ("unknown final status") instead of purging anything;
`validFinalStatus` (`engine/store_lifecycle.go`) refuses it in Go before a
transaction ever opens. The old "measured: `1 -> 0` both times" claim, which
this section used to cite, came from calling the procedure directly that
way -- a call production never makes and the procedure itself now refuses.

So: a `done` workflow's replay log is purged at finalize, and
`--retention-days` never sees it. A **`failed` workflow's replay log is not**
-- it survives until this sweep removes it, `--retention-days` days later
(default 30, on by default). The same distinction holds in the MySQL and SQL
Server finalize procedures and `FailWorkflow` implementations.

**What this means in practice:**

* Setting `--retention-days` changes how long a **failed** workflow's replay
  detail is kept. For a **done** workflow it changes nothing -- that detail
  is already gone, at finalize, regardless of the flag.
* `cleat_events_deleted_total` is fed by this sweep's event-deletion count.
  On a deployment where workflows only ever succeed, it stays at zero
  permanently, which is expected. On a deployment where workflows fail, it
  moves, and a flat zero there is worth investigating rather than dismissing.
* `cleat_compaction_events_deleted_total` is a **different** counter, fed by
  compaction (`engine/compaction.go`), not by this sweep. Zero there means
  compaction is not running, which is a real signal and should not be
  dismissed. An earlier version of this page named that counter here, which
  told an operator to ignore the one metric of the two that still carries
  information.
* The sweep is **not** inert, on any deployment. It also clears
  `compaction_state`, `compaction_step` and `compacted_at` on the same
  workflows, and that half does real work regardless of status mix. It is
  not currently reflected in any metric.
* `dead_lettered` is the exception: finalize does not purge it and neither does
  this sweep, so those events survive. **`--completed-workflow-retention-days`
  does not collect them either** -- its predicate covers `done`, `failed` and
  `terminated` and excludes `dead_lettered` deliberately, which
  `engine/store_interface.go` and `engine/db.go` both state at the predicate.
  Until cleat#1023 nothing collected them at all.
* `--dead-letter-retention-days` (cleat#1023) is the knob for them, and it is
  **off by default**. That is deliberate rather than an oversight: a
  dead-lettered run is the one an operator most wants to inspect, so deleting
  it destroys exactly the record it was kept for. Set it only when you have
  decided how long you need those runs.

If you need a **done** workflow's replay detail to survive completion, this
is the thing to change, and it is a change to the procedure -- not to the
flag. A **failed** workflow's replay detail already survives until
`--retention-days` removes it; lower the flag if you need it gone sooner, or
disable the flag (`0`) if you need it kept.

**cleat#2038: a swept `failed` workflow can no longer be re-replayed.** If a
`failed` workflow had a call left pending when it stopped (a crash between
dispatch and recording the response -- `[AMBIGUOUS]` on replay), and this
sweep removes its history before an operator resolves that ambiguity, the
workflow's `history_swept_at` column is set at the same time. `ReReplay`
refuses a re-replay of any workflow whose history is empty **and**
`history_swept_at` is set, because it can no longer tell "never made a call"
from "made a call whose outcome was swept" -- silently redispatching in the
second case is the exact defect cleat#1999's TLA+ model
(`specs/CleatDurableCallIntent.tla`) found and traced. There is no recovery
for a workflow already in this state; the only path forward is reprocessing
it as a new run. A `done` workflow can never reach this state: a workflow
only completes to `done` once its function returns, which requires every
call it made to have already resolved.

See cleat#1016, cleat#2038.

## Why the defaults differ

`--retention-days` deletes a workflow's *step-by-step replay log* once the
workflow is terminal. The workflow's outcome -- status, result, error,
`def_name` -- survives untouched in `workflow_instances`. Losing
`event_history` for an old, already-completed workflow costs you replay
detail and audit trail, not the fact that the workflow ran or what it
returned. That is a reasonable thing to do automatically, so it ships on by
default (30 days).

`--completed-workflow-retention-days` deletes the `workflow_instances` row
itself. After it runs, the workflow is gone from `ListWorkflows`, gone from
the admin dashboard, and there is no way to answer "did workflow X run, and
what did it return" ever again. That is a fundamentally more destructive
default to ship silently-on: it is deleting a user-visible record, not a
diagnostic log, and different deployments have very different requirements
here (a payments workflow's outcome may need to be retrivable for years; a
five-times-a-day internal notification workflow may not need to outlive the
week). Finding S2 (nothing ever deleted a completed `workflow_instances`
row, so the table grows forever bounded by lifetime workflow count rather
than active count) is real, but "the table is unbounded" and "silently
deleting user-visible records by default" are different classes of problem,
and only the first one is safe to default into existence. **READ: this flag defaults to 0; an operator flag or tenant value opts the arm in.**

If you enable it, pick a retention window at least as long as your own
audit/compliance/support requirements for "can we look up what a workflow
did." There is no undo.

## What gets deleted, and in what order

For `--completed-workflow-retention-days`, a workflow is eligible once its
status is `done`, `failed`, `terminated` **or `cancelled`** -- all three dialects spell the same
predicate, `engine/retention_predicates.go` -- **and** `completed_at` is older than the cutoff.
`cancelled` is included deliberately, and it is the member that goes missing when this list is
written by hand: an operator who opted into collecting terminated runs expects to collect cancelled
ones too, because both are imposed by a person on a run that did not finish on its own. This
paragraph and the flag's own `--help` text both omitted `cancelled` until 2026-09-25.

`dead_lettered` is deliberately excluded. It has its own lifecycle (workflows
land there after exhausting retries, generally because something needs human
attention) and its own deletion path, `DeleteDeadLetteredWorkflows`, reached by
`--dead-letter-retention-days` -- also off by default, on the same reasoning as
`--completed-workflow-retention-days`: it deletes the record itself, not just the history.

**Until 2026-09-25 this paragraph said `DeleteDeadLetteredWorkflows` "is not wired into any
background loop, so dead-lettered workflows are retained indefinitely regardless of either
retention flag", and that had been false since cleat#1023.** The retention loop is registered and
launched with the flag (`cmd/cleat-worker/setup.go`, `retentionLoop`) and the sweep calls the
method. The claim was worse than stale: this page contradicted *itself*, because the
`--dead-letter-retention-days` section further down describes the flag as working. A reader who
believed the paragraph above would conclude the flag does nothing and stop looking.

**A Go workflow reaches `dead_lettered` only through a SHORT retry policy**, which is worth
knowing before planning around it. The worker's dead-letter branch reads the run's HISTORY
(`endedOnAnExhaustedCall`, `cmd/cleat-worker/setup.go`) -- it tests whether the last durable act
was a call that exhausted its retry policy, and never looks at the error text. It *was* a substring
test for `retries exhausted` until cleat#902, which is why prose describing dead-lettering as "a
non-retryable error" is wrong in the other direction: a plain failure is not dead-lettered at all.
The engine mints that phrase only in its *host-side* retry loop behind the `cleat_call_retry`
import. Which retry policies reach that loop
is a threshold, not a given:

| policy's worst-case total backoff | path | dead-letterable | backoff survives a worker loss |
|---|---|---|---|
| within `cleat.hostRetryBudget` (60s) | host loop, one segment, worker held | **yes** | **no** |
| beyond it | SDK loop, one segment per backoff, suspends between | no | yes |

**That last column is a decision, taken 2026-09-10 (cleat#1111), and not a consequence anyone
should plan around changing.** A retry backoff on the host path is **worker-local state**: it is a
`time.After` in the worker's memory, so a worker lost mid-backoff discards the remaining wait and
the reclaimed run retries as soon as the reaper releases it. Measured on the port harness with a
20s policy: an uninterrupted gap between attempts is 19.6s, and the same gap across a worker kill
is 11.4s — which is the reaper's latency, not the policy's interval.

The alternative was to make the wait durable on both paths, and it was declined. Re-waiting the
full interval would make a crash cost the run more than the outage that caused it: the reclaim
delay is already unplanned latency the policy never asked for, and adding the untaken remainder on
top compounds it. A backoff spaces attempts against a dependency; it is not a guarantee about
elapsed time, and the host path does not offer one.

**What this means for `--host-retry-budget`, and it is the part worth carrying:** that flag is
documented as a worker-slot economics control — how much backoff may be spent holding a slot — and
it is *also* the boundary at which this property changes. An operator lowering it to free slots
sooner moves policies onto the SDK path, where the wait becomes durable; raising it moves them onto
the host path, where a crash discards it. Neither direction is wrong, and neither is announced.

Two tests pin which path a policy takes — `TestAShortRetryPolicyRunsOnTheHostInOneSegment` and
`TestALongRetryPolicySuspendsInsteadOfHoldingTheWorker` in `engine/retry_backoff_test.go`. Neither
asserts the crash behaviour, which needs a killed worker; that is covered on the port side.

**A separate defect lives on this same path and is NOT covered by the decision above:** the host
loop records no event for a failed attempt, so a reclaimed run restarts the policy from attempt one
and re-spends `MaxAttempts`. Measured: a 3-attempt policy made **4** calls across a crash, against
3 for the same policy uninterrupted. Losing the *wait* was chosen; exceeding the caller's attempt
bound was not. See cleat#1145.

So a workflow retrying three times a few seconds apart can be dead-lettered; the same workflow
retrying three times an hour apart cannot, because its terminal error carries the SDK loop's own
message (`retry exhausted after N attempts`) rather than the host's. That is a real gap and it is
recorded as one — see IMPROVEMENT-PLAN.md §3.88 — but it is no longer "nothing on this SDK gets
here", which is what this paragraph said before the host loop was wired.

**Both SDKs behave this way as of 2026-09-03.** Rust used to take the host path for *any* policy
— `HostCalls::cleat_call_with_retry` called the import directly with no threshold — so a
long-backoff Rust policy was dead-letterable where the Go equivalent was not, and held a worker
for the length of its backoff. It now applies the same threshold, so the table above is the whole
story rather than the Go half of it.

Since §3.94 step 4 neither SDK carries the threshold at all: the **host** applies the tenant's
budget (`--host-retry-budget` as the operator's ceiling, `tenant_settings.host_retry_budget_ms`
to lower it) and refuses a policy that exceeds it with `callErrorCode` 6, `RetryPolicyTooLong`.
The refusal makes no call and records no event, so the guest falls back to its suspending loop
from attempt 1. Two SDK constants that had to be held equal by a test scraping one language's
source from the other are now one value, resolved per tenant.

`HostCalls::cleat_call_with_host_retry` (Rust) and `HostCallsImpl.DurableCallWithRetry` (Go) are
the explicit forms: they demand the host loop whatever the policy's length, and a workflow using
either is dead-letterable regardless.

Measured by `engine.TestAShortRetryPolicyRunsOnTheHostInOneSegment` and
`engine.TestALongRetryPolicySuspendsInsteadOfHoldingTheWorker`, which assert the two sides of the
threshold. Re-derive the wiring with

    grep -c '"cleat_call_retry", "DurableCallWithOptions"' wasm/usage.go   # 1

which is the entry that makes the host branch reachable at all; without it every Go retry policy
takes the SDK path regardless of length.

Within one batch (bounded to 10,000 workflow IDs, to avoid a single
long-running transaction against a table that can be millions of rows deep):

1. Select up to 10,000 eligible workflow IDs.
2. Delete `event_history` rows for those IDs.
3. Delete the `workflow_instances` rows themselves.
4. Commit. Repeat until a batch selects zero rows.

Step 2 is not optional and not everywhere a genuine no-op:

- **PostgreSQL**: `event_history` has no foreign key back to
  `workflow_instances` at all. `migrations/postgres/003_procedures.sql` drops
  it deliberately, because `finalize_workflow_status()` already deletes a
  `done` workflow's events itself when it reaches that status. (Not
  `failed` too, despite this section's own history -- see cleat#2038 above.
  A `failed` workflow's events are gone by the time
  `--completed-workflow-retention-days` looks only if `--retention-days`
  already swept them.) But `TerminateWorkflow` (the path to `terminated`)
  does **not** call `finalize_workflow_status`, so a force-terminated
  workflow's events are not
  guaranteed to be gone by the time this runs, and would be orphaned forever
  the moment its `workflow_instances` row disappeared. PostgresStore deletes
  `event_history` explicitly, in the same transaction, for exactly this
  reason.
- **MySQL and SQL Server**: both still declare `event_history`'s FK
  `ON DELETE CASCADE`, so step 2 happens automatically when step 3 runs.
  Nothing extra is needed, and nothing extra is done.

The four other child tables (`workflow_signals`, `workflow_promises`,
`concurrency_keys`, `workflow_update_requests`) cascade on every dialect, so
they need no explicit handling anywhere.

Both sweeps run tenant-scoped (this worker's own tenant) and, on PostgreSQL,
inside `beginTxWithRLS`. `workflow_instances` carries
`FORCE ROW LEVEL SECURITY` with a fail-closed policy
(`cleat.assert_tenant_set()`); a plain-pool `DELETE` issued by a role that is
neither a superuser nor the table owner -- the shape `cleat_app` has in
production -- does not silently affect zero rows, it raises
`cleat.tenant_id is not set` and the whole call errors. The store methods
already handle this; nothing in this doc requires operator action, it is
here so a future change to these methods does not reintroduce the old
plain-pool bug (see `engine/completed_workflows_rls_test.go`, which asserts
this against a real non-superuser role).

## Metrics

`cleat_events_deleted_total` (pre-existing) counts `event_history` rows
deleted by `--retention-days`.

`cleat_workflows_purged_total` counts `workflow_instances` rows deleted by
`--completed-workflow-retention-days`. Both are `Int64Counter`s scraped like
any other `cleat_*` metric on `/metrics`; a flat line at zero on a worker
with the corresponding flag enabled and terminal workflows older than the
cutoff means the sweep is not doing anything, not that there is nothing to
do -- check the worker log for `retention: error deleting ...` first.

`cleat_retention_last_run_timestamp` (pre-existing, shared by both sweeps)
is a Unix-seconds gauge set at the end of every loop iteration, regardless of
whether either sweep found anything to delete. Use it to alert on the loop
itself having stopped running (e.g. `time() - cleat_retention_last_run_timestamp
> 2 * 86400`), independent of whether it is finding work.

## Indexes

See `idx_instances_terminal_completed`, `idx_instances_tenant_status_created`
and `idx_instances_error_msg_trgm` (`migrations/postgres/001_schema.sql`,
originally added by `migrations/postgres/033_completed_workflow_retention_indexes.sql`)
and the MySQL/SQL Server equivalents for the indexes that support both the
retention queries above and the admin dashboard's `ListWorkflows` filters.
033's own (now-folded-in) comments explain which `ListWorkflows` query shapes are
indexed, which are deliberately left unindexed, and why -- in short: the
`status` filter and the dedicated `ErrorContains` filter are indexed;
free-text substring search across JSONB `input`/`result` columns (the
general "Search" box) is not, because no index configuration makes that
query fast while it also matches against those two unindexed columns in the
same `OR` -- the fix there is to narrow the query, not add an index, and is
out of scope for this change.
