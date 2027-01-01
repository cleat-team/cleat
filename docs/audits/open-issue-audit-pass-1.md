# Open-issue audit, pass 1: the 25 lowest-numbered unassigned issues

**Measurement, not a fix.** Nothing in this pass closed, labelled, edited or commented on an
issue. Every issue named here is still open. The report records, for 25 issues, whether the tree
and the merged history already answer the issue's ask, and where they do not, what is still
missing.

Read on `develop` at `c6d3425c1e1517af6f330e74829e893dc9e5d61d` (2026-12-12). Every present-tense statement below ("still open", "Open, still true (24)", the
reconciliation row reading "**Still true**") is the state at that date.

**Update 2026-12-29 (cleat#5365):** #3782 and #3792 have closed since this pass. Their entries
under "Open, still true (24)" carry a dated note, and the "Still true" verdict for #3782 in the
reconciliation table below is superseded by it. No other entry was re-checked.

Refs #4931

## Labels used below

- **MEASURED** — a command was run in this pass and its output is quoted or summarised.
- **READ** — a line of the tree at the commit above, or a line of a merged diff.
- **REPORTED** — a number or result stated by an issue comment; not re-derived here.
- **UNMEASURED** — the status could not be established, with what would settle it named.

## The rule this report applies

Quoted from the body of #4931:

> **Fixed** requires a commit whose subject names the issue **and** whose diff answers the ask —
> or, for docs, the page saying the new thing. A commit that only says "Refs"/"mentions" the
> issue is NOT evidence.

Applied as three buckets:

- **Fixed** — a merged commit on `develop` whose **subject** names the issue and whose diff
  answers the ask, or a documentation page that states the new thing.
- **Still true** — no such commit exists and the tree still lacks what the issue asks for. A
  behaviour that was not reproduced in this pass is still still-true when the code path it needs
  is unchanged; the row says it was not reproduced.
- **UNMEASURED** — the status cannot be established in the tree. It needs an environment run (a
  cluster, a container, a flaky race) or an owner decision (whether a shipped mechanism
  supersedes the issue). The row names what would settle it and who could settle it.

## The window

Two counts, so "unassigned" is not a filtering artefact, and then the numbered list the window is
actually taken from — a set, not a total:

```
gh issue list --repo cleat-team/cleat --state open --limit 1000 --json number --jq length
# 104
gh issue list --repo cleat-team/cleat --state open --limit 1000 --json number,assignees \
  --jq '[.[]|select(.assignees|length==0)]|length'
# 104
gh issue list --repo cleat-team/cleat --state open --limit 1000 --json number,assignees \
  --jq '.[]|select(.assignees|length==0)|.number' | sort -n > win.txt
wc -l < win.txt
# 104
head -25 win.txt > win25.txt
```

The two 104s are counts of the same population derived two ways; the numbered list is what the
window is taken from, and `win25.txt` was diffed against the 25 numbers written out by hand
below with `comm -3` (empty). The 26th line is #3891.

The 25 lowest numbers with an empty assignee list:

1381, 1985, 3552, 3606, 3647, 3723, 3724, 3725, 3739, 3759, 3760, 3762, 3768, 3776, 3782, 3792,
3806, 3817, 3848, 3867, 3874, 3881, 3884, 3889, 3890.

**The next pass starts at #3891.**

**#3825 sits inside the numeric range and is excluded.** It was the one assigned issue in the
range and it closed on 2026-12-12T21:49:10Z. The state filter was controlled in both directions:
the `--state open` query does not contain #3825 and the `--state all` query does
(MEASURED 2026-12-12, `any(.[]; .number == 3825)` → `false` / `true`). Without the second
direction, "absent from the open list" would be true of every closed issue by construction.

## Fixed (0)

No issue in this window meets the rule's bar. The heading is kept, rather than dropped, so that
the empty list is a result and not an omission.

Five near-misses show where the rule drew the line. Each is a commit that a grep for the issue
number finds and that a reader could mistake for the fix:

- **#3723** — `2e073edf`, subject: `feat(worker): the idle backoff counts completed passes over
  the tenant list, with --idle-pass-period (cleat#3552) (#4714)`. The subject names #3552, not
  #3723. The code is the mechanism #3723 proposes; whether it supersedes #3723 is an owner
  decision, so #3723 is UNMEASURED below, not fixed.
- **#3759**, **#3760**, **#3762** — `59db4528`, subject: `fix(chart): refuse a helm upgrade from
  0.5.x while 0.5.x workers are running, and document stop-first for every shape (cleat#3758)
  (#3763)`. It names #3758; it does not remove the guard (#3759), add a binary `--migrate-only`
  refusal (#3760) or change the image-tag default (#3762).
- **#3606**, **#3724**, **#3725** — `bf7b8f4e`, subject: `docs(sharding): sharding is
  EXPERIMENTAL in 0.6.0 (owner decision D80) (#3734)`. It names #3734, mentions the sharding
  issues in its body and labels the feature experimental; it changes none of their code.
- **#3768** — `8e250b2b`, subject: `fix(chart): the Deployment leaves spec.replicas to the
  autoscaler, so helm upgrade stops conflicting under Helm 4 (cleat#3761) (#3769)`. It answers
  the autoscaler-on conflict shape, not the HPA-off shape #3768 measures. The row below says
  which shape each covers.
- **#1381** — `0009dbe8`, subject: `fix: the WASI surface gets a stated policy — 46 bucketed, 30
  refused (#1462)`. It names #1462 in its subject and #1381 only in its body — where it says
  `Closes #1381`. The issue closed on 2026-09-13, minutes after that commit, and was reopened on
  2026-11-18 for the preview-2 allowlist, which is still missing.

## Open, still true (24)

- **#1381** — WASI policy. The preview-1 policy table exists (`engine/wasi_policy.go`), but
  preview 2 has no allowlist: `engine/component_cgo.go:1851` calls
  `C.wasmtime_component_linker_add_wasip2(linker)` inside an `allow_shadowing` bracket
  (`:1795`). The commit that added the table names #1462 in its subject and #1381 only in its
  body, so it is not rule-qualifying evidence; its body does say `Closes #1381`, and the issue
  was closed on 2026-09-13 and reopened on 2026-11-18 for the remaining work (MEASURED:
  `git show -s --format=%s 0009dbe8` names #1462; timeline read; READ).
- **#1985** — reset a run to step N, or fork it. Nothing built: `git grep -n 'reset_from' --
  migrations/ engine/ cmd/` is empty (MEASURED). Control: `continued_from`, the field the
  proposed design would mirror, is present (`engine/a_child_count_and_original_child_run_ids_read_from_leases_not_instances_test.go:92`,
  MEASURED).
- **#3552** — design for creating tenants over the API and acting for many tenants. Most of it
  shipped: the commits whose subjects name #3552 (B2a–d, B3a, B3b, key rotation, and `2e073edf`
  for the rotating claim) are listed in the Method table below (MEASURED). Still missing, per the
  issue's own 2026-12-02 decision comment (READ): item 5a (a lone busy tenant under-served by
  the one-claim-per-visit share) is deferred, item 5b (held runs and `--concurrency`) waits for
  #4684, and MySQL is single-tenant by construction. Several load and scale rows in that comment
  are UNMEASURED there and were not run here.
- **#3606** — tenant suspend and resume answer 501 on a sharded worker.
  `cmd/cleat-worker/api_admin_provision.go:316-318` still returns nil for
  `*engine.ShardedStore`, so a sharded deployment cannot reach the flag through the API (READ).
  `bf7b8f4e` names #3734 in its subject and #3606 only in its body (MEASURED).
- **#3647** — known-live: follow-ups from the review of #3643. Notes 1 and 3 shipped
  (`68acda56`); the session-context finding was fixed in `3d8cebc6` and pinned by tests in
  `d1154f9b` and `e7e33a9f` (all four subjects name #3647 — MEASURED). The issue stays open on
  its last status comment (2026-11-08,
  REPORTED): any driver or pooler other than `go-mssqldb` `v1.11.2`, `READ_COMMITTED_SNAPSHOT`
  on, and an audit of code outside `auth/` and `engine.MSSQLStore` that sets a session context.
  The tree has moved on one of those: `go.mod:25` now pins `go-mssqldb` `v1.12.0`, and the
  measurement was made on `v1.11.2` (READ). The audit has not been done: a census of setter
  sites finds them in `engine/plugindb_tenant.go`, `cmd/cleatctl/droptenant_mssql.go`,
  `plugins/auditlog/migrations.go`, `plugins/eventtriggers/migrations.go`,
  `plugins/plugintest/`, `scripts/upgrade-from-v040/sqlq/main.go` and the `migrations/mssql/*.sql`
  procedure bodies, with no conclusion recorded for them (MEASURED with
  `git grep -nE 'EXEC(UTE)? (sys\.)?sp_set_session_context' -- '*.go' '*.sql'`; the two
  documentation hits quoting the statement were excluded).
- **#3724** — a normal start verifies only the first shard's schema version.
  `cmd/cleat-worker/main.go:2039` runs `verifySchema` against the first database, and the other
  shards get only `refuseForeignChain` (`:1982`) (READ). No subject-naming commit (MEASURED).
- **#3725** — a shard built with the old `psql` loop is not adopted by `--migrate-only`. The
  limitation is real and already documented at `docs/sharding.md:16` and `:192` (READ); no
  adoption path is built, so the ask is not met. The issue proposes no build, so whether to keep
  it open as a documented limitation or close it is a judgement for its owner, not a fix status
  this pass can change.
- **#3739** — eight `cmd/cleat-worker` tests assert over every request arriving on their
  `httptest` port. Sampled: `a_replay_resolves_its_secret_references_test.go:26` does
  `atomic.AddInt32(&gotRequests, 1)` for every arrival and `:60` asserts the count is 0;
  `a_named_service_reaches_a_registered_endpoint_test.go:87-94` sets `reachedNamed` /
  `reachedCatchAll` on any request (READ). No subject-naming commit (MEASURED).
- **#3759** — remove the stop-first upgrade guard after 0.6.0. The guard is still present:
  `charts/cleat/templates/upgrade-guard.yaml`, `charts/cleat/templates/_upgrade-guard.tpl`,
  `charts/cleat/values.yaml:115` (`allowLiveWorkers: false`), and
  `docs/operations/upgrading.md:62` still documents the stop-first step. `Chart.yaml:6` is
  `appVersion: "0.7.1"`, so 0.6.0 has shipped (READ). `59db4528` names #3758 (MEASURED).
- **#3760** — `--migrate-only` refuses while `admin.workers` shows live heartbeats. Not built:
  `git grep -nE 'admin\.workers' -- cmd/cleat-worker/main.go` is empty (MEASURED). Control:
  `git grep -nE 'allow-live|LiveWorkers' -- cmd/cleat-worker/` hits only a test name that
  contains "LiveWorkers", an unrelated match.
- **#3762** — the chart's `image.tag` defaults to `latest`. `charts/cleat/values.yaml:10` is
  `tag: latest` and `pullPolicy: IfNotPresent`; `charts/cleat/templates/deployment.yaml:45` uses
  `{{ .Values.image.tag }}` directly, so the chart never falls back to `Chart.yaml:6`
  (`appVersion: "0.7.1"`) (READ).
- **#3768** — with the HPA off, `helm upgrade` after a manual non-zero `kubectl scale` conflicts
  on `.spec.replicas` under Helm 4 server-side apply. `charts/cleat/templates/deployment.yaml:14-16`
  renders `replicas: {{ .Values.replicaCount }}` behind
  `{{- if not .Values.autoscaling.enabled }}`, and `charts/cleat/values.yaml:223` has
  `enabled: true`. With the default values the chart therefore does not write the field — but
  the scenario in this issue is HPA **off**, where the guard's `not` branch is exactly what
  renders `replicas`, so the guard is in the failing path. The accommodation the issue asks for
  (surviving a manual scale plus `helm upgrade`, or documenting `--force-conflicts`) is nowhere:
  `git grep -n 'force-conflicts' -- charts/ docs/` is empty (MEASURED; control: `git grep -c
  'force' -- charts/` hits). The near-miss `8e250b2b` changed the autoscaler-ON shape (#3761) and
  does not touch this one. Helm 4.3 was not re-run here.
- **#3776** — a blind index for `query_state` equality search on deployments that seal payloads.
  Not built: `git grep -niE 'blind[ _-]?index' -- '*.go' '*.sql' '*.yaml'` is empty (MEASURED).
  Control: `git grep -n 'blind' -- cleat/backendkit/responses.go` hits `:73`.
- **#3782** — a parent waiting on a child that has already finished can sleep a full 30 s poll.
  `engine/children.go:358-359` records the await EMPTY and suspends with no deadline;
  `engine/executor.go:552` supplies `time.Now().Add(30 * time.Second)` when the deadline is zero
  (READ). No subject-naming commit (MEASURED), and the issue's own 1-in-4 reproduction is not
  re-run here. The race itself is undiagnosed in the issue; the 30 s fallback that makes the
  symptom possible is unchanged.
  **UPDATE 2026-12-29: closed.** Fixed by `460e91416` (PR #5308, "cleat#3782: a parent awaiting
  an already-finished child wakes at once"; issue closed 2026-12-28; READ, `gh issue view 3782
  --json state,closedAt`). The 30 s fallback is still there (`engine/executor.go:580`) and is
  not the fix: the await now carries `ChildWake: newChildWake([]string{runID}, false)`
  (`engine/children.go:362`), and the parent's finalize share-locks the awaited children, reads
  whether they are settled, and sets `next_wake_at` to now when they are (`engine/child_wake.go`
  header comment; READ). The paragraph above is the state at 2026-12-12 and is kept as written.
- **#3792** — first-run messages that point away from the cause, or alarm on a healthy run.
  `0380a800` names #3792 in its subject and answers items 1, 2, 3, 5 (message only), 6 and 9
  (MEASURED; diff read). Still open: item 4, `docs/tutorials/quick-start.md` carries no W003
  sentence (MEASURED: no match for `W003`), which the issue's 2026-11-13 comment records as left
  visible on purpose and deferred; item 7, `cmd/cleat-worker/apikeyfile.go:185` still prints the
  `=== CLEAT API KEY (auto-generated — no keys were configured) ===` banner, which the comment
  records as an owner question; item 8, `cmd/cleat/main.go:1380` still prints
  `Deployed workflow %q version %d ...` with no "replaced" wording (READ).
  **UPDATE 2026-12-29: closed, with item 7 not changed.** `096a8def8` (PR #5281, "cleat deploy
  says when a redeploy replaced the existing bytes; quick-start explains the expected W003";
  issue closed 2026-12-27) answers items 4 and 8: `docs/tutorials/quick-start.md:205` now says
  `cleat build` prints a `W003` warning for the scaffold's `Hello` function, and
  `cmd/cleat/deploy_target.go:701` prints `  Replaced the existing definition: version %d held
  different bytes.` after the `Deployed workflow` line, **on a PostgreSQL direct deploy only**
  (the HTTP, MySQL and SQL Server paths cannot report it; READ, the commit message). Item 7 is
  still as described: `cmd/cleat-worker/apikeyfile.go:185` prints the `=== CLEAT API KEY
  (auto-generated — no keys were configured) ===` banner (READ), which the issue's comment
  records as an owner decision and not a change. The paragraph above is the state at
  2026-12-12 and is kept as written.
- **#3806** — `WaitForEvent` grows a waiting run's history without bound. The backoff half
  shipped: `engine/wait_for_event.go:60-61` sets `eventRecheckMs = 6000` and
  `eventRecheckMaxMs = 300_000`, and `9c9118b7`, `78e4ea72` and `3e2e5e0b` name #3806 in their
  subjects (MEASURED; constants READ). What is left is the total: the issue's 2026-11-22
  measurement records about 24 events an hour and a `compaction_state` growth of about 3 KB an
  hour, bounded in rows by compaction but not in total (REPORTED). An engine-level wait that
  records none — the "Option B" the issue names — is not built. The 2026-11-22 arm was not
  re-run here.
- **#3817** — the `!cgo` worker tests run in no CI job. The only non-comment `CGO_ENABLED=0`
  executions in the workflows are `ci.yml:5495` (`go build ./cmd/...`) and
  `ecosystem-ci.yml:73` (`go install ./cmd/cleat`); neither runs a test, and
  `git grep -nE 'CGO_ENABLED=0 +go +test' -- .github/workflows/` finds nothing (MEASURED). The
  test `TestAWorkerWithoutWasmtimeRefusesAndSaysWhatToDo` is named in no workflow, script or
  Makefile (MEASURED).
- **#3848** — SQL Server refuses a scalar workflow input. `migrations/mssql/001_schema.sql:658`
  (`ck_workflow_instances_input`) and `:685` (`ck_workflow_schedules_input`) still read
  `CHECK (isjson([input])=(1))`, the one-argument form that is 0 for a bare scalar (READ).
- **#3867** — TypeScript Tier 2's path filter does not cover the worker, engine, cleatctl or
  migrations. The workflow lists `packages/cleat-ts/**`, the four `crates/*` SDK crates, the
  `cmd/cleat-ts-*/**` tools, `cmd/cleat/**`, `tests/typescript/**`, `examples/ts-workflow/**`,
  `wasm/**`, `python-sdk/**`, `go.mod`, `go.sum` and itself; it has no `engine/**`,
  `cmd/cleat-worker/**`, `cmd/cleatctl/**`, `cleat/**` or `migrations/**` item (MEASURED). The
  census is anchored to the list item: `grep -c 'cleat/**'` on the file returns **2**, from the
  two `cmd/cleat/**` items, while the anchored `grep -cE '^ +- "cleat/\*\*"'` returns **0**. The
  loose count would make the bare `cleat/**` path look listed; `cmd/cleat-ts-*/**` does not
  contain the substring `cleat/`, so no pattern anchored on `cleat/**` can match it.
- **#3874** — three event-triggers counters are incremented and never read, and plugins have no
  metrics surface. `eventsProcessed`, `eventsDeadLetter` and `awaitersReconciled` are declared at
  `plugins/eventtriggers/plugin.go:41-47`, incremented at `background.go:149`, `:206` and
  `reconcile.go:378`, and the only `.Load()` is in a test (MEASURED).
- **#3881** — Python on `--runtime wazero` cannot be built. The build still runs
  `wasm-tools component decompose` at `python-sdk/scripts/build_wasm.py:775` (READ), and
  `engine/python_wasm_e2e_test.go:76-79` records that the subcommand is absent from every
  release tried, 1.200.0 through 1.261.0. No subject-naming commit (MEASURED).
- **#3884** — MySQL `audit_events.metadata` is a `JSON` column. `plugins/auditlog/migrations.go:44`
  is still `metadata    JSON DEFAULT ('{}')` on the MySQL branch (the PostgreSQL branch uses
  `JSONB`), so a number outside what MySQL's JSON type keeps exactly is rewritten on storage
  (READ).
- **#3889** — `pgvector.search` accepts a metadata filter and never applies it.
  `plugins/pgvector/host_functions.go:57` declares `Filter map[string]any`, and it is the only
  reference in the plugin's non-test code (MEASURED). The search builds its `WHERE` from
  `tenant_id` and `collection_id` only (`:136-153`), even though the comment directly above it
  (`:132`) says "Build a query with optional filter on metadata" (READ).
- **#3890** — `pgvector` cannot ship in the worker. The import is commented out at
  `cmd/cleat-worker/main.go:108-119`, whose comment explains that the plugin's migration creates
  a `vector(1536)` column unconditionally; `plugins/pgvector/plugin.go:127` is `vector(1536)`
  while `pgvector_collections` carries a `dimensions` column (`:113`); the only indexes are the
  two B-trees at `:133-136`, and no HNSW or IVFFlat index is created in the plugin's Go sources
  or SQL (MEASURED: `git grep -niE 'hnsw|ivfflat' -- '*.go' '*.sql'` is empty);
  `upsert_batch`/`UpsertBatch` appears nowhere in the tree (MEASURED);
  `plugins/index.yaml:11-18` still lists pgvector as `bundled: true`, "Ships with cleat-worker
  binary", which is not true of the shipped binary (READ).

## UNMEASURED (1)

- **#3723** — idle backoff counts ticks. The mechanism shipped in `2e073edf`, whose subject names
  #3552 (MEASURED), and it covers PostgreSQL and SQL Server only. The issue has no comments
  (MEASURED) and is parked by an owner decision. **What would settle it:** an owner comment on
  #3723 saying whether the shipped mechanism supersedes it, including whether the
  PostgreSQL/SQL Server-only coverage is acceptable. Only the owner can settle this; no tree
  check can.

## Method: the merged-history search, per issue

One loop over all 25 issues, against `origin/develop` only, so every hit is merged by
construction. `--grep` matches the body as well as the subject, so every hit was then checked
with `git show -s --format=%s <sha>` and recorded as **subject** or **body**:

```
for n in $(cat win25.txt); do
  printf '#%s: ' "$n"
  git log origin/develop --format='%h %s' --grep="#$n" | tr '\n' ' '
  echo
done
```

| issue | subject-naming commits on `origin/develop` | body-only hits |
|---|---|---|
| #1381 | none | `0009dbe8`, `b56065b6`, `ee8e5a65` |
| #1985 | none | — |
| #3552 | `2e073edf`, `33fa899e`, `8a0c9845`, `f3420748`, `c243ffae`, `60feacfa`, `5e810dc0`, `613f5c26`, `3c43eb68`, `605072c6`, `f6310d9f`, `cf0fbd88` | `307cec13`, `aaebb6ad`, `33176723` |
| #3606 | none | `bf7b8f4e`, `19df9297`, `86184b18` |
| #3647 | `d1154f9b`, `68acda56`, `3d8cebc6`, `e7e33a9f` | — |
| #3723 | none | — |
| #3724 | none | `bf7b8f4e` |
| #3725 | none | `bf7b8f4e` |
| #3739 | none | — |
| #3759 | none | `59db4528` |
| #3760 | none | `59db4528` |
| #3762 | none | `59db4528` |
| #3768 | none | — |
| #3776 | none | — |
| #3782 | none | — |
| #3792 | `0380a800` | `37c3344a`, `f42683eb`, `88f1e52d`, `aa99c187` |
| #3806 | `3e2e5e0b`, `78e4ea72`, `8faa7aea`, `9c9118b7`, `8d551789` | `757203f7`, `2f5cc6b0` |
| #3817 | none | — |
| #3848 | none | — |
| #3867 | none | — |
| #3874 | none | — |
| #3881 | none | — |
| #3884 | none | — |
| #3889 | none | — |
| #3890 | none | — |

**Controls.** The loop was shown to be able to hit before any empty result was trusted: #3792
printed `0380a800`, whose subject names it (MEASURED). The negative control is #3723, which
printed nothing (MEASURED). Tree checks carry their own controls where the row cites a negative:
the pgvector greps for #3776 and #3889, the `force` count for #3768, the `continued_from` grep for
#1985, and the anchored path count for #3867.

## Reconciliation with the pass-1 report posted on #4931

The tracker carries a pass-1 report already: the single comment posted on #4931 on
**2026-12-11T14:23:59Z**, read at `develop` `0617b4db` (2026-12-11 02:39:29 +0000). Its counts
were **Fixed 0 / Still true 23 / UNMEASURED 2 (#3723, #3782)** (READ from that comment in this
pass). This report re-measures the same 25-issue window at a newer commit and supersedes it.

Against that posted report exactly **one row changes**:

| issue | posted 2026-12-11 | this report | reason |
|---|---|---|---|
| #3782 | UNMEASURED | **Still true** | No commit names it and the 30 s fallback in `engine/executor.go:552` is unchanged, so the ask is measurable in the tree and is not met. The reproduction was not re-run, and the row says so; an unreproduced behaviour is not by itself an unmeasured *fix*. |
| #3723 | UNMEASURED | UNMEASURED | Unchanged. The mechanism name is in the tree but the commit names a different issue; whether it supersedes #3723 is an owner decision. |
| #3768 | Still true | Still true | Unchanged. The chart still has no accommodation for the HPA-off manual-scale case. |

No other row's classification differs. All three of #3723, #3782 and #3768 are discussed here
because they are the rows where the rule's boundaries show; the table above states, for the one
publicly posted report a reader can find, which of them actually moved.

The window itself is unchanged (the same 25 numbers), and the population moved: the posted
report measured 105 open / 104 unassigned, and this pass measures 104 open / 104 unassigned.
#3825, the assigned issue inside the range, closed on 2026-12-12T21:49:10Z; other issues closed
in the same interval as well, so the one-issue difference is consistent with normal tracker
activity rather than with a re-scoping.

## Deviations

- **The population does not match the tracker's own figure.** The tracker describes a backlog of
  **61** unassigned issues (2026-12-11); the literal
  empty-assignee query gives **104** on 2026-12-12, and the posted report already measured 105
  open / 104 unassigned on 2026-12-11. The movement from 61 to ~104 is **unexplained** by this
  pass. A candidate was checked and rejected: 28 open issues carry a 2026-12-11T13:3x
  `updatedAt`, and #4181's timeline shows that window is a bulk milestone edit
  (`demilestoned` + `milestoned` at 13:39:38), which does not change assignment. This report
  publishes today's measurement rather than the figure it cannot reproduce.
- **#4766 and #4602 are outside this window and both are closed** (MEASURED 2026-12-12). They
  are named as known-live in #4931's rules, but neither is among the 25 lowest unassigned
  numbers, so neither was audited here.
- **#3647 is kept known-live** with a non-empty missing line, as the rule requires, even though
  commits whose subjects name it have merged against it (listed in the Method table).
- **Line numbers have moved since the posted report**, and this report cites the tree it read:
  #3792 item 8 is at `cmd/cleat/main.go:1380` (the posted report cited `:1372`); #3817's two
  build lines are at `ci.yml:5495` and `ecosystem-ci.yml:73` (posted: `:3887` and `:69`); and
  #3881's live site is `python-sdk/scripts/build_wasm.py:775` — `cmd/cleat/build_python.go:610`
  is a comment describing the wazero path, not the build step that fails.
- **The SQL Server driver has moved under #3647.** `go.mod:25` pins `go-mssqldb` `v1.12.0`; the
  measurement the issue rests on was made on `v1.11.2`. The open question — any driver or pooler
  other than the one measured — is unchanged by the bump and has not been re-run.
- **#3867's census was checked both ways in this pass.** The loose `grep -c 'cleat/**'` returns
  2 (the two `cmd/cleat/**` items) while the anchored `grep -cE '^ +- "cleat/\*\*"'` returns 0,
  so the row publishes both counts and reads the anchored one.
- **No reproduction was run.** No cluster, container, database or worker was started; #3782's
  race, #3768's Helm 4.3 conflict and #3806's growth rate are reported as the issues state them,
  not re-measured.

## Not done

No issue was closed, labelled, edited or commented on. No reproduction was run. Pass 2 starts at
#3891; nothing above #3890 was audited.
