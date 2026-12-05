# What the change feed sweeper's scans cost on a realistic feed (cleat#4740)

Measured 2026-12-05 on one Apple M4 (10 CPUs, 24 GiB, macOS 27.2.1), Go 1.27.4, against one PostgreSQL 16.14 container
(`mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b`) started
for this run and removed afterwards. Base `develop` `e6c4ca13`. **These numbers describe one container on one machine.
They are UNMEASURED on a production-sized feed.** Every claim is labelled **READ** (a place), **MEASURED** (date,
command, printed value) or **UNMEASURED** (what would measure it). The method and the generator are committed
(`engine/the_change_feed_sweeps_scan_cost_measure_test.go`, build tag `pgfeedmeasure`, in no CI build), so the number can
be repeated with the command in [Re-derivation](#re-derivation).

**This PR adds no index and changes no engine code.** The bars below were fixed in the task before any number existed;
none is met at the size they are defined at, so the result is the measurement alone (Shape A). The measurement *did*
find a defect in what the planner is given, described in section 1d: the sweep's step-2 statement orders by the
**text** of the transaction id, so the plan is a sort and no index on `xid` can serve it.

## 0. The answers, short

The bars were fixed **before** the measurement and are proposals, not derived from anything here. They are read at
**1,000,000 rows, one tenant** (`steady_1m`), the size of the steady-state sweep.

| bar | fixed value | measured at the bar case | met? |
|---|---|---|---|
| (a) statement 2 (find P) execution time | > 250 ms | **32.1 ms** (median of 4, first discarded) | **no** (13 % of the bar) |
| (b) the whole sweep transaction (2+3+6) | > 5 s | **150.0 ms** (median of 4) | **no** (3 %) |
| (c) statement 2 buffers (shared hit + read) | > 50,000 | **17,944** (9,354 hit + 8,590 read) | **no** (36 %) |

**Shape A: no index ships.** No bar is met, and none is within 20 % of its value, so the "ambiguous" rule in the task
does not apply either. The cost does grow with the feed: at 5,000,000 rows the same statement 2 takes **395.0 ms** and
**89,373 buffers**, both past bars (a) and (c) — the bars are fixed at 1,000,000, so that is reported and decides
nothing (section 4).

## 1. Known positives, first

These are the controls that make the rest believable; each can fail, and each was checked.

**1a. The three statements measured are the three the sweeper runs.** MEASURED, and it is a new guard:
`assertStatementsMatchTheSweeper` greps `engine/store_change_feed_sweep.go` for the collapsed text of each statement.
Its mutant — `changed_at < $2` → `changed_at <= $2` in the measurement's copy — reddens with
`the measurement's statement is not the sweeper's any more: "SELECT xid::text, seq FROM workflow_changes"`, and the
restored run is green. Without it a change to the sweeper would leave the page measuring a statement nobody runs.

**1b. The seed puts the boundary where it says.** MEASURED, every seeded case: `first_1m` 1,000,000 rows and statement 2's
`Rows Removed by Filter` 233,331, i.e. the 7/30 of a 30-day span newer than the 7-day cutoff; `steady_1m` 1,000,000 rows
and 874,992 removed (7/8 of an 8-day span); `first_5m` 5,000,000 rows and 1,166,622 removed. Statement 3 deletes the
matching prefix: 766,721 rows (76.67 % of `first_1m`), 125,059 (12.51 % of `steady_1m`), 3,833,430 (76.67 % of
`first_5m`).

**1c. Statement 6's denominator, tenant-scoped.** MEASURED on every run, `deleted` beside the tenant's own head count:
500 / 2,500 / 50,000 on the fresh one-tenant seeds, 50,000 of 250,000 (`first_1m`), 2,500 of 12,500
(`steady_1m_20tenants`) and 250 of 1,250 (`steady_1m_200tenants`) — **20.00 % in every case**. On `steady_1m_dayafter`,
whose table the committed first sweep already stripped, `deleted=0 heads_rows_t1=200000` — the correct steady-state
answer, not a failed control. (The whole-table denominator is a different population on a multi-tenant table and would
read 1 %; the tenant-scoped pair is printed beside it on every row.)

**1d. The plan is a SORT, not a backward index walk — the finding.** MEASURED, and it changes the mechanism the issue
assumed ("a backward walk of the primary key with a filter, or the poll index, or a sort"). The step-2 statement is

    SELECT xid::text, seq FROM workflow_changes
      WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
      ORDER BY xid DESC, seq DESC LIMIT 1

and `ORDER BY xid` resolves to the **SELECT-list output column** named `xid`, which is the expression `xid::text`.
PostgreSQL therefore sorts the decimal **strings**, and the primary key `(xid, seq)` cannot serve that order. The plan at
the bar case (MEASURED, `EXPLAIN (ANALYZE, BUFFERS, SETTINGS)`, first repetition):

    Limit  (cost=26677.85..26677.97 rows=1 width=40) (actual time=30.457..32.294 rows=1 loops=1)
      Buffers: shared hit=8970 read=8974 written=96
      ->  Gather Merge  (cost=26677.85..39095.78 rows=106432 width=40) (actual time=30.456..32.293 rows=1 loops=1)
            Workers Planned: 2
            Workers Launched: 2
            ->  Sort  (cost=25677.83..25810.87 rows=53216 width=40) (actual time=25.721..25.721 rows=1 loops=3)
                  Sort Key: ((xid)::text) DESC, seq DESC
                  Sort Method: top-N heapsort  Memory: 25kB
                  ->  Parallel Seq Scan on workflow_changes  (...)
                        Filter: ((changed_at < '…') AND (xid < '21001000'::xid8) AND (tenant_id = '…'::uuid))

Confirmed independently on a three-row table, so it is not an artefact of the seed:

    EXPLAIN (verbose) SELECT xid::text, seq FROM ord2 ORDER BY xid DESC, seq DESC LIMIT 1;
    --   Sort Key: ((ord2.xid)::text) DESC, ord2.seq DESC

**What that means at a digit boundary.** MEASURED on a deliberately digit-crossing seed (100,000 rows at xid base
1,000,000): text order puts `'999947'` above `'1000001'`, so the sweep found P at `(999947, 4947)` and statement 3
deleted **51** rows where the numeric maximum eligible position would have deleted 76,667. It deletes *fewer* rows, never
more, and the mark stays numeric, so it is a liveness cost (an old row can survive an extra day) rather than a
correctness one — but it is real on a young cluster whose transaction ids cross a power of ten. **The seed in this
measurement uses xid base 20,000,000 so every seeded xid has eight digits** (asserted: `xid_digits_min=8
xid_digits_max=8`), which makes text order equal numeric order and stops this distorting the deletion arithmetic. It does
not change statement 2's **plan**, which sorts in either regime. Fixing the statement (`ORDER BY xid::xid8 DESC`, or
giving the output column a different name) is a change to the sweeper's SQL, which this task does not make — it is under
"Not done" in the pull request.

**1e. The parameter values reach the planner, and the cutoff is one of them.** MEASURED: statement 2 with `$3 = 1`
returns 0 rows and with the real bound 1 row, and the two plans differ (`same_plan=false`); with `$2 = now() - 60 days`
and `$2 = now() + 1 day` the plans differ. `plan_cache_mode=auto` is printed on every row, and parameters bind through
`QueryContext`'s **unnamed** statement — a custom plan every execution, the same call the sweeper makes — so
`pg_prepared_statements` is never used (the plan's PREPARE alternative would have risked a generic plan).

**1f. The per-tenant inversion control.** MEASURED on every seeded case; every tenant with ≥ 500 rows lies in
[0.5 %, 2.0 %]. The one-tenant cases: 1.030 %. The 20-tenant case: **every** tenant 1.030 % (`inversions=515` of 50,000
each). The 200-tenant case: min 0.980 %, median 1.040 %, max 1.040 %. A global fraction reads ≈1 % even when every
inversion sits in one tenant, which is the aliasing this control exists to catch (and did catch, in an earlier
revision: `g % 100` at 20 tenants put every inversion in tenant 20).

## 2. Method

**The three statements.** Verbatim from `engine/store_change_feed_sweep.go` (read at `e6c4ca13`: step 2 at `:68-71`,
step 3 at `:83-85`, step 6 at `:133-136`), held once in `engine/the_change_feed_sweep_statements_test.go` and checked
against the sweeper on every run:

    -- statement 2, find P
    SELECT xid::text, seq FROM workflow_changes
      WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
      ORDER BY xid DESC, seq DESC LIMIT 1
    -- statement 3, delete the prefix (P's two columns bound as $2, $3)
    DELETE FROM workflow_changes WHERE tenant_id = $1 AND (xid, seq) <= ($2::text::xid8, $3::bigint)
    -- statement 6, the tombstone heads
    DELETE FROM workflow_change_heads h
      WHERE h.tenant_id = $1 AND h.changed_at < $2
        AND NOT EXISTS (SELECT 1 FROM workflow_payloads p WHERE p.tenant_id = h.tenant_id AND p.id = h.run_id)

**Two stages, and only the first is real.** Stage 1 is **REAL**: 2,000 runs created through the store with the feed on
(`newFeedStore` → `enableFeed` → `newIntentWorkflow` → `claimSpecific` → three `PublishQueryState` calls per run), so
the triggers of migration 016 wrote the rows. Stage 2 is **SYNTHETIC** and labelled so everywhere: `INSERT … SELECT …
FROM generate_series` into `workflow_changes`, copying Stage 1's row shape. **The generator is not the triggers.**

**Stage 1's measured shape** (MEASURED, `PGFEEDSWEEP|stage=real`): 2,000 runs, **8,000 feed rows**, **4 rows per run**
(histogram `4:2000` — every run, no spread), `length(state::text)` **p50 14**, p90 235, max 235, mean 68.8
(`pad_bytes_chosen=200`; the **unpadded** p50 is also 14 — the small states dominate), **1** distinct `def_name` (the
harness deploys one definition), 2 distinct `kind`, **0** adjacent `(xid asc)` pairs whose `changed_at` goes backwards,
table 2,826,240 bytes, wall 18.9 s. The feed is **unsealed** (`newFeedStore(…, false)`), so that width is an unsealed
state's.

**Stage 2's parameters, and which are chosen.** `rows_per_run=4` is Stage 1's measured mode. `$statebytes=5` is
`p50(state text) - 9` (the 9 bytes of the generator's `{"k": "…"}` wrapper), so the generated rows' `length(state::text)`
is 14 — the same as Stage 1's real p50, and the seed row prints `state_len_min=14 state_len_max=14` as the control.
**30 days of span and a 1-in-97 inversion are CHOSEN**, not from the design: section 6 of `docs/design/change-feed.md`
describes the inversion phenomenon and gives no rate or span. 97 is prime, so it is coprime to `rowsPerRun·tenants` for
every tenant count used (asserted in the test). `def_name` is spread over 10 definitions (Stage 1 wrote one); the
statements never filter on it, so it only widens the poll index.

**The generator, in full** (committed in `seedSynthetic`; order instances → payloads → heads → feed rows → ANALYZE):

```sql
-- 1. one instance row per run
INSERT INTO workflow_instances (id, tenant_id)
SELECT 'syn-' || r || '-' || (r % $2),
       ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid
  FROM generate_series(0, $1 - 1) r;                       -- $1 = runs, $2 = tenants

-- 2. 80 % of runs keep a payload; 20 % do not (the tombstone statement 6's NOT EXISTS sees).
--    The rule is on the run's index WITHIN ITS TENANT (r / $2): r % 5 aliases with the tenant stride.
INSERT INTO workflow_payloads (id, tenant_id)
SELECT 'syn-' || r || '-' || (r % $2),
       ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid
  FROM generate_series(0, $1 - 1) r
 WHERE (r / $2) % 5 <> 0;

-- 3. one head per run, all older than the cutoff: the conservative (worst) shape for statement 6
INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq, last_status, changed_at)
SELECT ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid,
       'syn-' || r || '-' || (r % $2), 1, 'done', now() - interval '10 days'
  FROM generate_series(0, $1 - 1) r;

-- 4. feed rows. seq is explicit (OVERRIDING SYSTEM VALUE) so (xid, seq) order is generate_series order.
--    $1 rows, $2 rowsPerRun, $3 tenants, $4 spanDays, $5 stateBytes, $6 xid base.
INSERT INTO workflow_changes
       (tenant_id, def_name, run_id, change_seq, status, kind, changed_at, state, xid, seq)
OVERRIDING SYSTEM VALUE
SELECT ('00000000-0000-0000-0000-' || lpad(((((g - 1) / $2) % $3) + 1)::text, 12, '0'))::uuid,
       'def-' || ((g - 1) % 10),
       'syn-' || ((g - 1) / $2) || '-' || (((g - 1) / $2) % $3),
       1 + (g - 1) % $2,
       (ARRAY['running','done',NULL]::text[])[1 + (g - 1) % 3],
       (ARRAY['created','changed','changed','changed','deleted']::text[])[1 + (g - 1) % 5],
       now() - ($4::int * interval '1 day') * (1.0 - (g - 1)::float8 / $1),
       jsonb_build_object('k', repeat('x', $5::int)),
       (($6::bigint + g - CASE WHEN g % 97 = 0 THEN 5000 ELSE 0 END)::bigint)::text::xid8,
       g
  FROM generate_series(1, $1) g;

SELECT setval('workflow_changes_seq_seq', (SELECT max(seq) FROM workflow_changes));
```

The feed switch is **never enabled** in a synthetic database: a synthetic `workflow_payloads` insert with it on would
fire the 016 trigger and write real feed rows. The three measured statements do not read the switch.

**The cases.** Span is the age range the seed covers; retention is the shipped **7 days** read from `change_feed_meta`
(printed `retention=168h0m0s`), never hardcoded. "First" is a never-swept feed (deletes ~77 %); "steady" is a 7-day
retention steady state (an 8-day span with the cutoff at 7 days deletes about one day). The bar case is read as
**1,000,000 rows held at the sweep**, which is the worst reading for statement 2 (the scan must pass ~7/8 of the table).

| id | rows | span | tenants | kind | measured |
|---|---|---|---|---|---|
| `first_100k` | 100,000 | 30 d | 1 | first | yes |
| `first_1m` | 1,000,000 | 30 d | 1 | first | yes |
| `steady_1m_dayafter` | 233,278 | — | 1 | steady | yes — on the table the committed first sweep left (its row prints `span=8d`, the steady-state label; the table is the 30-day seed's remains) |
| **`steady_1m`** | **1,000,000** | **8 d** | **1** | **steady** | **yes — THE BAR** |
| `steady_1m_20tenants` | 1,000,000 (50,000 each) | 8 d | 20 | steady | yes, tenant 1 |
| `steady_1m_200tenants` | 1,000,000 (5,000 each) | 8 d | 200 | steady | yes, tenant 1 |
| `first_5m` | 5,000,000 | 30 d | 1 | first | yes |
| `steady_100k`, `steady_5m` | — | — | — | **UNMEASURED** | declared out of scope (bars fixed at 1 M; the first-sweep cases carry the size response) |

**Protocol.** For each statement, `EXPLAIN (ANALYZE, BUFFERS, SETTINGS) <the statement, verbatim>` from Go on one pinned
`*sql.Conn`, inside `BEGIN; SELECT set_config('cleat.tenant_id', $1, true); … ROLLBACK;`, with the parameters bound
through `database/sql` + `lib/pq`'s **unnamed** statement (a custom plan). The `ROLLBACK` is deferred, so a failure
between the `BEGIN` and the end still closes the transaction. **5 repetitions, the first discarded (cold cache), the
median of the remaining 4** (upper median, `sorted[len/2]`), with the spread printed. `VACUUM (ANALYZE)` between a
writing statement's repetitions — on the table it dirtied — and **none** between statement 2's (a plain SELECT dirties
nothing). A rolled-back `DELETE` leaves no dead tuples but does clear the visibility map, which is what the VACUUM
settles.

**The first sweeps run one repetition, not five**, where their `DELETE` does: the task calls the first sweep "the worst
case, run once", and 5 × 770 k / 3.83 M deletes plus a VACUUM each is outside the budget. Those rows print `reps=1
discarded=0`. Statement 6 still runs 5.

**Statement 3's P is read once, before the timed transaction.** In the timed transaction (bar (b)) statement 2 runs and
**its own result feeds statement 3** — one execution, exactly as the sweeper does — so the untimed pre-read is not
charged to bar (b). The transaction row prints both the wall time and the sum of its statements' execution times as a
second derivation that can disagree (they agree within 1 % on every row).

**The visibility bound.** `$3` is set above every seeded xid (`base + rows + 1000`, printed `bound=` on every row) and
the seed's base is 20,000,000, far above a fresh container's live `pg_snapshot_xmin`. No transaction ids are burned. In
production the bound is `pg_snapshot_xmin`, so `xid < $3` excludes the rows of still-open transactions and filters
**some** rows; here it filters none. The statement text and the plan are the same in both — **the production comparison
is INFERRED, not measured**.

**Statement 6's heads are seeded at a uniform `now() - 10 days`**, so it scans every head and deletes the 20 % without a
payload. A live run's head is refreshed on every change, so in production only heads older than the cutoff are
candidates; this seed is the **conservative (worst) shape** for bar (b).

**RLS is bypassed.** The scratch database is owned by a superuser, so the policies add no `tenant_id =
cleat.assert_tenant_id()` qual. The sweep runs as the app role, where that qual is on the same column as the statement's
own `tenant_id = $1`; the access path should be unchanged — **INFERRED**. Every row prints `rls=bypassed`.

**Analyze before measuring.** `ANALYZE` runs before every measurement and `autovacuum_enabled = false` is set on both
tables so a background autovacuum cannot move pages mid-table. Every row prints `analyzed=yes`.

## 3. Results

Buffers are `shared hit` + `shared read`; `deleted` is the rows the DELETE removed; `removed_by_filter` is the plan's
`Rows Removed by Filter` (loops-corrected). Medians of 4. Machine load average at the bar case: 5.89, 3.89, 2.94 over 1,
5 and 15 minutes — **a shared machine, so times are not comparable across runs**.

### 3.1 The bar case and the other steady states

| case | rows | stmt | median ms | buffers (hit+read) | deleted | removed by filter | plan |
|---|---|---|---|---|---|---|---|
| `steady_1m` (BAR) | 1,000,000 | 2 | **32.1** | **17,944** (9,354 / 8,590) | 0 | 874,992 | `Limit` → `Gather Merge` → `Sort` → `Parallel Seq Scan` |
| `steady_1m` | 1,000,000 | 3 | 26.9 | 130,099 | 125,059 | 0 | `Bitmap Heap Scan` on `workflow_changes_pkey` |
| `steady_1m` | 1,000,000 | 6 | 78.8 | 57,429 | 50,000 | 0 | `Hash Anti Join` over 2 `Seq Scan`s |
| `steady_1m` | — | **2+3+6** | **150.0** | — | — | — | the whole transaction |
| `steady_1m_20tenants` | 1,000,000 | 2 | 12.7 | 13,145 | 0 | 43,748 | `Bitmap Heap Scan` on `idx_workflow_changes_poll` + `Sort` |
| `steady_1m_20tenants` | 1,000,000 | 3 | 3.4 | 10,035 | 6,255 | 0 | `Delete` |
| `steady_1m_20tenants` | 1,000,000 | 6 | 11.1 | 9,982 | 2,500 | 190,000 | `Hash Anti Join` |
| `steady_1m_20tenants` | — | 2+3+6 | 41.0 | — | — | — | |
| `steady_1m_200tenants` | 1,000,000 | 2 | 0.8 | 1,314 | 0 | 4,372 | `Bitmap Heap Scan` on the poll index + `Sort` |
| `steady_1m_200tenants` | 1,000,000 | 3 | 0.3 | 1,006 | 628 | 0 | `Delete` |
| `steady_1m_200tenants` | 1,000,000 | 6 | 6.0 | 4,038 | 250 | 199,000 | `Hash Anti Join` |
| `steady_1m_200tenants` | — | 2+3+6 | 9.2 | — | — | — | |
| `steady_1m_dayafter` | 233,278 | 2 | 18.5 | 17,944 (905 / 17,039) | 0 | 199,995 | `Sort` over a `Seq Scan` |
| `steady_1m_dayafter` | 233,278 | 3 | 6.3 | 34,761 | 33,334 | 0 | `Delete` |
| `steady_1m_dayafter` | 233,278 | 6 | 57.3 | 4,851 | **0** | 0 | `Hash Anti Join` |
| `steady_1m_dayafter` | — | 2+3+6 | 84.4 | — | — | — | |

**The multi-tenant result is the opposite of the expectation stated before the measurement.** At a fixed table size the
primary key has no tenant prefix, so statement 2 was expected to be roughly tenant-count-invariant while a
`tenant_id`-leading index would fall as 1/T. Measured, statement 2's cost **falls** as tenants rise — 32.1 ms at 1
tenant against 0.8 ms at 200 — because the planner switches from a `Parallel Seq Scan` over the whole table to a
`Bitmap Heap Scan` on `idx_workflow_changes_poll (tenant_id, def_name, xid, seq)`, which fetches only the tenant's
5,000 rows and then sorts them. The poll index does not serve the `ORDER BY`, but it serves the `tenant_id` filter. The
prediction was wrong; the numbers are what is reported.

### 3.2 The first sweeps, and what size does

| case | rows | stmt | median ms | buffers | deleted | plan |
|---|---|---|---|---|---|---|
| `first_100k` | 100,000 | 2 | 16.4 | 1,783 | 0 | `Sort` over `Parallel Seq Scan` |
| `first_100k` | 100,000 | 3 | 16.3 | 79,918 | 76,718 | `Seq Scan` + filter |
| `first_100k` | 100,000 | 6 | 5.1 | 5,744 | 5,000 | `Hash Anti Join` |
| `first_100k` | — | 2+3+6 | 38.7 | — | — | |
| `first_1m` | 1,000,000 | 2 | 72.3 | 17,944 (9,529 / 8,415) | 0 | `Sort` over `Parallel Seq Scan` |
| `first_1m` | 1,000,000 | 3 | 347.4 (reps=1) | 798,314 | 766,721 | `Delete` |
| `first_1m` | 1,000,000 | 6 | 81.7 | 57,429 | 50,000 | `Hash Anti Join` |
| `first_1m` | — | 2+3+6 | 438.6 (reps=1) | — | — | |
| `first_5m` | 5,000,000 | 2 | **395.0** | **89,373** (9,524 / 79,849) | 0 | `Sort` over `Parallel Seq Scan` |
| `first_5m` | 5,000,000 | 3 | 1,876.1 (reps=1) | 3,991,214 | 3,833,430 | `Delete` |
| `first_5m` | 5,000,000 | 6 | 500.8 | 287,138 | 250,000 | `Hash Anti Join` |
| `first_5m` | — | 2+3+6 | 3,230.5 (reps=1) | — | — | |

**Where the bars would be crossed.** At 5,000,000 rows statement 2 is 395.0 ms (bar (a) is 250 ms) and 89,373 buffers
(bar (c) is 50,000); the first-sweep transaction is 3,230.5 ms, still under bar (b)'s 5 s. The cost between 1 M and 5 M
grew 12.3× in time and 5× in buffers at 5× the rows, so the time growth is superlinear on this machine (the sort's
input grows; the bar-case 1 M plan read partly from cache). **The bars are fixed at 1,000,000 and this task does not
move them**; a feed that reaches five million rows is a case for the maintainer, not for this measurement.

### 3.3 The candidate indexes, measured at the bar case before any choice

Both candidates were created **in the bar case's freshly seeded 1,000,000-row, one-tenant database**, after its baseline
run, and dropped afterwards. Every measurement case begins by dropping both names, so the "before" rows stay
reproducible once a future migration exists.

| candidate | index build (ms) | stmt 2 median ms | stmt 2 buffers | stmt 2 removed by filter | stmt 3 ms | transaction ms | plan |
|---|---|---|---|---|---|---|---|
| *(none — the baseline)* | — | 32.1 | 17,944 | 874,992 | 26.9 | 150.0 | `Sort` over `Parallel Seq Scan` |
| `(tenant_id, xid, seq)` | 332 | 33.3 | 17,944 | 874,998 | 26.4 | 201.8 | **not used at all** — the plan is identical to the baseline |
| `(tenant_id, changed_at, xid, seq)` | 286 | **22.6** | **3,800** | **0** | 32.2 | 166.1 | `Parallel Index Only Scan` on it, then `Sort` |

**Neither candidate meets a bar, so neither ships.** The `changed_at`-leading index is the one that helps: it removes
the 874,992-row filter rejection and cuts statement 2's buffers 4.7× and its time 1.4×, because the index carries the
cutoff predicate — **but it cannot serve `ORDER BY xid::text DESC`, so the sort remains**, and the result is still 22.6
ms and 3,800 buffers against bars of 250 ms and 50,000. The `tenant_id`-leading candidate is **not used**: the plan is
the same `Sort` over a `Parallel Seq Scan` as the baseline, with the same 17,944 buffers and a cost estimate within
0.03 %, so its 33.3 ms (and the transaction's 201.8 ms) is run-to-run noise on a shared machine, not a cost of the
index. The direction is the one the issue predicted — a tenant-leading index cannot help at one tenant — though the
baseline here is a sequential scan rather than the primary key, because the order is textual.

**The `CREATE INDEX` build times for the operator-facing upgrade cost**: 332 ms and 286 ms at 1,000,000 rows; **1,994 ms**
and **1,361 ms** at 5,000,000 rows (MEASURED, timed around the statement on `first_5m`'s table, then dropped). No
migration ships, so these are recorded for whoever revisits the bar.

## 4. What this did not measure

* **A production-sized feed.** One container on one machine. The bars, the plans and the growth are measured; the
  absolute numbers are not a production prediction.
* **`steady_100k` and `steady_5m`** — declared out of scope before the clock started: the bars are fixed at 1,000,000,
  and the first-sweep cases carry the size response. What would measure them: the same case with `span=8d` at that size.
* **The seed is a freshly built, compact table.** A production steady-state table has been swept daily for months, so
  bloat and free space move some of statement 2's heap accesses from `shared hit` to `shared read`. Bar (c) counts hit +
  read, so the **verdict is robust to that; the time is optimistic.**
* **The feed is unsealed and its state is small.** Stage 1's p50 `length(state::text)` is 14 bytes (p90 235, mean 68.8),
  so the generated rows are 14 bytes of state. A deployment whose states are uniformly at the p90 is about 2.5× the
  pages per row; statement 2 would read more buffers and more time. What would measure it: the same case with
  `$statebytes=226`.
* **The RLS-enforced plan.** The production plan with the policy's `tenant_id = cleat.assert_tenant_id()` qual is
  INFERRED, not measured.
* **The commit and fsync part of the transaction.** The measured transaction rolls back, so it is a floor; the real one
  also runs statements 1, 4 and 5 and commits.
* **The production visibility bound.** Here `$3` filters nothing; in production `pg_snapshot_xmin` filters the rows of
  open transactions. Statement text and plan are identical; the production row counts are INFERRED.
* **MySQL and SQL Server.** The change feed is PostgreSQL-only for these tables.
* **The table after a crash or a restore.** Out of scope.

## Deviations

1. **The steady-state reading.** The bar case is "the feed holds 1,000,000 rows at the sweep" (an 8-day span, 7-day
   retention, deletes ~1 day). The literal day-after of a 30-day 1,000,000-row seed is reported separately as
   `steady_1m_dayafter` (233,278 rows held).
2. **The xid base is 20,000,000**, chosen so every seeded xid has eight decimal digits — see 1d. This is a property of
   the seed, not of the sweeper; the plan is a sort either way.
3. **Two test files, not one.** `engine/the_change_feed_sweep_statements_test.go` is untagged (the three statements and
   the fidelity helper, so a future plan-shape test can share them) and the measurement is behind
   `//go:build pgfeedmeasure`. The contract's "one new measurement file" did not foresee the two-build split.
4. **A build-tagged file needs no skip-ledger fragment**: it has no skip site and fails rather than skipping when the DSN
   is unset.
5. **The first sweeps run one repetition** (§2), and their medians are the single run.
6. **Both candidate indexes are always measured at the bar case** — there is no env gate; the decision needs them, and
   the extra work is a few seconds.
7. **The 5 M `CREATE INDEX` build time** is produced only when `CLEAT_FEED_MEASURE_INDEX_BUILD_TIME` names a candidate
   (this run used `both`); otherwise the row says UNMEASURED.
8. **`removed_by_filter` is loops-corrected** so a parallel node's per-loop count is not read as a total.
9. **`SETTINGS` printed one non-default setting**, `search_path = 'public, pg_temp'`, set by the scratch-database
   applier. No planner setting was changed.

## Re-derivation

```sh
# one PostgreSQL 16.14 container, ephemeral host port
NAME=cleat-4740-measure-$RANDOM
docker run --rm -d --name "$NAME" -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cleat -p 127.0.0.1::5432 \
  mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b
PORT=$(docker port "$NAME" 5432/tcp | sed 's/.*://')

CLEAT_TEST_POSTGRES="postgres://postgres:postgres@127.0.0.1:$PORT/cleat?sslmode=disable" \
CLEAT_FEED_MEASURE_INDEX_BUILD_TIME=both \
  go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 150m

docker rm -f -v "$NAME"
```

The run takes about 140 s and peaks at 773,586,944 bytes of RSS — 738 MiB (MEASURED, `/usr/bin/time -l`, 2026-12-05). It
creates and drops its own scratch databases; it touches no other database. `CLEAT_FEED_MEASURE_SKIP` takes case ids, and
`real` is Stage 1's id.

```sh
# the statement-fidelity check alone, no container (its mutant reddens it):
CLEAT_FEED_MEASURE_SELFTEST_ONLY=1 go test ./engine/ -tags pgfeedmeasure \
  -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v
```
