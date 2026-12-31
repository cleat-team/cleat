# What the change feed sweeper's scans cost on a realistic feed (cleat#4740)

Measured 2026-12-05 on one Apple M4 (10 CPUs, 24 GiB, macOS 27.2.1), Go 1.27.4, against one PostgreSQL 16.14 container
(`mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b`) started
for this run and removed afterwards. Base `develop` `e6c4ca13`. **These numbers describe one container on one machine.
They are UNMEASURED on a production-sized feed.** Every claim is labelled **READ** (a place), **MEASURED** (date,
command, printed value) or **UNMEASURED** (what would measure it). The method and the generator are committed
(`engine/the_change_feed_sweeps_scan_cost_measure_test.go`, build tag `pgfeedmeasure`, in no CI build), so the number can
be repeated with the command in [Re-derivation](#re-derivation).

**Historical cleat#4740 result (READ: PR #4795). This PR added no index and changed no engine SQL.** The bars below were fixed in the task before any number existed;
none is met at the size they are defined at, so the result is the measurement alone (Shape A). The measurement *did*
find a defect in what the planner was given, described in section 1d: the sweep's step-2 statement ordered by the
**text** of the transaction id, so the plan is a sort and no index on `xid` can serve it.

READ: cleat#4796 changed step 2; section 0b gives the current statement and re-measured bars.

## 0. The answers, short

The bars were fixed **before** the measurement and are proposals, not derived from anything here. They are read at
**1,000,000 rows, one tenant** (`steady_1m`), the size of the steady-state sweep.

| bar | fixed value | measured at the bar case | met? |
|---|---|---|---|
| (a) statement 2 (find P) execution time | > 250 ms | **37.0 ms** (median of 4, first discarded) | **no** (15 % of the bar) |
| (b) the whole sweep transaction (2+3+6) | > 5 s | **153.5 ms** (median of 4) | **no** (3 %) |
| (c) statement 2 buffers (shared hit + read) | > 50,000 | **25,086** (7,797 hit + 17,289 read) | **no** (50 %) |

**Shape A: no index ships.** No bar is met, and none is within 20 % of its value, so the "ambiguous" rule in the task
does not apply either — bar (c) is the closest at 50 %, and the band that would make it ambiguous is 40,000–60,000.
The cost does grow with the feed: at 5,000,000 rows the same statement 2 takes **421.3 ms** and **125,086 buffers**,
both past bars (a) and (c) — the bars are fixed at 1,000,000, so that is reported and decides nothing (section 4).

## 0b. After cleat#4796 (2026-12-05): the order binds to the numeric position, and the bars re-derived

MEASURED on one Apple M4, macOS arm64, Go 1.27.4, PostgreSQL 16.14, in container
`cleat-cleat-4796-sweeper-order-by-binds-xid8-352302437` using the pinned image above.
Before (`0561041c`) and after (`42dd61d8`) are separate full-generator runs in the **same container**,
with the same synthetic distribution and settings. Shared-machine load differed; these runs do not establish a speedup.
The earlier sections' numbers remain cleat#4740's historical run, not this comparison.
The bar case is still one million rows, one tenant, an eight-day span, seven-day retention,
`bound=21001000`, mean state width 69.2 bytes, owner connection (`rls=bypassed`).

| bar | fixed threshold | before (MEASURED) | after (MEASURED) | met after? |
|---|---|---|---|---|
| (a) statement 2 | > 250 ms | 33.7 ms | 39.1 ms | no |
| (b) steps 2+3+6 transaction, excluding commit | > 5 s | 180.7 ms | 163.3 ms | no |
| (c) statement 2 shared hit + read | > 50,000 | 25,086 (8,105 + 16,981) | 25,086 (8,055 + 17,031) | no |

MEASURED: each time is the generator's median of four retained repetitions, first discarded;
buffers are from the final repetition. Statement-2 spreads were 32.8..33.8 ms before and 38.9..39.2 ms after;
transaction spreads were 145.4..324.7 and 153.9..176.3 ms.
Load averages at the statement rows were `3.43 2.59 2.38` before and `5.67 5.13 3.66` after.
**Shape A remains: no migration.** No bar is met and buffers remain outside the pre-set ambiguous band of 40,000–60,000.
UNMEASURED: production RLS plans, wider or sealed states, commit/fsync; measuring these requires their respective production-shaped seeds and connections.

Current statement (READ: `engine/store_change_feed_sweep.go`, step 2; fidelity checked by the plan test and measurement harness):

```sql
SELECT xid::text, seq FROM workflow_changes
 WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
 ORDER BY (xid::text)::xid8 DESC, seq DESC LIMIT 1
```

MEASURED first-repetition plan: `Limit → Gather Merge → Sort → Parallel Seq Scan on workflow_changes`:

```text
Sort Key: (((xid)::text)::xid8) DESC, seq DESC
```

The plan guard asserts a `Sort` whose key contains `::xid8`, with a source-fidelity check.
MEASURED mutants: text order fails that key assertion; source-only text order fails fidelity;
alias and same-type `xid::xid8` forms both choose the primary-key backward walk at 60 rows and fail the no-sort assertion.
The latter's bar-case cost remains UNMEASURED (run that form on this generator's bar-case seed to measure it).
The differing-width test seeds explicit xids 9 and 100 and picks 100; its text-order mutant picks 9.
MEASURED digit-boundary positive control: `p_xid=1076667 p_seq=76667`,
`control=stmt3|deleted=76718` at xid base 1,000,000, replacing the historical 51-row deletion.

Re-derive the MEASURED rows (Go 1.27.4, scratch PostgreSQL DSN in `CLEAT_TEST_POSTGRES`):

```sh
# Before: run at 0561041c; after: run at 42dd61d8 or this PR's head.
/usr/bin/time -l go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 20m
CLEAT_FEED_MEASURE_ONLY=digit_boundary CLEAT_FEED_MEASURE_XID_BASE=1000000 \
 /usr/bin/time -l go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 20m
```

MEASURED command summaries: before `ok github.com/cleat-team/cleat/engine 142.414s`,
after `ok github.com/cleat-team/cleat/engine 145.815s`; `/usr/bin/time -l` maximum RSS was
2,769,616,896 bytes before and 2,837,708,800 bytes after (including the Go build command).

MEASURED candidate-index re-run (same generator; each candidate was dropped afterwards):

| candidate | statement 2 ms | buffers | steps 2+3+6 ms | plan |
|---|---|---|---|---|
| `idx_workflow_changes_sweep_position` | 42.2 | 25,086 | 171.5 | Sort over Parallel Seq Scan; candidate unused |
| `idx_workflow_changes_sweep_time` | 17.9 | 4,743 | 139.6 | Parallel Index Only Scan, then Sort |

READ: neither bare-column candidate covers `(xid::text)::xid8`; the time-leading candidate can narrow the cutoff predicate before sorting. The historical section 3.3 below describes the old text-order run; this table supersedes its decision for the fixed statement.

## 1. Known positives, first

READ: sections 1–4 below preserve cleat#4740’s run and statement; section 0b supersedes its ordering finding and index decision with the numeric-expression run.

These are the controls that make the rest believable; each can fail, and each was checked.

**1a. The three statements measured are the three the sweeper runs.** MEASURED, and it is a new guard:
`assertStatementsMatchTheSweeper` greps `engine/store_change_feed_sweep.go` for the collapsed text of each statement.
Its mutant — `changed_at < $2` → `changed_at <= $2` in the measurement's copy — reddens with
`the measurement's statement is not the sweeper's any more: "SELECT xid::text, seq FROM workflow_changes"`, and the
restored run is green. Without it a change to the sweeper would leave the page measuring a statement nobody runs.

**1b. The seed puts the boundary where it says.** MEASURED, every seeded case: `first_1m` 1,000,000 rows and statement 2's
`Rows Removed by Filter` 233,331, i.e. the 7/30 of a 30-day span newer than the 7-day cutoff; `steady_1m` 1,000,000 rows
and 874,992 removed (7/8 of an 8-day span); `first_5m` 5,000,000 rows and 1,166,613 removed. Statement 3 deletes the
matching prefix: 766,722 rows (76.67 % of `first_1m`), 125,060 (12.51 % of `steady_1m`), 3,833,437 (76.67 % of
`first_5m`).

**1c. Statement 6's denominator, tenant-scoped.** MEASURED on every run, `deleted` beside the tenant's own head count:
5,000 / 50,000 / 250,000 on the fresh one-tenant seeds (`first_100k` / `first_1m` / `first_5m`), 2,500 of 12,500
(`steady_1m_20tenants`) and 250 of 1,250 (`steady_1m_200tenants`) — **20.00 % in every case**. On `steady_1m_dayafter`,
whose table the committed first sweep already stripped, `deleted=0 heads_rows_t1=200000` — the correct steady-state
answer, not a failed control. (The whole-table denominator is a different population on a multi-tenant table and would
read 1 %; the tenant-scoped pair is printed beside it on every row.)

**1d. The plan is a SORT, not a backward index walk — the finding.** MEASURED, and it changes the mechanism the issue
assumed ("a backward walk of the primary key with a filter, or the poll index, or a sort"). The step-2 statement is

    SELECT xid::text, seq FROM workflow_changes
      WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
      ORDER BY xid DESC, seq DESC LIMIT 1

and `ORDER BY xid` resolved to the **SELECT-list output column** named `xid`, which is the expression `xid::text`.
PostgreSQL therefore sorted the decimal **strings**, and the primary key `(xid, seq)` cannot serve that order. The plan at
the bar case (MEASURED, `EXPLAIN (ANALYZE, BUFFERS, SETTINGS)`, first repetition):

    Limit  (cost=33801.71..33801.83 rows=1 width=40) (actual time=41.981..43.951 rows=1 loops=1)
      Buffers: shared hit=7413 read=17673 written=71
      ->  Gather Merge  (cost=33801.71..45796.35 rows=102804 width=40) (actual time=41.980..43.950 rows=1 loops=1)
            Workers Planned: 2
            Workers Launched: 2
            ->  Sort  (cost=32801.69..32930.19 rows=51402 width=40) (actual time=35.559..35.559 rows=1 loops=3)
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
not change statement 2's **plan**, which sorts in either regime. READ: cleat#4796 shipped `ORDER BY (xid::text)::xid8 DESC`; section 0b measures it.
MEASURED at 60 seeded rows: aliasing the output as `xid_text` and ordering by the bare column chose
`Index Scan Backward using workflow_changes_pkey`, with no `Sort`, and failed the plan guard.
UNMEASURED in this re-run: the alias's bar-case cost; run that variant on the bar-case seed to measure it.
MEASURED at 60 seeded rows: the same-type `xid::xid8` mutant B3 chose `Index Scan Backward using workflow_changes_pkey`, with no `Sort`, and failed the plan guard. UNMEASURED at the bar case: that alternative; running that form on the bar-case seed
would measure whether it folds to bare-column ordering and its cost. No parser-source claim is made here.

Re-derive it with the committed generator, which takes the base as an env knob; the case's own row prints
`p_xid=`/`p_seq=` and `control=stmt3|deleted=`, and it is the only case that runs:

```sh
# $PORT is the container's ephemeral port, as in Re-derivation below.
CLEAT_TEST_POSTGRES="postgres://postgres:postgres@127.0.0.1:$PORT/cleat?sslmode=disable" \
CLEAT_FEED_MEASURE_ONLY=digit_boundary CLEAT_FEED_MEASURE_XID_BASE=1000000 \
  go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 30m
```

**1e. The parameter values reach the planner, and the cutoff is one of them.** MEASURED: statement 2 with `$3 = 1`
returns 0 rows and with the real bound 1 row, and the two plans differ (`same_plan=false`); with `$2 = now() - 60 days`
and `$2 = now() + 1 day` the plans differ. `plan_cache_mode=auto` is printed on every row, and parameters bind through
`QueryContext`'s **unnamed** statement — a custom plan every execution, the same call the sweeper makes — so
`pg_prepared_statements` is never used (the plan's PREPARE alternative would have risked a generic plan).

**1f. The per-tenant inversion control.** MEASURED on every seeded case; every tenant with ≥ 500 rows lies in
[0.5 %, 2.0 %]. The one-tenant cases: 1.031 %. The 20-tenant case: **every** tenant 1.030–1.032 %
(`inversions=515` or `516` of 50,000 each). The 200-tenant case: min 0.980 %, median 1.040 %, max 1.040 %. A global
fraction reads ≈1 % even when every inversion sits in one tenant, which is the aliasing this control exists to catch
(and did catch, in an earlier revision: `g % 100` at 20 tenants put every inversion in tenant 20).

## 2. Method

**The three statements (historical cleat#4740 method; current step 2 is in section 0b).** Verbatim from `engine/store_change_feed_sweep.go` (read at `e6c4ca13`; the PR's comment edit
to that file's header shifts the lines, and the fidelity check compares text rather than line numbers), held in the
measurement file itself at that revision and checked against the sweeper on every run:

    -- ILLUSTRATION: the sweeper's statements, quoted verbatim from engine/store_change_feed_sweep.go at e6c4ca13; not an operator procedure.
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
table 2,818,048 bytes, wall 16.5 s. The feed is **unsealed** (`newFeedStore(…, false)`), so that width is an unsealed
state's.

**Stage 2's parameters, and which are chosen.** `rows_per_run=4` is Stage 1's measured mode. The **state width copies
Stage 1's distribution, not its median**: one row in four carries the p90 width and the rest the p50 width, each less
the 9 bytes of the generator's `{"k": "…"}` wrapper, so the generated rows' mean `length(state::text)` is **69.2**
against Stage 1's **68.8** (the seed row prints `state_len_min=14 state_len_max=235 state_len_mean=69.2` as the
control). The stride is derived from the three measured percentiles — `(p90 - p50) / (mean - p50)` = 4.0 — rather than
hardcoded. This matters because statement 2 is a sequential scan: its buffers scale with the **mean** row width, not
the median, and a uniform p50 seed understates them (an earlier revision seeded 14 bytes uniformly and read 17,944
buffers, 72 % of this run's 25,086). **30 days of span and a 1-in-97 inversion are CHOSEN**, not from the design:
section 6 of `docs/design/change-feed.md` describes the inversion phenomenon and gives no rate or span. 97 is prime, so
it is coprime to `rowsPerRun·tenants` for every tenant count used (asserted in the test). `def_name` is spread over 10
definitions (Stage 1 wrote one); the statements never filter on it, so it only widens the poll index.

**The generator, in full** (committed in `seedSynthetic`; order instances → payloads → heads → feed rows → ANALYZE):

```sql
-- ILLUSTRATION: seed data for the benchmark's scratch database.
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
--    $1 rows, $2 rowsPerRun, $3 tenants, $4 spanDays, $5 state p50, $6 state p90, $7 high-width stride, $8 xid base.
--    One row in $7 carries the p90 width, the rest the p50: Stage 1's distribution, so the mean width matches.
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
       jsonb_build_object('k', repeat('x', CASE WHEN (g - 1) % $7 = $7 - 1 THEN $6::int ELSE $5::int END)),
       (($8::bigint + g - CASE WHEN g % 97 = 0 THEN 5000 ELSE 0 END)::bigint)::text::xid8,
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

**The large first sweeps run one repetition, not five**, where their `DELETE` does: the task calls the first sweep "the
worst case, run once", and 5 × 770 k / 3.83 M deletes plus a VACUUM each is outside the budget. Those rows print
`reps=1 discarded=0`. `first_100k` is small enough to run five, and does. Statement 6 still runs 5 everywhere.

**Statement 3's P is read once, before the timed transaction.** In the timed transaction (bar (b)) statement 2 runs and
**its own result feeds statement 3** — one execution, exactly as the sweeper does — so the untimed pre-read is not
charged to bar (b). READ (`measureCase` in `engine/the_change_feed_sweeps_scan_cost_measure_test.go`):
the transaction row logs `sum_of_stmts_ms` from its own executions; the separately timed statement rows below
are different executions and their medians are not additive. The one-repetition first-sweep DELETE is measured
before the transaction, whose buffers have already been warmed by those earlier statements.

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
own `tenant_id = $1`; the access path should be unchanged — **INFERRED**. READ (`logStatementRow`): every statement row prints `rls=bypassed`.

**Analyze before measuring.** `ANALYZE` runs before every measurement and `autovacuum_enabled = false` is set on both
tables so a background autovacuum cannot move pages mid-table. READ (`printSeedRow`): the seed row prints `analyzed=yes`.

**What `scan_rows` counts (cleat#5018).** For each plan node whose name contains `Scan`, except `Bitmap Index Scan`,
(actual rows + `Rows Removed by Filter` + `Rows Removed by Index Recheck`) × loops, summed. It is defined for the plan
shapes the harness's self-test covers: seq, parallel seq, index-only, exact bitmap heap, lossy bitmap heap, and parallel
bitmap heap with recheck. On those it is the visible rows the scan nodes examined. It has two limits. A tuple rejected as
invisible (dead, or not yet visible) appears in no EXPLAIN counter, so it is not counted. `Subquery Scan`, `CTE Scan`,
`Function Scan`, `Values Scan`, `WorkTable Scan` and `Named Tuplestore Scan` match the name rule but read no heap, so a
plan containing one is outside the definition (the harness refuses such a plan); `Foreign Scan` and `Custom Scan` count
rows that are not heap rows and are refused the same way. A parallel node reports its per-loop rows, filter removals and recheck removals as three
independently rounded averages, so for it the count is approximate, off by at most 1.5 × loops per scan node. A lossy bitmap
heap scan reads every row on a lossy page and rejects some of them by recheck, and until #5018 those rejects were
missing from the count. MEASURED 2026-12-14 (postgres 16.14, the pinned image, 300,000 rows, `work_mem = '64kB'`,
`TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects`): `Heap Blocks: exact=600 lossy=3104`,
`Rows Removed by Index Recheck: 200519`, so `scan_rows` is 260,519 (30,000 rows + 30,000 removed by filter + 200,519
removed by recheck). The parser before this change reported 60,000, the rows the index matched. The same query at
`work_mem = '64MB'` runs an exact bitmap, has no recheck line, and reports 60,000. #4740's and #4863's step-2 plans carry
no `Rows Removed by Index Recheck` line (`Parallel Seq Scan`, `Parallel Index Only Scan`), so their numbers stand. The
section 3.1 `Bitmap Heap Scan` rows predate the `scan_rows` field, and this page does not record whether they were
lossy (no `Heap Blocks` line is on it), so no claim is made either way.

**A run prices every bar it crosses, not only the furthest.** When a case beyond the bar size crosses a bar (one or several, a single crossing included),
the run derives a crossing size for **each** bar it crosses, from that run's own figures. It labels each one DERIVED, and
states the actual crossing as UNMEASURED unless a case was run at it. Worked example, #4863's `first_5m` (figures from
PR #5015's body, MEASURED 2026-12-13):

| bar | at 1M (the bar case) | at 5M (`first_5m`) | crossed? | crossing size |
|---|---|---|---|---|
| (a) stmt 2 median, 250 ms | 42.4 ms | 554.0 ms (485.8..650.1) | yes, 2.2× | DERIVED about 2.6M rows: 1M + 4M × (250 − 42.4) / (554.0 − 42.4) |
| (c) stmt 2 hit + read, 50,000 | 25,086 | 125,086 | yes, 2.5× | DERIVED about 2.0M rows: 1M + 4M × (50,000 − 25,086) / (125,086 − 25,086) |
| (b) transaction, 5 s | 203.2 ms (164.6..245.9) | not given for this run | not crossed at 1M; 5M value not given | UNMEASURED |

PR #5015 priced (c) only. (a) was crossed too, at 2.2×, and was not priced, which is the defect this rule closes. Priced,
the interpolated (a) crossing is at a larger table than the interpolated (c) crossing. That orders the two ESTIMATES;
it is not an observed order of the actual crossings, and with (a) unpriced even that could not be stated. The two
endpoints are different case shapes (`steady_1m`, a steady 7-day feed; `first_5m`, a 30-day first sweep), so the line
is not between like cases, as #5015's was not. The straight line is a chord and the caveat is directional: time grew 13× (42.4 to 554.0 ms) over 5× the
rows, so growth is not linear, and this page's section 3.2 records the same superlinear growth for #4740's run. If the
curve is convex throughout the interval between the two points (the endpoint ratios alone cannot establish that), the
chord lies above it and reaches 250 ms at a smaller table than the curve
does, so about 2.6M would then be an **underestimate** of (a)'s crossing size. The buffer counts grew 5× over 5× the rows,
so (c)'s chord has no such known bias. Both actual crossing sizes are **UNMEASURED**: no case runs between 1M and 5M.
(b) is not stated for that run, because #5015's body gives no `first_5m` transaction time; section 3.2's 3,748.6 ms is
#4740's own run, and this paragraph does not mix runs. Pricing a crossing off the bar case decides nothing: the bars are
fixed at 1,000,000 and #4863's "measured-and-fine at 1M" stands.

## 3. Results

**Times** are medians of 4 (the first, cold-cache repetition discarded), except the `reps=1` large
first-sweep DELETE and transaction rows, which report a single execution (READ: `sweepDiscarded` and `measureCase`). **`buffers`** (`shared hit` + `shared read`)
is read from the **last** repetition, not a median: `EXPLAIN` returns one plan per execution, and the counter is
near-deterministic, but it is not the same repetition the median time comes from — so §1d's pasted first-repetition
plan shows a slightly different hit/read split (7,413 / 17,673) from the table's (7,797 / 17,289) with the same total.
`deleted` is the rows the DELETE removed; `removed_by_filter` is the plan's `Rows Removed by Filter` (loops-corrected); `removed_by_recheck` is its
`Rows Removed by Index Recheck` (loops-corrected, cleat#5018), which `scan_rows` includes.
Machine load average at the bar case: 3.67, 3.14, 2.85 over 1, 5 and 15 minutes — **a shared machine, so times are not
comparable across runs**.

### 3.1 The bar case and the other steady states

| case | rows | stmt | median ms | buffers (hit+read) | deleted | removed by filter | plan |
|---|---|---|---|---|---|---|---|
| `steady_1m` (BAR) | 1,000,000 | 2 | **37.0** | **25,086** (7,797 / 17,289) | 0 | 874,992 | `Limit` → `Gather Merge` → `Sort` → `Parallel Seq Scan` |
| `steady_1m` | 1,000,000 | 3 | 27.4 | 131,884 | 125,060 | 0 | `Bitmap Heap Scan` on `workflow_changes_pkey` |
| `steady_1m` | 1,000,000 | 6 | 91.4 | 57,429 | 50,000 | 0 | `Hash Anti Join` over 2 `Seq Scan`s |
| `steady_1m` | — | **2+3+6** | **153.5** | — | — | — | the whole transaction |
| `steady_1m_20tenants` | 1,000,000 | 2 | 10.6 | 13,142 | 0 | 43,748 | `Bitmap Heap Scan` on `idx_workflow_changes_poll` + `Sort` |
| `steady_1m_20tenants` | 1,000,000 | 3 | 3.1 | 10,029 | 6,255 | 0 | `Delete` |
| `steady_1m_20tenants` | 1,000,000 | 6 | 10.2 | 9,982 | 2,500 | 190,000 | `Hash Anti Join` |
| `steady_1m_20tenants` | — | 2+3+6 | 48.1 | — | — | — | |
| `steady_1m_200tenants` | 1,000,000 | 2 | 0.8 | 1,314 | 0 | 4,372 | `Bitmap Heap Scan` on the poll index + `Sort` |
| `steady_1m_200tenants` | 1,000,000 | 3 | 0.4 | 1,006 | 628 | 0 | `Delete` |
| `steady_1m_200tenants` | 1,000,000 | 6 | 5.9 | 4,038 | 250 | 199,000 | `Hash Anti Join` |
| `steady_1m_200tenants` | — | 2+3+6 | 9.4 | — | — | — | |
| `steady_1m_dayafter` | 233,278 | 2 | 32.6 | 25,086 (795 / 24,291) | 0 | 199,995 | `Sort` over a `Seq Scan` |
| `steady_1m_dayafter` | 233,278 | 3 | 47.8 | 59,217 | 33,334 | 0 | `Delete` |
| `steady_1m_dayafter` | 233,278 | 6 | 63.9 | 4,851 | **0** | 0 | `Hash Anti Join` |
| `steady_1m_dayafter` | — | 2+3+6 | 130.9 | — | — | — | |

**The multi-tenant result is the opposite of the expectation stated before the measurement.** At a fixed table size the
primary key has no tenant prefix, so statement 2 was expected to be roughly tenant-count-invariant while a
`tenant_id`-leading index would fall as 1/T. Measured, statement 2's cost **falls** as tenants rise — 37.0 ms at 1
tenant against 0.8 ms at 200 — because the planner switches from a `Parallel Seq Scan` over the whole table to a
`Bitmap Heap Scan` on `idx_workflow_changes_poll (tenant_id, def_name, xid, seq)`, which fetches only the tenant's
5,000 rows and then sorts them. The poll index does not serve the `ORDER BY`, but it serves the `tenant_id` filter. The
prediction was wrong; the numbers are what is reported.

### 3.2 The first sweeps, and what size does

| case | rows | stmt | median ms | buffers | deleted | plan |
|---|---|---|---|---|---|---|
| `first_100k` | 100,000 | 2 | 19.9 | 2,496 | 0 | `Sort` over `Parallel Seq Scan` |
| `first_100k` | 100,000 | 3 | 16.9 | 81,177 | 76,718 | `Seq Scan` + filter |
| `first_100k` | 100,000 | 6 | 5.3 | 5,744 | 5,000 | `Hash Anti Join` |
| `first_100k` | — | 2+3+6 | 40.9 | — | — | |
| `first_1m` | 1,000,000 | 2 | 75.3 | 25,086 (7,709 / 17,377) | 0 | `Sort` over `Parallel Seq Scan` |
| `first_1m` | 1,000,000 | 3 | 620.8 (reps=1) | 810,932 | 766,722 | `Delete` |
| `first_1m` | 1,000,000 | 6 | 82.6 | 57,429 | 50,000 | `Hash Anti Join` |
| `first_1m` | — | 2+3+6 | 516.9 (reps=1) | — | — | |
| `first_5m` | 5,000,000 | 2 | **421.3** | **125,086** (570 / 124,516) | 0 | `Sort` over `Parallel Seq Scan` |
| `first_5m` | 5,000,000 | 3 | 2,789.4 (reps=1) | 4,054,314 | 3,833,437 | `Delete` |
| `first_5m` | 5,000,000 | 6 | 516.1 | 287,138 | 250,000 | `Hash Anti Join` |
| `first_5m` | — | 2+3+6 | 3,748.6 (reps=1) | — | — | |

**Where the bars would be crossed.** At 5,000,000 rows statement 2 is 421.3 ms (bar (a) is 250 ms) and 125,086 buffers
(bar (c) is 50,000); the first-sweep transaction is 3,748.6 ms, still under bar (b)'s 5 s. The cost between 1 M and 5 M
grew 11.4× in time and 5× in buffers at 5× the rows, so the time growth is superlinear on this machine (the sort's
input grows; the bar-case 1 M plan read partly from cache). **The bars are fixed at 1,000,000 and this task does not
move them**; a feed that reaches five million rows is a case for the maintainer, not for this measurement.

`first_5m`'s row comes from a second run of that case alone, because the first run was invoked without
`CLEAT_FEED_MEASURE_INDEX_BUILD_TIME` and the build timings below would otherwise have come from a different table
instance. Its seed is the same shape (`state_len_mean=69.2`) and it prints `stage=real|UNMEASURED (cut)`, so the
recorded Stage 1 shape was copied.

### 3.3 The candidate indexes, measured at the bar case before any choice

Both candidates were created **in the bar case's freshly seeded 1,000,000-row, one-tenant database**, after its baseline
run, and dropped afterwards. Every measurement case begins by dropping both names, so the "before" rows stay
reproducible once a future migration exists.

| candidate | index build (ms) | stmt 2 median ms | stmt 2 buffers | stmt 2 removed by filter | stmt 3 ms | transaction ms | plan |
|---|---|---|---|---|---|---|---|
| *(none — the baseline)* | — | 37.0 | 25,086 | 874,992 | 27.4 | 153.5 | `Sort` over `Parallel Seq Scan` |
| `(tenant_id, xid, seq)` | 332 | 38.3 | 25,086 | 874,986 | 27.9 | 164.1 | **not used at all** — the plan is identical to the baseline |
| `(tenant_id, changed_at, xid, seq)` | 233 | **20.1** | **4,730** | **0** | 28.6 | 141.8 | `Parallel Index Only Scan` on it, then `Sort` |

**Both transaction columns use one statement-2 execution each** — the plain `QueryRowContext` whose result feeds
statement 3, the same call the sweeper makes — so they are comparable. An earlier revision ran an extra
`EXPLAIN ANALYZE` of statement 2 inside each candidate transaction and not in the baseline, which charged both
candidates a full extra statement-2 execution (about 30 ms at this size) the baseline did not pay; the candidates'
transaction numbers here are lower than that revision's for that reason, not because the indexes changed.

**Neither candidate meets a bar, so neither ships.** The `changed_at`-leading index is the one that helps: it removes
the 874,992-row filter rejection and cuts statement 2's buffers 5.3× and its time 1.8×, because the index carries the
cutoff predicate — **but it could not serve the historical `ORDER BY xid::text DESC`, so the sort remained**, and the result is still 20.1
ms and 4,730 buffers against bars of 250 ms and 50,000. The `tenant_id`-leading candidate is **not used**: the plan is
the same `Sort` over a `Parallel Seq Scan` as the baseline, with the same 25,086 buffers and a cost estimate within
0.03 % (33,813.34 against 33,801.71), so its 38.3 ms was inside the baseline's spread (35.6–38.8), while its 164.1 ms
transaction exceeded the baseline's 149.6–158.5 spread (READ: the historical numbers above).
The historical timings alone do not establish the cause of that difference. The direction is the one the issue predicted — a tenant-leading index cannot help at one tenant — though the
baseline here is a sequential scan rather than the primary key, because that run’s order was textual (READ: historical statement above).

**The `CREATE INDEX` build times for the operator-facing upgrade cost**: 332 ms and 233 ms at 1,000,000 rows; **2,214 ms**
and **1,381 ms** at 5,000,000 rows (MEASURED, timed around the statement on `first_5m`'s table in the second run of
that case, then dropped). The index entries do not carry `state`, so the wider seed does not change them; the heap
scan the build performs does. No migration ships, so these are recorded for whoever revisits the bar.

## 4. What this did not measure

* **A production-sized feed.** One container on one machine. The bars, the plans and the growth are measured; the
  absolute numbers are not a production prediction.
* **`steady_100k` and `steady_5m`** — declared out of scope before the clock started: the bars are fixed at 1,000,000,
  and the first-sweep cases carry the size response. What would measure them: the same case with `span=8d` at that size.
* **The seed is a freshly built, compact table.** A production steady-state table has been swept daily for months, so
  bloat and free space move some of statement 2's heap accesses from `shared hit` to `shared read`. Bar (c) counts hit +
  read, so the **verdict is robust to that; the time is optimistic.**
* **The feed is unsealed, and its state width is Stage 1's distribution.** The seed copies p50 14 / p90 235 (one row in
  four at the p90), and its mean `length(state::text)` is 69.2 against Stage 1's 68.8, so statement 2's buffers are read
  at the measured mean width. A deployment whose state is **sealed**, or uniformly at the p90, is wider still: at the
  p90 width uniformly, the page's own estimate is about 2.5× the pages per row, which would read more buffers than the
  bar case's 25,086. What would measure it: seeding `state_high_every = 1` in `runRealStage`'s derived shape.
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
   the seed, not of the sweeper; after cleat#4796 it is retained for comparability, with a numeric sort (MEASURED in section 0b).
3. **The bar-case seed copies Stage 1's state-width DISTRIBUTION, not a uniform width.** One row in four carries the
   p90 width, so the mean is 69.2 bytes against Stage 1's 68.8; a uniform p50 seed would read 17,944 buffers — 72 %
   of this run's 25,086, and 36 % of bar (c)'s value rather than 50 % — and would make bar (c) look further from its
   bar than the measured mean width supports. Bar (c) is therefore read at the measured mean width, and a uniformly
   p90 (or sealed) feed would read more — §4 says what would measure it.
4. **Skip registration.** `TestTheChangeFeedSweepsScanCost` fails rather than skipping when the DSN is unset. The
   lossy-bitmap fixture (cleat#5018) skips without one, with one skip site that fires before any connection. That site
   is a line in `scripts/skip-baseline.txt` and has no skip-ledger fragment, because no CI job builds the
   `pgfeedmeasure` tag (cleat#5018).
5. **The large first sweeps (`first_1m`, `first_5m`) run one repetition** (§2), and their medians are the single run;
   `first_100k` runs five.
6. **Both candidate indexes are always measured at the bar case** — there is no env gate; the decision needs them, and
   the extra work is a few seconds.
7. **The 5 M `CREATE INDEX` build time** is produced only when `CLEAT_FEED_MEASURE_INDEX_BUILD_TIME` names a candidate
   (this run used `both`, in a second run of `first_5m` alone); otherwise the row says UNMEASURED.
8. **The digit-boundary case is opt-in** (`CLEAT_FEED_MEASURE_ONLY=digit_boundary` + `CLEAT_FEED_MEASURE_XID_BASE`), so
   the default run does not carry a seed whose digit widths cross; §1d gives its command. READ: after cleat#4796 it is the numeric-order positive control (section 0b).
9. **`removed_by_filter` is loops-corrected** so a parallel node's per-loop count is not read as a total.
10. **`SETTINGS` printed one non-default setting**, `search_path = 'public, pg_temp'`, set by the scratch-database
    applier. No planner setting was changed.

## Re-derivation

```sh
# one PostgreSQL 16.14 container, ephemeral host port
NAME="cleat-4740-measure-$$-$(date +%s)"
docker run --rm -d --name "$NAME" -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cleat -p 127.0.0.1::5432 \
  mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b
PORT=$(docker port "$NAME" 5432/tcp | sed 's/.*://')

CLEAT_TEST_POSTGRES="postgres://postgres:postgres@127.0.0.1:$PORT/cleat?sslmode=disable" \
CLEAT_FEED_MEASURE_INDEX_BUILD_TIME=both \
  go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 150m

docker rm -f -v "$NAME"
```

The run takes about 149 s and peaks at 692,142,080 bytes of RSS — 660 MiB (MEASURED, `/usr/bin/time -l`, 2026-12-05). It
creates and drops its own scratch databases; it touches no other database. `CLEAT_FEED_MEASURE_SKIP` cuts case ids,
`CLEAT_FEED_MEASURE_ONLY` keeps only the ids it names (and cuts Stage 1, which then reports that it copied the recorded
shape), and `real` is Stage 1's id.

```sh
# the lossy-bitmap fixture (cleat#5018): its own container, because it creates and drops a per-run scratch database
# (cleat_scanrows_lossy_<pid>_<suffix>) on the server it is given, and compares exactly only on the pinned image.
# Run it as a standalone script or paste it whole: the leading "(" opens a subshell, so the EXIT trap fires when the
# recipe ends and not when your interactive shell does. A unique name is chosen and written to a record file BEFORE the
# container exists, so cleanup can find it even if `docker run` was interrupted after creating it. The record is
# deleted only after `docker ps -a` has SUCCEEDED and shown the name absent; on a failed listing or a surviving
# container the record is kept and the recipe exits non-zero, whatever the test's own status was.
(
NAME="cleat-5018-lossy-$$-$(date +%s)"
REC="${TMPDIR:-/tmp}/$NAME.record"
echo "$NAME" > "$REC" || exit 1
cleanup() {
  docker rm -f -v "$NAME" >/dev/null 2>&1
  if ! left=$(docker ps -a --filter "name=^${NAME}\$" --format '{{.Names}}'); then
    echo "REMOVAL UNVERIFIED: $NAME  (record kept in $REC; check by hand: docker ps -a, docker rm -f -v $NAME)" >&2
    exit 1
  elif [ -n "$left" ]; then
    echo "CONTAINER NOT REMOVED: $NAME  (record kept in $REC; remove it by hand: docker rm -f -v $NAME)" >&2
    exit 1
  fi
  rm -f "$REC"
}
trap cleanup EXIT
docker run -d --rm --name "$NAME" -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=cleat -p 127.0.0.1::5432 \
  mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b || exit 1
# bounded readiness wait: 60 tries, then fail (the trap removes the container)
ready=0
for _ in $(seq 60); do
  docker exec "$NAME" pg_isready -q -U postgres -h 127.0.0.1 && { ready=1; break; }
  sleep 1
done
[ "$ready" = 1 ] || { echo "postgres not ready after 60 s" >&2; exit 1; }
# the port lookup must SUCCEED and yield a number: an empty PORT would aim the test's DROP/CREATE DATABASE at
# localhost's default port, on whatever server answers there.
ports=$(docker port "$NAME" 5432/tcp) || { echo "docker port failed for $NAME" >&2; exit 1; }
PORT=$(printf '%s\n' "$ports" | head -1 | sed 's/.*://')
case "$PORT" in
  ''|*[!0-9]*|0) echo "no numeric published port for $NAME: '$ports'" >&2; exit 1 ;;
esac
CLEAT_TEST_POSTGRES="postgres://postgres:postgres@127.0.0.1:$PORT/cleat?sslmode=disable" \
CLEAT_FEED_MEASURE_LOSSY_EXACT=1 \
  go test ./engine/ -tags pgfeedmeasure \
  -run '^TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects$' -count=1 -v -timeout 5m
)
```

```sh
# the statement-fidelity and scan_rows parse checks alone, no container (their mutants redden it; it also parses a
# captured lossy plan):
CLEAT_FEED_MEASURE_SELFTEST_ONLY=1 go test ./engine/ -tags pgfeedmeasure \
  -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v
```
