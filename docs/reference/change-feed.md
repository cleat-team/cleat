# The change feed: `GET /api/workflows/changes`

This is the consumer contract for the change feed. A deployment that serves the feed answers
`409 change_feed_disabled` while it is switched off. A deployment without feed reads answers
`501`. The feed expires changes according to its retention policy. A cursor below the resulting
low-water mark answers `410`. Retention defaults to seven days. See the
[operations guide](../operations/change-feed.md) for settings and runbooks and the
[database-tier explanation](../explanation/change-feed-database-tier.md) for implementation details.

Consumers can poll or use `wait` to hold a request until the feed has something to return or the
wait expires. Server-sent events are planned for a later part of cleat#4553.

## The request

    GET /api/workflows/changes?def_name=<name>&after=<cursor|latest>&limit=<n>[&redact=true]

| parameter | meaning |
|---|---|
| `def_name` | **Required.** The definition whose runs to read. Absent: `400`. |
| `after` | **Required.** `latest` to start (the cursor of "now"), or the `next` of the previous page, unchanged. Absent: `400`; there is no "from the beginning", because the feed holds only what has changed since it was switched on. |
| `limit` | Rows per page. Default 100, a value below 1 or not a number keeps the default, a value over 1000 is 1000 (READ: the same rule the run-list route applies; MEASURED by `TestTheChangeFeedRouteRefusesWhatItCannotHonour`). |
| `redact=true` | Apply the same redaction to each state value as `/query` (MEASURED by `TestTheChangeFeedRouteRedactsLikeTheQueryRoute`). |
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
* `state` is the run's published state. On deployments with state sealing, the feed returns the same plaintext bytes as `/query` for the same run and authorised key. The [database-tier explanation](../explanation/change-feed-database-tier.md#state-storage-and-sealing) identifies where that equality was measured. A run that has published nothing has `state: {}`, as `/query` answers it (MEASURED by `TestTheConsumerRuleOnChangeSeq`).
* `state_unreadable: true` marks a row whose stored state cannot be read. The row is delivered with `state: null` and its `change_seq`, `kind` and `status`, and is never skipped (MEASURED by `TestAnUnreadableFeedRowIsMarkedOnTheWire` and `TestAFeedRowThatWillNotOpenIsDeliveredMarkedAndTheNextRowIsReachable`). The run's projection is stale until the state can be read again. Re-read the run with `/query` once it is readable.
* A page is cut when its states reach the same byte budget as the run-list route, after at least one row. `next` is then the last row returned, so nothing is skipped (MEASURED by `TestAFeedPageIsCutAtTheStateBudgetWhileScanning`).

Nothing the route logs contains a state, a cursor or a key. The [sealing measurements](../explanation/change-feed-database-tier.md#state-storage-and-sealing) checked this for a sentinel and the cursors.

## Waiting for a change

With `wait=<ms>` and a cursor, the worker reads once and, if the page has rows, answers it at once. Otherwise it holds the request and re-reads the feed on a timer (10 ms backing off to 100 ms), until one of these happens:

* **A page has rows.** `200` with the page, as soon as a change commits — not at the bound (MEASURED by `TestAChangeFeedWaitAnswersAsSoonAsAChangeCommits` on a store double, and by `TestAChangeFeedWaitAnswersWhenARunStarts` against a real database, where a run starts during the wait).
* **The bound passes.** `200` with an **empty `changes` array and the last read's `next`**. `next` means exactly what it means on any other page (the rule below, never below `after`), so a consumer that resumes from it misses nothing (MEASURED by `TestAChangeFeedWaitWithNoChangeAnswersTheEmptyPageAtTheBound`, which also asserts the answer is not early and the store was polled more than once).
* **The worker is already holding as many feed waits as it allows.** `429`, `Retry-After: 1`, and body `{"detail":"change_feed_waiters_exceeded"}`. The cap is per worker, not per tenant, and is finite (256 by default, a guess as a number though its cost is measured; see the operations page). The slot is taken only by a request that will hold — a `wait=0` read and an `after=latest` read take none — and is released when the client leaves (MEASURED by `TestTheChangeFeedWaitCapIsItsOwn`).
* **The feed is switched off, its epoch is reset, or the cursor expires mid-wait.** The next poll answers the same `409` / `410` the immediate read would, not the bound's empty page: an epoch change, a reset or a switch-off ends the wait at the next poll (MEASURED by `TestAChangeFeedWaitAnswersAnEpochChangeAtTheNextPoll`).
* **The client goes away.** The worker stops polling and releases the slot (MEASURED by `TestTheChangeFeedWaitCapIsItsOwn`, the freed-slot case).

A waiter reads only its own tenant's feed: another tenant's change neither wakes it nor appears in its answer (MEASURED by `TestAChangeFeedWaitIsNotWokenByAnotherTenantsChange`, with the same fixture as the writing tenant as the known-positive). Nothing wakes an HTTP request when a change commits: every poll is a full feed read, so a long wait costs database work per poll. See the [measured polling costs](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost).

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

When a page is cut by `limit` or the byte budget, `next` resumes after the last row returned
(MEASURED by `TestAPageCutByLimitResumesAtItsLastRow`). For any other page and for `latest`,
the feed chooses a position that preserves delivery of a change that commits later, even when
that change has an older position (MEASURED by `TestARowWhosePositionIsLowerAndCommitsLastIsStillDelivered`
and `TestACommitBetweenThePageAndTheBoundIsNotSkipped`).

On some implementations, a long-running transaction can hold back a page. The consumer can see
an empty page with an unchanged `next` and continue polling. See the
[database-tier explanation](../explanation/change-feed-database-tier.md#how-a-position-is-computed) for when this happens.

A cursor the feed issued is never expired at the moment it is issued, even on an idle database: `after=latest` and an immediate second poll return `200` with an empty page (MEASURED by `TestAnIdleDatabaseAnswersALatestCursorWithAnEmptyPage` and `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). **Once the retention sweep has passed a cursor's position, that cursor answers `410`** (MEASURED by `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). This holds for a database that has not been restored from a backup: see the restore paragraph below.

## The consumer rule

Delivery is **at least once**, and a run's changes **can arrive out of order** (MEASURED by
`TestAnInvertedPairOnOneRunConvergesToTheLaterChange`). Apply changes by `change_seq`, a per-run
counter that advances on every change, including a status-only change. `state_version` advances
only when published state changes (MEASURED by `TestTheConsumerRuleOnChangeSeq`). Using
`state_version` alone can leave the projection on an earlier change when delivery order is
inverted. Use the same consumer rule on every implementation.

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
* Compare a `created` row by `change_seq` like any other row. It can arrive after a later change of its own run. The [database-tier explanation](../explanation/change-feed-database-tier.md#ordering-and-visibility) records a measured example.
* A change that arrives after its run's tombstone, with a lower `change_seq`, does not bring the run back (MEASURED by the same subtest of `TestTheConsumerRuleOnChangeSeq`), and neither does a `created` row. The feed delivered a tombstone (`change_seq` 2) before its run's `created` row (`change_seq` 1), and a consumer that applies a `created` row without comparing it brought the deleted run back (MEASURED by `TestACreatedRowDeliveredAfterItsRunsTombstoneDoesNotBringItBack`; the `created` row's `changed_at` was 3.5 ms after the tombstone's). A row **past** the tombstone, with a higher `change_seq` or a `changed_at` more than `WINDOW` after it, is applied and clears the record (MEASURED at the consumer with constructed rows by `TestTheConsumerRuleOnChangeSeq` and `TestTheReferenceConsumerClearsATombstoneRecordOnlyPastItOrPastItsWindow`). The tombstone's `created_at` was null in that measurement, so a `created` row cannot be told from a stale one by comparing it with the run's creation time. Design section 5 states the same rule.
* The consumer keeps one `(change_seq, changed_at)` record per deleted run until a row past it, a resync or `WINDOW` clears it, and `prune` drops the ones older than `WINDOW` (the page's own code, MEASURED by `TestTheReferenceConsumerClearsATombstoneRecordOnlyPastItOrPastItsWindow`). **Why the record expires.** A caller can supply and reuse a run id. Once retention has cleared the old run's feed bookkeeping, the reused id starts at `change_seq` 1 (READ). A consumer that uses only the old sequence to compare a `created` row silently drops the new run's rows without a `410` (MEASURED at the consumer with constructed rows). A `WINDOW` no longer than retention clears the record (INFERRED, UNMEASURED end to end). There are two limits, both INFERRED and UNMEASURED. A deleting transaction that runs longer than `WINDOW` can let a stale row through because its `changed_at` can be that far after the tombstone's. The feed does not report its retention, so shortening retention below `WINDOW` can again cause silent drops for a reused id.

## Errors

| status | `detail` | meaning |
|---|---|---|
| `400` | | A missing or malformed parameter, a cursor this server did not issue, or one issued for another definition or tenant. |
| `404` | | The definition does not exist **or is internal**: the same bytes for both (MEASURED by `TestAnAbsentAndAnInternalDefinitionAreTheSame404`), so the route is not a way to learn which names exist. A consumer that was reading a name and now gets `404` can read none of its runs (every version was purged or the definition was made internal). Drop that name's projection (INFERRED, unmeasured). |
| `409` | `change_feed_disabled` | The feed is switched off for this database (MEASURED by `TestADisabledFeedRefusesEveryRead`, `TestTheChangeFeedRouteMapsDisabledAndExpired`). |
| `410` | `change_feed_cursor_expired` | **Resync** (below). Every case: (1) the cursor is from another epoch (the feed was switched off and on, or the database server was replaced); (2) it is ahead of the feed's high-water mark; (3) **it is below the tenant's low-water mark**: the retention sweep deleted rows at or past its position (MEASURED by `TestASweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired` and `TestTheChangeFeedRouteAnswers410ForACursorBelowTheLowWaterMark`). A cursor **equal to** the high-water mark is accepted, one above it is `410` (MEASURED by `TestACursorAtTheHighWaterIsReadAndOneAboveIsExpired`); a cursor **at** the low-water mark is accepted, because it has consumed the row there. The mark is per tenant and not per definition, so a definition whose own rows were never swept can still get `410`: that errs toward a `410`, never toward a silent skip. |
| `501` | | The deployment cannot serve feed reads, as with a sharded worker (MEASURED by `TestAShardedWorkerIsRefusedWith501`). A deployment that serves feed reads answers `409` while the feed is switched off. |

## Resync

On a `410`:

1. `GET /api/workflows/changes?def_name=…&after=latest` and keep the `next` it returns. Take it **first**, so nothing that changes while you list is missed.
2. Read the definition's runs with `GET /api/workflows?def_name=…&include=state`, and build a fresh projection from them, or mark-and-sweep the existing one (delete what the list no longer holds).
3. Seed each run with `change_seq = 0` and the `state_version` the list gave (design section 6, step 3).
4. Consume from the kept `next`.

The [operations guide](../operations/change-feed.md#resync-after-a-410) gives the reason for each step.

**Replace the stored `change_seq` of every run, not just the state.** The remedy below empties the feed's bookkeeping, so a run's `change_seq` can restart lower than the one the consumer holds, and a consumer that kept its old value would ignore every change until the new counter passed it (INFERRED, unmeasured). See the [database-tier bookkeeping](../explanation/change-feed-database-tier.md#definition-removal-and-resync).

## The epoch, and a restore

An epoch change expires every old cursor with `410`. Switching the feed off and back on
changes the epoch (MEASURED by `TestACursorFromAnEarlierEpochIsExpired`). A server replacement
or a detected restore can also change it. Whether a restore is detected depends on the
[deployment's database implementation](../explanation/change-feed-database-tier.md#the-epoch-and-restore-detection).

A newly issued cursor can be unusable after a restore. Restored changes can become visible later
and move a freshly resynced projection back to an old state without a second `410` (INFERRED,
unmeasured). A restored low-water mark can also strand a resync: `after=latest` answers `200`,
but its cursor sits below the restored mark, so every read from it answers `410` (INFERRED,
unmeasured).

**After any restore, the operator runs `cleatctl change-feed reset-epoch` before consumers resync.**
The command clears the feed's bookkeeping and changes the epoch while keeping the switch as it
was (MEASURED by `TestResettingTheEpochEmptiesTheFeedAndKeepsTheSwitch`). Run it even when the
restore goes undetected.

## Who may read it, and what is recorded

* A principal can read only its own tenant's feed. See the [tenant isolation measurements](../explanation/change-feed-database-tier.md#tenant-isolation-and-waiters).
* The audit log records the request with `metadata` `{"def_name": …, "limit": …, "after": "latest"|"cursor"}` on the caller's own chain. It never holds the cursor or any state (MEASURED by `TestTheChangeFeedRouteNotesItsAuditMetadata`; the document is stored and hashed on a tenant request's own chain: `TestAnOperatorHandlersNotedMetadataIsStoredAndHashed`). See [the audit log reference](audit-log.md).
* There is no read-only key scope in this release: a key that can read a run's `/query` can read the feed.
