# The change feed: `GET /api/workflows/changes`

**Served on PostgreSQL, off until a database administrator switches it on** (cleat#4553). On MySQL every piece is now merged: the producers, the read method, the retention sweeper, the retention setter and `reset-epoch` (cleat#4553). **The switch still ships off on MySQL**, so a MySQL deployment answers `409 change_feed_disabled` until an administrator switches it on (READ: the route's type assertion on `engine.ChangeFeedReader` and `writeChangeFeedReadError`; MEASURED at the store by `TestADisabledMySQLFeedRefusesEveryRead`). `tiers.yaml` does not list MySQL for the feed (READ at its `change-feed` entry), and this page does not grant it; what is and is not measured on MySQL is on [the operations page](../operations/change-feed.md#mysql). On SQL Server every piece is now merged too: the producers (migrations 026 and 031), the read method, the sweeper and the retention setter and `reset-epoch` (migration 032). **The switch still ships off there**, so a SQL Server deployment answers `409 change_feed_disabled` until an administrator switches it on (READ: the same type assertion and `writeChangeFeedReadError`; MEASURED at the store by `TestADisabledSQLServerFeedRefusesEveryRead`). `tiers.yaml` lists SQL Server as not supported for the feed (READ at its `change-feed` entry, `SUPPORTED on postgres … NOT on mysql, sql server or a sharded worker`), and this page does not grant it; what is and is not measured on SQL Server is on [the operations page](../operations/change-feed.md#sql-server). The SQL Server rules below say what the read does so they can be reviewed. Only a sharded worker answers `501`. This page is what a consumer may rely on; each claim names the test that shows it, or says it is read from the code or not measured. The design is `docs/design/change-feed.md`; switching the feed on and what writes it is `docs/operations/change-feed.md`.

This release serves the read with an optional long-poll (`wait`, below): without it a consumer polls; with it the worker holds the request until there is something to answer or the bound passes. Server-sent events are a later slice of cleat#4553 and are not in this page. Rows are deleted after the feed's retention (7 days by default, a proposal that is not derived from any measurement; an operator sets it with `cleatctl change-feed set-retention`), and a cursor older than that answers `410`.

## The request

    GET /api/workflows/changes?def_name=<name>&after=<cursor|latest>&limit=<n>[&redact=true]

| parameter | meaning |
|---|---|
| `def_name` | **Required.** The definition whose runs to read. Absent: `400`. |
| `after` | **Required.** `latest` to start (the cursor of "now"), or the `next` of the previous page, unchanged. Absent: `400`; there is no "from the beginning", because the feed holds only what has changed since it was switched on. |
| `limit` | Rows per page. Default 100, a value below 1 or not a number keeps the default, a value over 1000 is 1000 (READ: the same rule as the run list, `handleWorkflowsList`; MEASURED by `TestTheChangeFeedRouteRefusesWhatItCannotHonour`). |
| `redact=true` | Pass each state value through `engine.Redact`, as `/query` does (MEASURED by `TestTheChangeFeedRouteRedactsLikeTheQueryRoute`). |
| `wait` | Milliseconds to hold the request for, 0 to 30000. Absent or `0` reads once and does not wait. A value that is not an integer in that range is `400` (MEASURED by `TestABadChangeFeedWaitIs400AndLatestNeverWaits`). `after=latest` **never waits**, whatever `wait` says: it answers the position at once (MEASURED by the same test). |

The route is `/api/workflows/changes`, registered before `/api/workflows/{id}`, so `changes` is never read as a run id. `/api/workflows/changes/terminal` still reaches the run routes (MEASURED by `TestChangesIsNotARunID`).

## The response

```json
{
  "changes": [
    {"run_id": "r-17", "change_seq": 3, "state_version": 2, "status": "running",
     "created_at": "2026-12-02T09:00:00Z", "changed_at": "2026-12-02T09:00:41Z",
     "kind": "changed", "state": {"stage": "review"}}
  ],
  "next": "<opaque cursor>"
}
```

* `changes` is an array, **never `null`**, and `next` is always present, including on an empty page (MEASURED by `TestTheCursorTheRouteIssuesIsAcceptedBack`).
* `kind` is `created`, `changed` or `deleted`. A `deleted` row (a tombstone) has `status: null` and `state: null`.
* `state` is the run's published state. On PostgreSQL it is **opened** (decrypted) the way `/query` opens it: a sealed deployment returns the plaintext to an authorised key, and the feed's copy is byte-for-byte what `/query` returns for the same run (MEASURED by `TestASealedChangeFeedRowIsByteEqualToTheQueryRead` and, at the store, `TestASealedFeedRowOpensToWhatTheQueryReadReturns`). A run that has published nothing has `state: {}`, as `/query` answers it (MEASURED by `TestTheConsumerRuleOnChangeSeq`). **On MySQL nothing is sealed.** The state is stored as the run's JSON and decoded the way MySQL's `/query` decodes it, with no decrypt step (READ: `ListQueryState` and `ReadChanges` both call `decodeQueryState`, `engine/mysql_store.go`, `engine/mysql_change_feed_read.go`). The sealed tests above are PostgreSQL's.
* `state_unreadable: true` appears **only** on a row whose stored state would not open (a key that is gone, or a damaged value). The row is delivered with `state: null` and its `change_seq`, `kind` and `status`, and is never skipped (MEASURED by `TestAnUnreadableFeedRowIsMarkedOnTheWire` and `TestAFeedRowThatWillNotOpenIsDeliveredMarkedAndTheNextRowIsReachable`). The projection of that run is stale until an operator restores the key; re-read the run with `/query` afterwards. On MySQL a stored value that is not a JSON object is delivered marked the same way (MEASURED by `TestAMySQLFeedRowThatWillNotOpenIsDeliveredMarked`).
* A page is cut when its states reach the same byte budget a run list uses (`maxListedStateBytes`), after at least one row; `next` is then the last row returned, so nothing is skipped (MEASURED by `TestAFeedPageIsCutAtTheStateBudgetWhileScanning`; MySQL: `TestAMySQLFeedPageIsCutAtTheStateBudget`).

Nothing the route writes to a log contains a state, a cursor or a key (MEASURED for the sentinel and the cursors by `TestASealedChangeFeedRowIsByteEqualToTheQueryRead`).

## Waiting for a change

With `wait=<ms>` and a cursor, the worker reads once and, if the page has rows, answers it at once. Otherwise it holds the request and re-reads the feed on a timer (10 ms backing off to 100 ms), until one of these happens:

* **A page has rows.** `200` with the page, as soon as a change commits — not at the bound (MEASURED by `TestAChangeFeedWaitAnswersAsSoonAsAChangeCommits` on a store double, and by `TestAChangeFeedWaitAnswersWhenARunStarts` against a real PostgreSQL, where a run starts during the wait).
* **The bound passes.** `200` with an **empty `changes` array and the last read's `next`**. `next` means exactly what it means on any other page (the rule below, never below `after`), so a consumer that resumes from it misses nothing (MEASURED by `TestAChangeFeedWaitWithNoChangeAnswersTheEmptyPageAtTheBound`, which also asserts the answer is not early and the store was polled more than once).
* **The worker is already holding as many feed waits as it allows.** `429`, `Retry-After: 1`, and body `{"detail":"change_feed_waiters_exceeded"}`. The cap is per worker, not per tenant, and is finite (256 by default, a guess as a number though its cost is measured; see the operations page). The slot is taken only by a request that will hold — a `wait=0` read and an `after=latest` read take none — and is released when the client leaves (MEASURED by `TestTheChangeFeedWaitCapIsItsOwn`).
* **The feed is switched off, its epoch is reset, or the cursor expires mid-wait.** The next poll answers the same `409` / `410` the immediate read would, not the bound's empty page: an epoch change, a reset or a switch-off ends the wait at the next poll (MEASURED by `TestAChangeFeedWaitAnswersAnEpochChangeAtTheNextPoll`).
* **The client goes away.** The worker stops polling and releases the slot (MEASURED by `TestTheChangeFeedWaitCapIsItsOwn`, the freed-slot case).

A waiter reads only its own tenant's feed: another tenant's change neither wakes it nor appears in its answer (MEASURED by `TestAChangeFeedWaitIsNotWokenByAnotherTenantsChange`, with the same fixture as the writing tenant as the known-positive). Nothing wakes an HTTP request when a change commits: every poll is a full feed read, so a long wait costs database work per poll. The measured cost — 1.43 % of one worker core at 1 event/s per consumer, 3.03 % at 10/s, 11.98 % at 100/s (so a 10 %-of-one-core share is crossed near 80 events/s per consumer), and a pool exhausted at 64 idle waiters — is in [the operations page](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost) (MEASURED on PostgreSQL, one machine, 2026-12-03). The MySQL poll is a different statement, and its cost is UNMEASURED.

A consumer loop with a wait:

```python
cursor = read("latest")["next"]          # "now": take a cursor, then wait from it
while True:
    page = get(f"?def_name={name}&after={cursor}&wait=30000")   # 429 -> sleep 1s and retry
    cursor = page["next"]
    for row in page["changes"]:
        apply(row)
    # An empty page means the bound passed with nothing new: ask again.
```

## The cursor, and what `next` is

A cursor is opaque. Pass it back unchanged. It is bound to the feed's epoch, to the tenant and to the definition, so a cursor from another definition or tenant is `400` (MEASURED by `TestTheChangeFeedRouteRefusesWhatItCannotHonour`), and one from another epoch is `410`.

`next` is computed by two rules (design sections 4 and 7; MEASURED by the tests named):

1. **A page cut by `limit` or by the byte budget:** `next` is the position of the **last row returned** (`TestAPageCutByLimitResumesAtItsLastRow`).
2. **Any other page, and `latest`, on PostgreSQL:** `next` is the **bound**, the lowest transaction id still open anywhere on the database server. It never passes a transaction that has not committed, so a row committed late by an older transaction is delivered, not skipped (`TestAFeedReadIsHeldBackByAnOpenTransactionThatHoldsAnXid`, `TestARowWhosePositionIsLowerAndCommitsLastIsStillDelivered`, `TestACommitBetweenThePageAndTheBoundIsNotSkipped`). The bound is read in the same statement as the rows.

   **On MySQL:** `next` is the feed's counter (`change_feed_counter.pos`) as committed when the read ran, never below `after`. There is no visibility bound. A writer takes its position under the counter row's lock and holds that lock until it commits, so every position at or below the committed counter belongs to a committed transaction. A row taken by a writer still open is above the counter the read sees (the mechanism is READ from migration 018's trigger and inferred from InnoDB row locking; the behaviour is MEASURED by `TestAMySQLFeedRowCommittedAfterALatestCursorIsDelivered` and `TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow`). The read runs at `READ COMMITTED` whatever the server's default isolation, because under `READ UNCOMMITTED` it would see an open writer's position and could skip a row (MEASURED by `TestTheMySQLFeedReadIsPinnedAboveReadUncommitted`).

On PostgreSQL, a **long-running transaction anywhere on the server, in any database, holds the bound back**, and so holds every consumer's page back until it ends (MEASURED, with the holder in the same database and in another one, by `TestAFeedReadIsHeldBackByAnOpenTransactionThatHoldsAnXid`). A consumer sees an empty page with an unchanged `next`, not an error.

**On MySQL an open transaction holds nothing back unless it has written a feed row.** One that has written a feed row holds the counter row's lock: other writers wait on it, while the read returns at once without that row (MEASURED by `TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow`). An open transaction that has written no feed row holds back neither writers nor the read (MEASURED by the same test, subtest "an open transaction that emits nothing holds nothing back").

A cursor the feed issued is never expired at the moment it is issued, even on an idle database: `after=latest` and an immediate second poll return `200` with an empty page (MEASURED by `TestAnIdleDatabaseAnswersALatestCursorWithAnEmptyPage` and `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). **Once the retention sweep has passed a cursor's position, that cursor answers `410`** (MEASURED by `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). This holds for a database that has not been restored from a backup: see the restore paragraph below.

## The consumer rule

Delivery is **at least once, and on PostgreSQL a run's changes can arrive out of order**: two transactions on one run can commit in the opposite order of their transaction ids, so the feed can deliver `change_seq` 5 before 4 (MEASURED by `TestAnInvertedPairOnOneRunConvergesToTheLaterChange`). The rule is on `change_seq`, a per-run counter that moves on every change, **a status-only change included**, where `state_version` moves only when the published state does (MEASURED by `TestTheConsumerRuleOnChangeSeq`). A consumer that keyed on `state_version` alone ends on the earlier change in the inversion case, and the test shows the two rules ending differently. **On MySQL a run's changes arrive in `change_seq` order** (MEASURED by `TestOneRunsChangesArriveInCounterOrderOnMySQL`), because a writer's position is taken under the counter's lock and held until it commits, so positions are committed in position order. The rule below is the same on both dialects. Apply it on MySQL too: a consumer written against MySQL's order breaks on PostgreSQL.

A consumer applies each row of a run like this:

```python
from datetime import timedelta
WINDOW = timedelta(days=7)   # no longer than the feed's retention (cleatctl change-feed set-retention)

proj = {}    # run_id -> {"change_seq", "status", "state"}
gone = {}    # run_id -> (change_seq, changed_at) of the tombstone that removed it

def apply(row):                 # changed_at parsed to a datetime
    run, seq, at = row["run_id"], row["change_seq"], row["changed_at"]
    if row["kind"] == "deleted":
        proj.pop(run, None)                     # unconditional: no state_version, no comparison
        if run not in gone or seq > gone[run][0] or at - gone[run][1] > WINDOW:
            gone[run] = (seq, at)               # a record older than WINDOW is an earlier incarnation of a reused id
        return
    if run in gone:                             # a created row is compared like any other (cleat#4720)
        tomb_seq, tomb_at = gone[run]
        if seq < tomb_seq and at - tomb_at <= WINDOW:
            return                              # older than the tombstone: the run stays removed
        del gone[run]                           # past the tombstone, or past WINDOW: the run id lives again
    if run in proj and seq <= proj[run]["change_seq"]:
        return                                  # an older or repeated change, a created row included
    proj[run] = row                             # the later change wins, whatever order it arrived in

def prune(now):                                 # now: the latest delivered changed_at, so one clock
    for run in [r for r, (_, t) in gone.items() if now - t > WINDOW]:
        del gone[run]                           # bounds the records' storage; apply does not need it
```

* A deletion is applied without any comparison (MEASURED by `TestTheConsumerRuleOnChangeSeq`, subtest "a deletion is applied unconditionally and carries no state").
* On PostgreSQL, a `created` row is compared by `change_seq` like any other row, and the feed can deliver it after a later change of its own run. A transaction that wrote something else first holds the lower transaction id and then changes the run once its creation has committed: the feed delivered the run's `changed` row at `change_seq` 2 (transaction id 772) before its `created` row at `change_seq` 1 (transaction id 773), and the `created` row's `changed_at` was 3.8 ms after the `changed` row's. MEASURED by `TestACreatedRowDeliveredAfterALaterChangeDoesNotMoveTheRunBack` on 2026-12-09, which builds exactly that interleaving against PostgreSQL 16 and fails a consumer that applies the `created` row without comparing it. Re-derive with `go test ./engine/ -run '^TestACreatedRowDelivered' -count=1 -v`, with a PostgreSQL DSN set. Whether an engine write path produces it: none identified (READ, not measured). The search was bounded and did not read every transaction site in the store: the ones that write and later update or delete runs chosen by a predicate, where they could meet a run created inside their own lifetime, were the retention delete batches select first and delete runs older than a cutoff, the parent-close cascade runs each step in its own transaction on the ids its first statement returned, and re-replay changes one named run. The rule does not depend on that result: any writer can do it, an operator's SQL or a library caller's multi-statement transaction included. On MySQL, where order is commit order, the inversion cannot occur (UNMEASURED, inferred from migration 018).
* A change that arrives after its run's tombstone, with a lower `change_seq`, does not bring the run back (MEASURED by the same subtest of `TestTheConsumerRuleOnChangeSeq`), and neither does a `created` row. The feed delivered a tombstone (`change_seq` 2) before its run's `created` row (`change_seq` 1), and a consumer that applies a `created` row without comparing it brought the deleted run back (MEASURED by `TestACreatedRowDeliveredAfterItsRunsTombstoneDoesNotBringItBack`; the `created` row's `changed_at` was 3.5 ms after the tombstone's). A row **past** the tombstone, with a higher `change_seq` or a `changed_at` more than `WINDOW` after it, is applied and clears the record (MEASURED at the consumer with constructed rows by `TestTheConsumerRuleOnChangeSeq` and `TestTheReferenceConsumerClearsATombstoneRecordOnlyPastItOrPastItsWindow`). The tombstone's `created_at` was null in that measurement (the stored `run_created_at` was NULL), so a `created` row cannot be told from a stale one by comparing it with the run's creation time. Design section 5 states the same rule.
* The consumer keeps one `(change_seq, changed_at)` record per deleted run until a row past it, a resync or `WINDOW` clears it, and `prune` drops the ones older than `WINDOW` (the page's own code, MEASURED by `TestTheReferenceConsumerClearsATombstoneRecordOnlyPastItOrPastItsWindow`). **Why the record expires.** A run id the engine creates is generated, and every caller in `cmd/` and `engine/` passes none, so a reused id comes only from a library caller of `StartNewRun` or `StartChildWorkflowAtomic` that supplies one (READ). Such a run restarts at `change_seq` 1 once the sweeper has removed its tombstone's head, which it does only after the retention (READ). A consumer that compares a `created` row against the record by `change_seq` alone, with no window, drops that run's rows silently and with no `410` (MEASURED at the consumer with constructed rows: the test's "past the window" case fails without the window). `WINDOW` no longer than the retention clears it (INFERRED, UNMEASURED end to end). **Two limits**, both INFERRED and UNMEASURED: a deleting transaction that ran longer than `WINDOW` can let a stale row through, because the stale row's `changed_at` is at most that transaction's duration after the tombstone's; and the feed does not tell the consumer its retention, so an operator who shortens the retention below the consumer's `WINDOW` reopens the silent drop for a reused id.

## Errors

| status | `detail` | meaning |
|---|---|---|
| `400` | | A missing or malformed parameter, a cursor this server did not issue, or one issued for another definition or tenant. |
| `404` | | The definition does not exist **or is internal**: the same bytes for both (MEASURED by `TestAnAbsentAndAnInternalDefinitionAreTheSame404`), so the route is not a way to learn which names exist. A consumer that was reading a name and now gets `404` can read none of its runs (every version was purged, which the database refuses while any run of it exists, or the definition was made internal); it drops that name's projection. READ: `PurgeWorkflowDef`, `engine/store_deployment.go`, and the tombstone trigger, migration 016; INFERRED, not measured. |
| `409` | `change_feed_disabled` | The feed is switched off for this database (MEASURED by `TestADisabledFeedRefusesEveryRead`, `TestTheChangeFeedRouteMapsDisabledAndExpired`; MySQL, at the store: `TestADisabledMySQLFeedRefusesEveryRead`; SQL Server, at the store: `TestADisabledSQLServerFeedRefusesEveryRead`). |
| `410` | `change_feed_cursor_expired` | **Resync** (below). Every case: (1) the cursor is from another epoch (the feed was switched off and on, or the database server was replaced); (2) it is ahead of the feed's high-water mark; (3) **it is below the tenant's low-water mark**: the retention sweep deleted rows at or past its position (MEASURED by `TestASweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired` and `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). A cursor **equal to** the high-water mark is accepted, one above it is `410` (MEASURED by `TestACursorAtTheHighWaterIsReadAndOneAboveIsExpired`); a cursor **at** the low-water mark is accepted, because it has consumed the row there. The mark is per tenant and not per definition, so a definition whose own rows were never swept can still get `410`: that errs toward a `410`, never toward a silent skip. On MySQL and on SQL Server a cursor with a nonzero second component is also `410` (SQL Server: READ, the `Seq != 0` test in `engine/mssql_change_feed_read.go`; not separately measured), and the same three cases are MEASURED at the store by `TestAMySQLFeedCursorFromAnotherEpochIsExpired`, `TestAnIdleMySQLFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired` and `TestAMySQLCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot` (the mark there is seeded by SQL), and, after a real MySQL sweep, by `TestAMySQLSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`. A MySQL `reset-epoch` makes every old cursor `410` (the epoch case, MEASURED by `TestResettingTheMySQLEpochEmptiesTheFeedAndKeepsTheSwitch`). On SQL Server the below-the-mark case is MEASURED after a real sweep by `TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`, and a SQL Server `reset-epoch` makes every old cursor `410` (the epoch case, MEASURED by `TestResettingTheSQLServerEpochEmptiesTheFeedAndKeepsTheSwitch`). |
| `501` | | The store cannot read the feed: a sharded worker (MEASURED by `TestAShardedWorkerIsRefusedWith501`). A MySQL or SQL Server store implements the read and answers `409` while its switch is off (READ). |

## SQL Server rules

SQL Server has its tables and switch (migration 026), its trigger (031), the read method (`engine/mssql_change_feed_read.go`), its sweeper (`engine/mssql_change_feed_sweep.go`) and its retention setter and `reset-epoch` (032). **The switch ships off, and this page does not say the dialect is supported** (`tiers.yaml` grants that). Each line below carries its status: READ (in code or a document, not run), MEASURED (a test of this change ran it, on a SQL Server 2022 container, the pinned CI image) or UNMEASURED.

* **The position** is the row's `rowversion`, read as `CONVERT(bigint, pos)` and carried in the cursor as `x` with `s` always `0`, exactly the MySQL shape, so the cursor's encoding did not change and a PostgreSQL cursor still decodes (MEASURED by `TestASQLServerShapedCursorRoundTripsAndAPostgreSQLCursorStillDecodes`). That the bigint preserves the rowversion's order is INFERRED from the type (stored most significant byte first); the tests below depend on it and would fail if it did not hold on this server, but no test asserts it alone.
* **The bound and the order of the two statements** (design section 4, INFERRED from SQL Server documentation). A read first runs `SELECT MIN_ACTIVE_ROWVERSION()` alone, then reads the page with `pos > cursor AND pos < bound` using that value, and `next` is `bound - 1` unless a full or budget-cut page ends earlier. A row committed late by a transaction with an older position is delivered (MEASURED by `TestASQLServerFeedRowCommittedOutOfPositionOrderIsDelivered` and `TestASQLServerLatestCursorTakenBesideAnOpenEmitterDeliversItsRow`), an open emitting transaction holds the page back (MEASURED by `TestAnOpenSQLServerEmitterHoldsThePageBack`), and the bound is read before the page (MEASURED by `TestTheSQLServerFeedReadsItsBoundBeforeItsPage`, which commits a writer between the two statements). All four run with `READ_COMMITTED_SNAPSHOT` off and on. **The width of the race window that reading both in one statement would leave open is UNMEASURED.**
* **One run's changes arrive in order**, change `n` then `n+1`; there is no PostgreSQL inversion (MEASURED by `TestOneRunsChangesArriveInPositionOrderOnSQLServer`).
* **A cursor strictly above `@@DBTS` is `410`; the cursor the feed itself issued on an idle database is not** (MEASURED by `TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired`). **A cursor strictly below the tenant's low-water mark is `410`, one at it is not** (MEASURED by `TestASQLServerCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot`; the mark there is seeded by SQL; after a real sweep the same case is MEASURED by `TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`).
* **What the read does beside an open transaction, with `READ_COMMITTED_SNAPSHOT` off** (MEASURED 2026-12-08, one run each, with the page statement's `FORCESEEK` hint, whose plan was an Index Seek on `ix_workflow_changes_poll` plus key lookups on `pk_workflow_changes`): a page read and an `after=latest` read RETURN while a transaction that has emitted a row of the same definition, of another definition of the same tenant, or of another tenant is open. Under `READ_COMMITTED_SNAPSHOT` on the read takes no shared locks (INFERRED from the setting's semantics; the RCSI-on arms of the position tests ran and returned). `docs/reference/database-backends.md` section 8.5 recommends enabling it and `docs/schema-partitioning-design.md` Decision 5 records that the production target has it on (both READ). **Two writers that both emit, with it off, wait on each other**: the second emitting `UPDATE` hung while the first transaction was open (observed once; which lock is UNMEASURED).
* **Nothing is sealed on SQL Server**, so a row's state is read as stored: no digest and no sealed round trip.
* **The epoch** is the hash of `change_feed_meta.epoch` and `recovery_fork_guid` from `sys.database_recovery_status`, read on every read. The probe has four outcomes: allowed; refused (SQL Server error 229, 262, 297 or 300: READ from the documentation, and only 229 is MEASURED, by a `DENY` in a scratch database); no row visible to the login; `recovery_fork_guid` NULL. **The last three fall back to the feed's own UUID alone, a restore is not detected, and the restore runbook must run `reset-epoch`** (`admin.change_feed_reset_epoch`, since migration 032; a restore itself is UNMEASURED). The branch is logged once per connection pool per branch (READ: `changeFeedProbeLogged`), not once per worker, because tenant pools are reaped and reopened. **MEASURED** (`TestTheSQLServerEpochProbeUnderTheApplicationRole`): on a fresh database both `sa` and a member of `cleat_app_role` are allowed (the test logs `branch="allowed"` for both). Whether a restore changes `recovery_fork_guid` is **INFERRED and UNMEASURED**: no test here backs up and restores a database. What would measure it: a backup, a restore, and a cursor compared across the two.
* **What this change did not measure on SQL Server:** `wait` (the long-poll reads through the same method; UNMEASURED), the route against a real SQL Server worker (the route tests use a store double; READ that they are store-independent), and the pooled cost of a poll.

## Resync

On a `410`:

1. `GET /api/workflows/changes?def_name=…&after=latest` and keep the `next` it returns. Take it **first**, so nothing that changes while you list is missed.
2. Read the definition's runs with `GET /api/workflows?def_name=…&include=state`, and build a fresh projection from them, or mark-and-sweep the existing one (delete what the list no longer holds).
3. Seed each run with `change_seq = 0` and the `state_version` the list gave (design section 6, step 3).
4. Consume from the kept `next`.

The long form, with the reason for each step, is "Resync after a `410`" in `docs/operations/change-feed.md`.

**Replace the stored `change_seq` of every run, not just the state.** The remedy below empties the feed's bookkeeping, so a run's `change_seq` can restart lower than the one the consumer holds, and a consumer that kept its old value would ignore every change until the new counter passed it (INFERRED from migrations 015 and 016, which truncate `workflow_change_heads`; not measured).

## The epoch, and a restore

On PostgreSQL the epoch is the feed's own identifier combined with the database server's identity (system identifier and timeline), computed on every read. A cursor from another epoch is `410`, so a feed moved to another server, or a server promoted to a new timeline, makes consumers resync (the cursor binding: MEASURED by `TestACursorFromAnEarlierEpochIsExpired`, for the switch off and on).

* The server identity is read with `pg_control_system()` and `pg_control_checkpoint()`. **MEASURED** (`TestTheEpochProbeUnderTheApplicationRole`): a login that is a member of `cleat_app` and nothing else is allowed to read both on the PostgreSQL 16 server tested. Where a managed service refuses them (SQLSTATE `42501`), the epoch is the feed's own identifier alone, and **a restore is not detected**. The refused branch is exercised in the same test by revoking the privilege in a scratch database, and the two branches compute different epochs.
* Each worker logs `change feed epoch probe: allowed` or `change feed epoch probe: refused (42501) …` at Info when its probe changes (once for a pool in steady state). **Every worker serving one database must read the probe under the same privilege.** Two workers on one database, one allowed and one refused, compute two different epochs, and a consumer behind a load balancer gets `410` whenever consecutive polls land on different kinds of worker, for as long as the mix lasts (INFERRED from the two epochs differing, which is measured; the loop itself is not measured).
* The timeline comes from the last checkpoint, so it can lag a promotion until the next checkpoint, and a second `410` may follow it (INFERRED; not measured).

**On MySQL:**

* The epoch is the hash of `change_feed_switch.epoch` and `@@server_uuid`, read on every read.
* A login with the grant shape of `cleat_app` (`deploy/mysql/900-app-role.sh`: per-object grants, no global privilege) reads `@@server_uuid` (MEASURED by `TestTheMySQLEpochProbeUnderTheApplicationRolesGrantShape`, MySQL 8.4.13). The deployed `cleat_app` is UNMEASURED.
* If the probe is refused (MySQL error 1142 or 1227), the epoch is the feed's own UUID alone, a restore is not detected, and the worker logs `change feed epoch probe: refused (MySQL error <n>) …` once per pool (MEASURED by the same test, with both codes produced by substituted statements). Which code a real refusal of `@@server_uuid` returns is UNMEASURED: the server tested refuses it to no login.
* A failover to a server with another `server_uuid` answers every cursor `410` (UNMEASURED, inferred). A restore onto the same server is not detected (UNMEASURED, inferred).
* **Read the feed from the primary.** `@@server_uuid` and the counter come from whichever server answers the statement. A read/write-splitting proxy or a replica-routed pool changes the epoch between polls, so a consumer loops on `410`. A lagging replica returns a counter below a cursor the primary issued, which is also `410` (UNMEASURED, inferred from the code).
* `reset-epoch` exists on MySQL (`cleatctl change-feed reset-epoch`, migration 021). After a restore, run it: a MySQL restore is **not measured** (the restore tests are PostgreSQL's).

**(PostgreSQL's) A restore is detected, and a resync after it is not yet safe.** This release does not empty the feed's tables when it detects a changed epoch (that is a later slice), so rows restored from the old server can become visible later and move a freshly resynced projection back to an old state, with no second `410` (INFERRED from the design, sections 4 and 5; not measured). The restored low-water mark is a second reason: `after=latest` still answers `200`, but the cursor it returns sits below the restored mark, so every read from it answers `410` and a resync never advances; and the sweeper never deletes the restored rows, which carry old-cluster transaction ids above the new cluster's visibility bound (INFERRED from design section 4; not measured). **After any restore, whether or not the probe detected it, an operator runs `cleatctl change-feed reset-epoch` (or `SELECT admin.change_feed_reset_epoch('<schema>')`) before consumers resync.**

It empties the three feed tables and sets a new epoch (READ: migration 017; MEASURED by `TestResettingTheEpochEmptiesTheFeedAndKeepsTheSwitch`, and here by `TestACursorFromAnEarlierEpochIsExpired`). Unlike `admin.change_feed_disable` then `admin.change_feed_enable`, it keeps the switch as it was. It is also the remedy when the probe is refused and nothing is detected.

## Who may read it, and what is recorded

* The route is **tenant-scoped**: a principal reads only its own tenant's feed. On PostgreSQL the read names the tenant in its own statement, and row-level security refuses on its own as well (MEASURED by `TestATenantReadsOnlyItsOwnFeed`, which runs once on a pool that bypasses row-level security and once on a pool that does not, with tenant A's rows visible to A so the refusal is not a broken fixture). **On MySQL there is no row-level security.** The read's `tenant_id = ?` predicate is the only in-statement layer, and a MySQL tenant is also a database of its own (READ: `openTenantStore`, `cmd/cleat-worker/server.go`). MEASURED by `TestAMySQLTenantReadsOnlyItsOwnFeed`, with tenant A reading its own rows from the same cursor as the known-positive.
* The audit log records the request with `metadata` `{"def_name": …, "limit": …, "after": "latest"|"cursor"}` on the caller's own chain. It never holds the cursor or any state (MEASURED by `TestTheChangeFeedRouteNotesItsAuditMetadata`; the document is stored and hashed on a tenant request's own chain: `TestAnOperatorHandlersNotedMetadataIsStoredAndHashed`). See `docs/reference/audit-log.md`.
* There is no read-only key scope in this release: a key that can read a run's `/query` can read the feed.
