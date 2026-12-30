# Ordering a listing by a published state key (cleat#4647): design

**Status:** design note, no code. `order_by=state.<key>` stays a 400 until slice S3 ships.

**Recommendation:** per-definition-version **declared sort keys** (strings), projected by a database trigger into a side
table with a byte-ordered value index, written only by that trigger. An undeclared key is a 400 on every dialect. Filters are
unchanged. A deployment that seals payloads sorts inside the worker's window on a single PostgreSQL store, and gets a 422
elsewhere.

**For an existing deployment:** declarations are fixed at a version's first deploy, so runs of versions deployed before this
ships sort absent forever. Sorting starts with the next version deployed with `--sortable-state-key`.

Labels used throughout:

- **READ**: read from the tree at `b19cc225` (`develop`), with `file:line`.
- **READ-ISSUE**: from the cleat#4647 body, measured 2026-11-30 by the issue's author; not measured by this note.
- **MEASURED**: who ran it, when, the command, the output. This note carries none.
- **REPORTED**: observed by an earlier design session, not re-run, no command or output kept. One use (option 2).
- **DERIVED**: reasoning or vendor documentation, not run.
- **UNMEASURED**: names what would measure it.
- **DESIGN CHOICE**: a number or rule picked here, with its reason.

---

## 1. Today

All READ at `b19cc225`.

**Listing and cursor**

1. `order_by` accepts `created_at` only, and its error text says ordering by a published state key is unsupported
   (`cmd/cleat-worker/workflow_list_cursor.go:70-77`). `errCursorMalformed` and `errCursorOtherList` are at `:62-63`;
   `decodeListCursor` (`:121`) accepts one payload shape (`V == listCursorVersion`, non-empty `T`, `ID`, `H`); the cursor
   hash `listQueryHash` (`:134`) identifies the listing and the parse order is decode, then hash, then time (`:93-105`).
2. The cursor is set only when `len(workflows) >= filter.Limit`, from the last row, **before** `writeWorkflows` redacts
   (`cmd/cleat-worker/server.go:918-920`). The shard merge marks a shard done on a short chunk (`engine/sharded_store.go`,
   the `shardListCursor` fill loop).
3. Visibility: `internalDefinitionNames` becomes `filter.ExcludeDefNames`, failing closed with a 503
   (`server.go:881-890`). `def_name` is the only definition filter; `WorkflowFilter` has no version
   (`engine/store_types.go:832-873`).
4. The sealed-search route is entered only when `filter.HasQueryStateCondition()` (`server.go:893`);
   `searchSealedQueryState` returns false when the store does not seal (`cmd/cleat-worker/query_state_search.go:53-57`).
   `SealsQueryState` reflects **local** config (`engine/query_state_window.go:67-70`); only `*PostgresStore` implements the
   searcher (`:62`). Sealing is PostgreSQL only (`engine/query_state_version.go:17-20`).
5. **Published-state byte budget.** With `include=state` the handler sets `filter.MaxStateBytes = maxListedStateBytes`
   (`server.go:814-818`); the store stops scanning at the run that passes the bound and returns a
   `*ListedStateTooLargeError` (`engine/store_types.go:938-941`), so the page is refused before it is materialised and
   before the cursor header is set (`server.go:918-920` follows a successful `ListWorkflows`).
6. Run ids: PG `id text` (`migrations/postgres/001_schema.sql:453-454`), PK `(id)` (`:1547`); MySQL `varchar(255)` under
   `utf8mb4_0900_ai_ci` (`migrations/mysql/001_schema.sql:330-331`, `:29`); SQL Server `nvarchar(255)`
   (`migrations/mssql/001_schema.sql:306-307`). The shard merge's byte compare is safe only by `shardedRunIDShape`
   (`engine/sharded_store.go:1150-1181`).

**Publishing, storage and deploy**

7. The publisher is string-only: `set-query-state: func(key: string, val: string)` (`python-sdk/wit/cleat.wit:346`); the store
   takes `map[string]string` (`engine/store_publish_query_state.go:13`).
8. `query_state` lives in PG `workflow_payloads` (`001_schema.sql:522-541`; `query_state jsonb DEFAULT '{}'` at `:527`,
   so it is **not NULL on a new run**; `tenant_id` `:524`, `def_name`/`def_version` `:536-537`; PK `(id)` `:1579`; FK `(id)` →
   `workflow_instances(id)` `:1747`; policy `tenant_isolation_payloads` `:2718`), and in MySQL/SQL Server `workflow_instances`.
   SQL Server's `ck_workflow_instances_query_state` uses `isjson([query_state])=(1)` (`migrations/mssql/001_schema.sql:664`).
   Trigger precedents: PG `016_…`, MySQL `018_…`, SQL Server `031_…`. Latest migrations: PG `030`, MySQL `028`, SQL Server
   `045`. Every dialect carries `query_state_version`; **the new trigger does not read it** (§5.3).
9. Today's document-compare triggers: MySQL `018_…:262-264` (`NOT (OLD.query_state <=> NEW.query_state)` on every UPDATE of a
   run row); SQL Server `031_…:86` (`UPDATE(status) OR UPDATE(query_state)`), `:93-96` (BIN2, null-safe).
10. **No writer changes a run's definition after creation.** `git grep -nE "SET .*def_version" -- '*.go' migrations ':!*_test.go'`
    prints nothing, and every other `def_version` hit is a `WHERE` (`engine/store_deployment.go:566`,
    `engine/workflow_def_replacement.go:258`, `:300`, `:352`, `engine/mysql_ops.go:1166`, `engine/mssql_deployment.go:675`).
    `workflow_payloads.def_name`/`def_version` are written by the INSERT at `engine/store_lifecycle.go:1978` and not again.
    This is READ by a single-line scan; a multi-line `SET` list could evade it, so S1a re-runs it as a multi-line scan.
    Consequence: a change of definition on an existing run happens only through direct SQL, an import or a restore. The
    projection still reconciles in full on it (gate 1, §5.3), as a defence, not as a transition the engine performs.
11. The definition write is one transaction per store (PG `engine/store_deployment.go` near `:309-320`; MySQL
    `engine/mysql_ops.go` near `:1028`, READ COMMITTED `:1006-1013`; SQL Server `engine/mssql_deployment.go:430`, `:497`).
    cleat#4878 S1 (`765d8227`) is the precedent for a new `workflow_defs` column. The sharded pre-pass runs under
    `lockDefFanOut` (`engine/sharded_store_defs.go:210-250`). Until cleat#5318 the deploy body ignored unknown fields (`server.go:81`); it now refuses one with a 400 naming it. A
    worker refuses a schema that is behind and tolerates one that is ahead (`cmd/cleat-worker/schema_verify.go:20-44`).
12. Writers of `workflow_defs` (`git grep -nE 'INSERT INTO workflow_defs|MERGE.*workflow_defs' -- '*.go' ':!*_test.go'`): HTTP
    `handleCreateDefinition`; `cleatctl deploy workflow` (`cmd/cleatctl/deploy.go:356`, unchanged-binary skip `:262-282`);
    `deploy-workflow` (`cmd/deploy-workflow/main.go:261`, skip `:209-222`); `cleat deploy`'s `postgresDeployUpsert`
    (`cmd/cleat/deploy_target.go:344-355`); library install (`engine/store_library.go:123`, `engine/mssql_library.go:127`;
    MySQL refuses, `engine/mysql_library.go:8`).

**Marker, privileges, isolation**

13. **Marker.** `MarkPayloadEncryptionEnabled` is a bare `INSERT … ON CONFLICT (singleton) DO NOTHING`
    (`engine/store_payload_encryption_state.go:44-54`); `PayloadEncryptionEverEnabled` is at `:57`. Implementers:
    `*PostgresStore` (`:67`) and `*ShardedStore` (`engine/sharded_store.go:90-98` marks every shard; `:110` reports any, and
    errors if a shard's store does not implement it). The interface comment says MySQL and SQL Server do not implement it
    (`:25-28`). `checkPayloadEncryptionState` (`cmd/cleat-worker/setup.go:2518`) type-asserts and returns nil when absent,
    marks at `:2529-2530` (an error is returned), and refuses a keyless worker once the marker exists (`:2538-2540`).
14. **Grants.** The marker table is `001_schema.sql:326-329`; its only grant is to `cleat_app` with all four DML rights
    (`:3019`). `admin.grant_core_tables_to_tenant_role` (latest definition `024_…:30-69`; confirm "latest" with the
    `CREATE OR REPLACE` scan) grants the run tables (`workflow_payloads` `:37`) and **not** the marker. Existing roles are
    backfilled by a `DO` loop over `admin.tenant_roles` (`024_…:19-28`). **Default privileges:** `001_schema.sql:3104-3117`
    give `cleat_app` DML on every new table and ALL on every new function in the `admin` and pool schemas; `022_…:107-108` is
    the REVOKE precedent (its comment `:25-29` names the cause).
15. **016's model.** `change_feed_capture()` is `SECURITY INVOKER`, `search_path = pg_catalog`, names tables through
    `TG_TABLE_SCHEMA` (`016_…:13-15`, `:42-44`, `:62`). The tenant-role write pattern (`SET LOCAL ROLE`, `set_config`, then
    `UPDATE workflow_payloads SET query_state = …` **without touching `query_state_version`**) is
    `engine/the_change_feed_rows_are_tenant_isolated_test.go:100-117` (write at `:113`); `newTenantWithRole` (`:18`) creates
    the role **after** migration.
16. **Roles.** `cleat_app` is `NOBYPASSRLS` (`001_schema.sql:55`); `cleat_dispatcher` is the only `BYPASSRLS` role
    (`:58-70`, `:2363`); `cleat_sweep` is entered with `SET LOCAL ROLE` (`engine/plugindb_tenant.go:296`,
    `cmd/cleat-worker/setup.go:2667`).
17. **Isolation.** The PG publish path is `beginTxWithRLS` → `s.db.BeginTx(ctx, nil)` (`engine/db.go:367-368`;
    `engine/store_publish_query_state.go:28`), at the server default. No PG Go path sets a level
    (`grep -rn 'Isolation:' --include='*.go' engine cmd | grep -v _test.go` lists only MySQL and SQL Server sites).
18. `tiers.yaml` `dialect_versions`: PG `>=16`, MySQL `>=8.0` (tested 8.4), SQL Server `>=2022`.

**The issue's measurements (READ-ISSUE; cleat#4647, 2026-11-30; one tenant, 250,000 runs, three keys, one session; PostgreSQL
16.14 native, MySQL 8.4 native, SQL Server 2022 under amd64 emulation, so compare each column with its own row A; median of
7; different timers per dialect).** Not re-run here.

| row | PostgreSQL | MySQL | SQL Server |
|---|---|---|---|
| A: today's order (`created_at`) | 18.6 ms | 0.1 ms | 96 ms |
| B: sort by a state key, unfiltered | 45.9 ms | 583 ms | 338 ms |
| F: keyset page | 41.9 ms | 506 ms | 405 ms |
| A with ~4 KB state per run | 17.0 ms | 0.1 ms | 104 ms |
| B with ~4 KB state per run | 73.8 ms | 1,718 ms | 1,452 ms |

Two correctness findings (READ-ISSUE): (1) SQL Server `JSON_VALUE` returns NULL above 4,000 characters; (2) MySQL
`max_sort_length` is 1,024 bytes, so values sharing a 1,100-byte prefix tie by input order.

---

## 2. Contract of `order_by=state.<key>`

- **Syntax.** `order_by=state.<key>`, `<key>` matching `[a-zA-Z0-9._-]{1,64}` (DESIGN CHOICE: the existing key syntax
  `validServiceName`, `engine/memory.go`, plus a length bound for the index). `direction=asc|desc`, default `desc`.
- **Scope and eligibility.** The scope is what the listing would return unordered: `def_name` if given, else every
  definition, minus `ExcludeDefNames`. There is no version filter. The key is accepted iff at least one **visible** version in
  scope declares it; otherwise a 400 naming the key and `--sortable-state-key`, identical whether the key is undeclared or
  declared only on a hidden definition. In-scope runs of non-declaring versions sort absent. Hidden runs are not listed.
- **Order.** The published **string**, compared as the bytes of its UTF-8, cut to the first 512 bytes, **with trailing `0x00`
  bytes removed after the cut** (DESIGN CHOICE; reasons in §5.3). UTF-8 byte order is code-point order on every dialect and in
  Go; a text collation is not (SQL Server `*_BIN2` orders UTF-16 units, DERIVED). Values equal after the cut tie: coarser,
  never wrong, deterministic, unlike MySQL's input-order tie (finding 2). Numeric-looking strings sort as strings
  (`"10"` < `"9"`); the publisher's remedy is zero-padding or fixed-width ISO-8601 UTC.
- **Absent** sorts last in both directions. Absent means any of: no such key; JSON `null`; a non-string value; a document that
  is SQL NULL or not a JSON object (including a sealed one); a non-declaring version; a PG run id over 1,024 bytes; on SQL
  Server, a key that occurs twice in one document (§5.3).
- **Ties** break on run id in the sort's direction, **under the database's own order of `workflow_instances.id`**, the order
  `workflowListOrder` uses for `created_at` ties. It is not byte order: SQL compares ids under the column's collation. One
  order everywhere: both SQL arms and their keyset bounds; the side table's `run_id`, which has the id column's type and
  collation; the shard merge's byte compare (safe only when the id column's collation is byte-equivalent and ids are inside
  `shardedRunIDShape`, §1 item 6, **which S3 verifies and does not assume**: see "Sharded id eligibility"); the window's database-computed `id_rank`.
  Within one store the order is total (the id is the PK). **Rejected: bytes in SQL** (a binary `COLLATE` on the id): no
  dialect could use the PK for it, so every absent-arm page becomes a sort (DERIVED), and MySQL needs a foreign key's string
  columns to share collation (DERIVED).
- **Pagination is decided after the route** (§5.6). Unsealed route: keyset only; `offset > 0` is a 400 (an offset over a
  two-arm, possibly sharded assembly needs the present-arm count and still skips under change); `offset=0` equals none.
  Sealed window (S4): offset only; a `cursor` is a 400. A request no route can serve gets that route's 422.
- **Redaction.** `order_by=state.*` with `redact=true` is a 400, checked before any read, because the cursor carries the value
  and `X-Next-Cursor` is set before redaction (§1 item 2). It applies to the window too. An opaque token is a follow-up: resolving
  it needs the last row, which may be deleted, and on a sharded store its shard.
- **Cursor v2:** `{v:2, k, a, sv, id, sh, h}`; `sv` is the standard base64 of the stored sort bytes, omitted when `a` (absent);
  `sh` is the shard name of the last row, required on a sharded store and omitted (absent) on a single store (§2).
  `listQueryHash` takes the order name (`state.<key>`), so another key's cursor is `errCursorOtherList`.
  - **Version and key are bound to the requested order.** A `state.<key>` order accepts only a v2 cursor whose `k` equals the
    requested key; a `created_at` order keeps v1 and rejects v2 as `errCursorMalformed`. A v2 token whose `k` differs from the
    requested key but whose hash matches (a forged or hand-built token) is `errCursorMalformed`, not trusted.
  - **Decode rules, each `errCursorMalformed` with its own test (S3):** `sv` not strict standard base64
    (`base64.StdEncoding.Strict()`); `sv` decoding to more than 512 bytes; `sv` decoding to bytes ending in `0x00`; `a=false`
    with no `sv` (`sv:""` is a valid empty value); `a=true` with `sv` present; `k` not matching the key syntax; an empty `id`;
    a sharded store's v2 cursor with **no `sh`** (required); a single store's v2 cursor **with `sh`** (absent); a `sh` naming
    no current shard. `sh` is checked against the store's current shard set on decode (the token's `h` binds the requested list
    as today); a shard set that no longer contains `sh` answers `errCursorMalformed`.
  - **Validation order** (also §5.6): the route is decided first, then **that route's** cursor check. The sealed 422 and the
    marker 503 precede cursor decoding, so any cursor, malformed or not, gets the route's answer (a pre-marking cursor gets the
    same 422). The window route answers a cursor with its 400 naming `offset` without decoding it. Only the unsealed route
    decodes: structure (above), then `h` (`errCursorOtherList`), then the key binding, then the `sh` membership check.
- **Sort value channel.** `WorkflowInstance.ListSortValue *StateSortValue` (`json:"-"`, as other non-API fields in
  `engine/store_types.go`), `StateSortValue{Absent bool; Bytes []byte; IDRank int64}` (`IDRank` only in S4). The merge compares
  with `stateSortLess(a, b *WorkflowInstance, asc bool) bool`: absent last, `bytes.Compare`, then id. A state-ordered row
  without the field is an error, not a guess.
- **Sharded eligibility (the merge's order is the SQL order only with a byte-equivalent collation and the id shape; and an id is not unique across shards).**
  Two facts about the sharded layer, each of which would make the exactly-once guarantee false, and each with its own fix.
  1. *Id order.* `workflowListOrderLess` compares ids as bytes while a shard compares them under its column collation. The
     column inherits its collation (`migrations/postgres/001_schema.sql:453-454`), and `shardedRunIDShape` alone does **not**
     make SQL order equal byte order: under an ICU numeric collation, valid child ids with a common root and suffix sort by
     step number in SQL and by digits in Go. With equal sort values and limit 1, shard A holding steps 2 and 11 offers step 2
     while shard B offers step 10; the merge returns step 10 first and the next SQL bound excludes step 2, even though the CHECK
     validates and the row never changed. `shardedRunIDShape`'s own comment also excludes rows written beneath the sharded layer
     (`Shards()`/`ShardStore`) or before the guard (`engine/sharded_store.go:1159-1169`). **Decision:** a sharded
     `order_by=state.*` listing is served only when every shard has **(a) a verified byte-equivalent collation on the id order
     used by both arms and their bounds** — `workflow_instances.id` and `workflow_state_sort.run_id` must both carry `C`/`POSIX`
     (or a per-PG-major verified byte-equivalent collation; the resolver reads `pg_attribute.attcollation`/`pg_collation`, and a
     different collation is the same 422, naming the column, the collation and the operator step `ALTER COLUMN … COLLATE "C"`
     with its dependent indexes) — **and (b) an enforced, validated CHECK on `workflow_instances.id` whose definition is the
     canonical shape**. Scope: the supported sharded worker opens only PostgreSQL shards (`cmd/cleat-worker/sharded_factory.go:60-63`),
     so the operator DDL is **PostgreSQL only**: constraint name `workflow_instances_id_shape_v1`,
     `CHECK (id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(\.c[0-9]+\.[0-9a-f]{12})?$') NOT VALID`, then
     `VALIDATE CONSTRAINT`. PG's `~` is a case-sensitive match whatever the column collation. **Matching must be case- and
     collation-sensitive** (uppercase and accent-folding matches are exactly what the shape exists to keep out): a case-insensitive
     operator (`~*`) would validate green over `"B…"` ids. If MySQL or SQL Server shards are ever supported, the prerequisite is a
     binary match stated in that design (MySQL `REGEXP_LIKE(id, pat, 'c')` under a binary collation, since the id column is
     `utf8mb4_0900_ai_ci`, `mysql/001_schema.sql:330-331`; SQL Server a `COLLATE Latin1_General_100_BIN2` pattern, since `LIKE
     '[0-9a-f]…'` follows the database collation), together with the sharded marker read, which errors on those stores today (§5.6);
     neither dialect's CHECK alone would enable listing, so no MySQL or SQL Server DDL is given here. The collation requirement
     applies on those dialects too (a byte-ordered id column, verified).
     **The resolver compares the definition, not only the name.** It reads `pg_constraint` for the name: `convalidated` true
     (`conenforced` does not exist on PG 16; a CHECK that exists is enforced and `convalidated` is the state to read), and
     `pg_get_constraintdef(oid)` equal to the canonical text recorded in a Go constant (S3 pins the constant per supported PG major
     version against the real database; a mismatch, or a same-named `NO INHERIT`/differently-scoped constraint, is "constraint
     present but not the expected definition", the same 422). A validated constraint of that name with a weaker body, or `NOT VALID`,
     is refused. A shard without it (or without the byte-equivalent collation) gets a 422 naming the prerequisite and the operator
     step. The constraint covers writes beneath the layer and legacy rows alike (validation scans every row and fails naming the
     first offender). Operator step cost: `ADD CONSTRAINT … NOT VALID` takes a brief ACCESS EXCLUSIVE lock; `VALIDATE` takes SHARE
     UPDATE EXCLUSIVE and scans the table (UNMEASURED); `ALTER COLUMN … COLLATE "C"` is a table rebuild; on MySQL (`ADD CHECK` is a
     copy-algorithm rebuild) and SQL Server (schema-modification lock plus scan) the same step would be a table-size operation,
     which is a further reason to leave them out.
  2. *The same id on two shards.* Primary keys are per shard, and per-shard store access bypasses `StartNewRun`'s routing
     (`sharded_store.go:360,929-943`), so one canonical UUID can exist on two shards with an equal sort value. A cursor of
     `(sv, id)` would then strand the second row behind the strict bound. **Decision: the global order is a total order on
     `(sort value, id, shard name)`**, not a placement invariant (placement cannot be enforced by a per-shard CHECK, which does
     not know the hash). Cursor v2 gains `sh` (the shard name of the last row, omitted on a single store; a `sh` naming no
     current shard is `errCursorMalformed`). Per-shard keyset bound: shard *j* takes rows strictly after `(sv, id)`, **plus** rows
     equal to `(sv, id)` when `j`'s name sorts after `sh` in the sort's direction (the bound is inclusive for such shards, strict
     for the rest). The merge compares `stateSortLess`, then `id`, then shard name by `bytes.Compare`. Within one shard `(sv, id)`
     stays unique, so the per-shard refill dedupe by id is unchanged; across shards two rows with one id are two distinct rows
     and both are returned, the second on the same or the next page. Tests (S3): (a) a shard seeded beneath the layer with ids
     `"B…"` and `"a…"` tied on the sort value, **no constraint** → 422, never a page; (b) a shard with a **same-named weaker
     constraint** (`~*`, or `NOT VALID`) → 422, and an **uppercase-hex id** (`"B…"`, `"A…"`) is refused by the real constraint;
     (c) with the constraint and byte-equivalent collation, a cross-shard traversal over tied sort values returns every stable
     run exactly once; (d) **two shards holding the same valid id, equal sort values, limit 1**: both rows returned exactly
     once across the traversal, with present and absent values and in both ascending and descending orders; KP: the cursor
     without `sh` → the second row never returned; (e) adding an out-of-shape id after the constraint is refused by the
     database; (f) **valid child ids under an ICU numeric collation** (a common root with steps 2, 10 and 11, tied sort values,
     limit 1): the collation check refuses the shard with 422 before any page is returned; KP: skip the collation check → step
     10 is returned before step 2 and the next SQL bound loses step 2 even though the CHECK is valid. KP for (a): skip the
     eligibility check → a run lost at the seam.
- **Page fullness.** A page has `limit` rows unless the listing is exhausted. Proof: at most k absent rows can duplicate the k
  present rows, so asking the absent arm for `limit` rows leaves at least `limit−k` after dedupe unless it returned fewer than
  `limit`, that is, unless it was exhausted. So "cursor iff full" and "short chunk ⇒ done" stay correct.
- **The guarantee (verbatim).** *A completed cursor traversal* starts with a request without a cursor and follows each returned
  cursor until none is returned. A **run** is identified by `(shard, id)` on a sharded store and by `id` on a single store: one
  id on two shards is two rows and both are returned, possibly on one page. A run that matches the filters and keeps the same
  sort value (or stays absent) for the whole traversal is returned **exactly once**. A run whose sort value, absence or filter
  membership changes may be returned twice or not at all. Moving to or from absent is a change. A run created during the
  traversal may or may not appear.
  **Consistency boundary: one statement.** A page may come from two statements (present arm, then absent arm), and on a sharded
  store from up to two per shard, each read at its own time, with no page or traversal snapshot. Deduplication is per store or
  shard by `(shard, id)`: within one store the assembler dedupes by id and refills, so a run that moved from present to absent
  between the statements is kept once, in its present position, and the page is still full; on a sharded store the merge keeps
  both rows of one id when they come from different shards (§2). `created_at` has none of this because it is immutable.
  `X-Total-Count` keeps counting the filters only. Rejected: a snapshot cursor (it needs a held transaction or a materialised
  listing).
- **Published-state budget.** The arms select **ids and sort values only, never state**, and on a sharded store each shard returns only
  such lightweight candidates: the merge selects the global page first, and state is hydrated afterwards for the **winners
  alone**, per shard, in page order, under one cumulative `MaxStateBytes` bound across shards (§1 item 5). So the bound applies to the rows the
  caller would receive, never to candidates the refill discarded, and a page that fits is not refused because a duplicate or a
  discarded candidate carried large state. A page that exceeds the bound is refused with `ListedStateTooLargeError` **before the
  cursor header is set**, so a refused page has no next cursor (§5.8).
  **The final-page read must return every selected id, or the page is not returned.** A run selected by an arm can be deleted
  (retention) before the final-page read. Dropping it would give a successful **short** page, and under the full-page cursor
  rule (`server.go:918-920`) no cursor, stranding stable runs later in the traversal. Rule: if the read returns fewer rows than
  were selected, the store **reselects the whole page** (arms, refill, final read), at most 3 attempts (an exhausted budget returns the typed error
  `ErrListReselectExhausted`, which the handler path at `server.go:918-920` maps to 503 with `Retry-After: 1`); a run deleted between
  the statements is then simply absent from the new selection and the page is full again. If an attempt still loses a row, the
  listing fails with a retryable 503 (`Retry-After: 1`) and sets no cursor. A short page is returned only when the arms
  reported exhaustion. **Each selection attempt whose rows could be returned — the first, and every reselection — is followed by
  its own after-arms encryption-marker read before anything is returned** (§5.6), **when that attempt read the unsealed
  projection**: if a reselection happens the marker read is repeated on that attempt's final arms read, and a marker that flipped
  (or a marker read error) discards the rows and answers 422 (or 503) with no cursor. The same rule holds per shard. **The S4
  window is exempt**: a worker that seals has set the marker itself (`setup.go:2529-2530`), so a true marker is the expected
  state there and is never a reason to discard a page; only a marker read error is (503). Tests (S3, S4): delete one selected run
  between selection and the final read, with a stable run beyond the page boundary: the page is full, the cursor present, and
  the traversal returns the stable run exactly once; with the deletion repeated on every attempt, a 503 and no cursor; KP: drop
  the lost row silently → a short page, no cursor, the stable run never returned. **Deletion plus sealing interleaving:** delete
  a selected run so hydration forces a reselection, and commit the seal (TRUNCATE + marker) between the first and the
  reselected attempt: the response is 422 with no rows and no cursor; KP: the after-arms marker read done only once before the
  reselection → the reselected page is returned (treating runs as absent, and a cursor already in the absent arm can return a
  previously emitted present run).

## 3. Options for an indexable sort, priced

Priced against the issue's rows (§1). Every indexed figure is **DERIVED, UNMEASURED**; nothing here was run.

**Option 1. Generated/computed column + btree, per key.**

- *Migration:* per key, `ALTER TABLE` adds the column to the table that holds `query_state` (PG `workflow_payloads`, MySQL/SQL
  Server `workflow_instances`) and `CREATE INDEX (tenant_id, <col>, id)`. PG `GENERATED … STORED` rewrites the table under
  ACCESS EXCLUSIVE; MySQL `STORED` is a rebuild (a `VIRTUAL` column is cheaper to add but its index still reads every row); SQL
  Server `PERSISTED` is a size-of-data update under a schema-modification lock (DERIVED). Adding a key is DDL on the largest
  table, run by an operator or a release.
- *Write path:* the expression is evaluated on every write of the row that touches its source (PG recomputes stored generated
  columns on every UPDATE of the row, DERIVED); its btree entry is rewritten when the value changes, and on PG an indexed
  column that changes defeats HOT. On MySQL/SQL Server the column sits on the run row that status and heartbeat updates also
  write. UNMEASURED.
- *Backfill:* implicit in the ALTER: every row is computed during the rewrite (about 1 GB of documents on the issue's load,
  DERIVED from its sizes), holding the lock throughout. UNMEASURED.
- *Typing:* whatever the expression returns. A typed expression (`::numeric`, `CAST(… AS DECIMAL)`) raises on a value that does
  not convert, so a bad published value becomes a **failed write of the run row**, not an absent sort value (DERIVED).
- *Length:* SQL Server `JSON_VALUE` is NULL above 4,000 characters (finding 1) and a computed column cannot use `OPENJSON`;
  MySQL sorts only 1,024 bytes (finding 2) unless the column stores a bounded form.
- *Unindexed key:* scans (row B) or is a 400; either way a different answer per key.
- *Sealed:* derived from ciphertext: useless. *Verdict:* **reject.**
- *Expected page cost:* an indexed key should approach row A (18.6 / 0.1 / 96 ms); an unindexed key stays at rows B/F.

**Option 2. Operator-added expression index.**

- *Migration:* none shipped; an operator runs `CREATE INDEX` (PG can build `CONCURRENTLY`); MySQL builds a functional key part (a
  hidden virtual generated column plus its index); SQL Server has no expression index (DERIVED) and needs option 1's computed
  column first.
- *Write path:* index maintenance on every write that changes the indexed expression's value; on PG the expression is evaluated
  on every non-HOT update, and a `query_state` change makes the update non-HOT (DERIVED). UNMEASURED.
- *Backfill:* the build reads every row (250k on the issue's load); PG `CONCURRENTLY` takes two table scans and waits for older
  transactions (DERIVED). UNMEASURED.
- *Typing:* as option 1.
- *Coupling:* the listing's SQL must repeat the indexed expression **byte for byte**. REPORTED (an earlier design session,
  2026-12-14, not re-run, command and output not kept): on MySQL 8.4.11 with 3 rows, EXPLAIN chose the functional index only for
  a byte-identical expression and refused a bare `CAST(… AS CHAR(255)) COLLATE utf8mb4_bin` key part. Three rows say the
  planner can match, not what it costs. So the expression text becomes a contract between cleat's query builder and an operator's
  DDL: a builder change silently drops the plan back to rows B/F and nothing fails.
- *Length:* PG fine with `COLLATE "C"`; MySQL and SQL Server inherit option 1's limits.
- *Unindexed key:* behaviour depends on whether an operator added an index: a different API per index (the issue's objection).
- *Sealed:* useless. *Verdict:* **reject as the product path.** Not an interim: `order_by=state.*` is a 400 today (§1 item 1).

**Option 3. Declared keys + side table (recommended).**

- *Migration:* one per dialect: a nullable column on `workflow_defs` (metadata-only add, DERIVED; S1 confirms), a new table,
  triggers on the `query_state` table and (PG) on the marker table. The run table is not altered.
- *Write path:* PG: an `AFTER UPDATE OF query_state, def_name, def_version … WHEN (…)` trigger on `workflow_payloads`, so a
  status change or heartbeat (which does not write `workflow_payloads`) never fires it. MySQL and SQL Server: a trigger on
  `workflow_instances` that fires on **every UPDATE of a run row** and returns after the definition and document compares, both
  of which today's change-feed triggers already pay on the same rows (§1 item 9). A publish on a declaring version pays up to 8
  extractions and upserts; unchanged values write nothing. UNMEASURED; S1 measures.
- *Backfill:* none: declarations are fixed at a version's first deploy, before any of its runs exist (§5.1).
- *Typing:* strings in v1 (§5.12); a non-string value is absent, never an error.
- *Length:* bounded by construction at 512 bytes and never `JSON_VALUE`, so neither finding can occur.
- *Unindexed key:* a 400 on every dialect.
- *Sealed:* the trigger writes nothing once the database is marked; S4 sorts in the window.
- *Verdict:* **recommended.**
- *Expected page cost:* a present-arm page is an ordered range of one index and should approach row A (DERIVED, UNMEASURED).
  Nothing here bounds a filtered page, a transition page or a sparse absent tail by rows B/F (§4 Q1, §5.8). Trigger overhead is
  UNMEASURED; S1 measures it at 0 and 8 keys, for publish, run creation and status/heartbeat workloads.

## 4. The four questions

**Q1. What happens on a database or key with no index?** *An undeclared key is a 400 on every dialect; a declared key reads the
side index in order, and how much it reads under a filter is UNMEASURED.*

| case | PG | MySQL | SQL Server |
|---|---|---|---|
| no visible version in scope declares the key | 400 | 400 | 400 |
| declared, unsealed | present arm: ordered range of the side index; absent arm: run table in id order with an anti-join probe | same | same |
| `redact=true` | 400 | 400 | 400 |
| this worker seals, single store, window on | window (S4); 422 naming encryption before S4 | n/a | n/a |
| this worker seals, window off | 422 naming `--query-state-search-window` | n/a | n/a |
| sharded and sealing | 422 naming encryption | n/a | n/a |
| sharded, unsealed, a shard without the byte-equivalent id collation or the validated id-shape constraint (§2) | 422 naming the prerequisite and operator step | n/a (sharded workers are PG only) | n/a |
| database marked, keyless worker | 422 naming `--encrypt-sensitive-payloads` | n/a | n/a |
| marker read errors | 503 | n/a (no marker) | n/a |

A declared key does not promise "no scan": the ordered walk can probe many entries before `limit` match a residual filter, and
the absent arm walks the tenant's ids with one side-table probe per candidate, repeated on every page of a sparse absent tail.
S3 measures it. Not "PG scans, the others refuse": one API with three behaviours would carry the B/F costs and both
wrong-answer findings.

**Q2. Do a sort and a filter on the same key share the structure? No.** The side table holds a 512-byte **prefix** (an
equality filter on it is wrong above 512 bytes), only **declared** keys on declaring versions (a filter through it would drop
other versions' runs), and compares **bytes** while today's filter compares whole values per dialect. Filters stay on the
document predicate, as residual conditions in both arms. No slice.

**Q3. A changed sort key under a keyset cursor?** The §2 guarantee. The trigger updates the side row inside the publishing
transaction, so the side table never disagrees with a committed document. Each arm is its own read; dedupe-and-refill keeps
every page full and free of repeats.

**Q4. A deployment that seals payloads (PG only)?** No plaintext projection ever coexists with sealing, enforced in the
database whichever binary marks: the trigger writes nothing once the marker exists; the first marking truncates the side table
in the marking transaction; a transaction above READ COMMITTED cannot write a projection; no application or tenant role can
write the table, and none can remove or change the marker (§5.4, §5.5). One stated exception: an application that connects as
the owner/migration role, where none of these rules hold, as RLS does not. Reads follow the database marker as well as local
config and fail closed (§5.6). S4 sorts in the window on a single PG store; a sharded store stays 422.

## 5. Recommendation

### 5.0 Summary, limits, mechanisms

Option 3, strings, slices S1a/S1b/S1c, S3, S4. Per-dialect limits:

- **SQL Server 4,000 characters:** never `JSON_VALUE`; always `OPENJSON` `[value]` (`nvarchar(max)`). S1c tests 5,000 characters.
- **MySQL 1,024 bytes:** 512 < 1,024, so `max_sort_length` is unreachable even under a filesort.
- Ties at the cut are ours: deterministic, the same on every dialect, broken by run id. PG run ids over 1,024 bytes sort absent.
- At most 8 keys per version, each at most 64 bytes. Trailing NULs are stripped after the cut.
- On SQL Server a duplicate key in a document is absent; PG and MySQL keep the last duplicate on write (DERIVED).
- **Sharded stores (PG only today):** served only when every shard carries the validated `workflow_instances_id_shape_v1` CHECK, else a
  422; the global order is `(sort value, id, shard name)`, so one id on two shards is two rows (§2).
- **Unindexed behaviour, per dialect:** none exists; an undeclared key is a 400 on PG, MySQL and SQL Server alike.

**Mechanisms** (every safeguard the design depends on; the acceptance families are in §6):

1. **Effective ACL on `workflow_state_sort` (PG).** After migration `cleat_app` and every tenant role hold SELECT only; the
   migration REVOKEs INSERT, UPDATE, DELETE, TRUNCATE from `PUBLIC, cleat_app` because the pool schema's default privileges
   (`001_schema.sql:3112-3117`) would otherwise grant them, and revokes EXECUTE on both trigger functions. The only writer is
   the `SECURITY DEFINER` projection trigger, which takes `tenant_id`/`run_id` from the payload row. Assumes the application
   does not connect as the owner role (§5.4). Families 7, 8.
2. **Marker monotonic for application roles (PG).** `REVOKE UPDATE, DELETE, TRUNCATE ON payload_encryption_ever_enabled` from
   `PUBLIC, cleat_app`; SELECT and INSERT stay, so every binary still marks and reads. Family 9(f).
3. **Seal guard (PG).** The first marking truncates the side table in its own transaction (marker-table trigger, 10 s
   `lock_timeout`); the projection trigger locks ROW EXCLUSIVE, then reads the marker in a separate statement, and writes
   nothing if set. Families 9(a), 9(b), 9(e).
4. **Isolation rule (PG).** The trigger refuses a non-empty projection above READ COMMITTED with 55000. cleat pins READ
   COMMITTED on **every** transaction the `query_state` writer census finds, and **two tests hold the pin**: a dynamic one that
   drives every census writer under a repeatable-read database default, and a static one that fails when a census writer opens
   its transaction unpinned or a new writer appears. A declaring deploy refuses when the database default is above READ
   COMMITTED; a worker warns at startup. Families 9(c), 9(d).
5. **Tenant-role publish.** Existing (pre-migration) and new tenant roles publish on a declaring version through the trigger,
   with no grant on the marker. Family 8.
6. **Reconcile rule.** SQL NULL or a non-object document projects `P_new = ∅` and reconciles normally; MySQL deletes exactly
   `P_old \ P_new` derived from `OLD`, never run-wide. Family 3.
7. **SQL Server duplicates.** Count every exact-name match, then check the survivor's type
   (`HAVING COUNT(*) = 1 AND MAX(j.[type]) = 1`); writes are `DENY INSERT, UPDATE` for `cleat_app_role`. Families 4, 7.
8. **Marker routing.** The handler asserts `engine.PayloadEncryptionState`; a store not implementing it is unmarked (it cannot
   hold a sealed row); a marker read error is 503, never the unsealed route. S3's routing tests.
9. **Bounded state.** Arms select ids and sort values; state is hydrated for the final page only, under `MaxStateBytes`; a
   refused page has no cursor. S3/S4 budget tests.
10. **Cursor binding.** v2 only on a state order, with `k` equal to the requested key; route first, then that route's decode.
    S3 decode and precedence tests.

### 5.1 Declaration and rollout

- **The field.** `sortable_state_keys: [string]` on `createDefRequest` (`server.go:65`), the engine definition, the three upserts
  (the cleat#4878 S1 `task_queue` precedent) and `WorkflowDefWire` (`cmd/cleat-worker/wire_core.go:100-117`). The reply carries
  the stored set, sorted. The store has two statement forms: with a set stated it runs the gate, the immutability steps and an
  upsert naming the column; with none it runs today's statements unchanged.
- **Storage.** Nullable column, NULL the only empty form (a stated `[]` stores NULL): PG `text[] COLLATE "C"`; MySQL `JSON`
  compared as `ascii_bin`; SQL Server `nvarchar(600)` with `CHECK (ISJSON(sortable_state_keys, ARRAY) = 1)`. A nullable column
  with no default is metadata-only on all three (DERIVED); a non-null default rebuilds the MySQL table. A column and not a
  table, because the existing upsert writes the version and its declarations in one statement in its transaction, so there is
  nothing to make atomic, and purge, cascade, RLS, tenant drop, reseal and cleanup already cover `workflow_defs`.
- **Validation.** At most 8 keys, each matching the key syntax, no duplicates, stored sorted by bytes.
- **Immutable with the version** (stated vs stored, NULL read as empty): a different set on an existing version is a 409
  `ErrSortableStateKeysImmutable`, and "stored empty, stated non-empty" is different; omitting the field keeps the stored set
  (the conflict branch never names the column); a same-digest redeploy with the same set is today's "unchanged"; a cleat#3497
  replacement stating a different set is refused before any byte is replaced. **Where:** (1) before
  `CheckWorkflowDefReplacement*` can answer "unchanged", read the stored set under a row lock (`FOR UPDATE` /
  `UPDLOCK, HOLDLOCK`); (2) the upsert writes the column on insert only; (3) read back and compare again (two concurrent first
  deploys). **Database boundary (required, because the tenant role has table-wide UPDATE on `workflow_defs`,
  `migrations/postgres/024_…sql:34`, and the deploy path is not the only writer):** a per-dialect trigger on `workflow_defs`
  refuses any UPDATE that changes `sortable_state_keys` null-safely (PG `BEFORE UPDATE … WHEN (OLD.sortable_state_keys IS
  DISTINCT FROM NEW.sortable_state_keys)` raising 55000; MySQL `BEFORE UPDATE` with `SIGNAL SQLSTATE '45000'`; SQL Server
  `AFTER UPDATE` with `IF UPDATE(sortable_state_keys)` comparing `inserted` to `deleted` and `THROW`). **SQL Server's comparison
  is binary, not the database's (possibly case-insensitive) collation:** compare `inserted.sortable_state_keys` and
  `deleted.sortable_state_keys` under `COLLATE Latin1_General_100_BIN2` with `DATALENGTH` equality (or compare
  `CAST(... AS varbinary(max))`), so a case-only direct change such as `["rank"]` → `["Rank"]` is refused instead of slipping
  past a case-insensitive comparison while the case-exact projection still holds `rank`. The trigger is not
  `SECURITY DEFINER` and has no owner bypass: a declaration is set by the INSERT that creates the version and is never
  rewritten. **Correcting a wrongly declared set on a version with no runs:** deploy a new version; the only in-place escape
  is for the table owner to drop and re-create the trigger inside one maintenance transaction, which is outside the supported
  surface and is stated as such in the reference docs. Removal of a definition row that has runs is refused by the existing run→definition reference (S1 confirms for each
  dialect; UNMEASURED), so "delete and re-insert with another set" cannot occur under a live run. Tests (S1a/b/c, each dialect):
  a direct `UPDATE workflow_defs SET sortable_state_keys = …` as the **existing tenant role** (add, change, remove, NULL to
  `[]`-equivalent no-op) is refused and the stored set and every side row are unchanged; KP: drop the trigger → the add case
  leaves existing runs sorting absent under an accepted key. This is what lets §5.3 skip backfill and reconcile on run writes
  only. Sharded: the comparison joins the `lockDefFanOut` pre-pass; a mid-fan-out failure leaves shard 1 with definition
  and keys and shard 2 with neither, refusing starts, and a same-set retry completes it.
- **Writers table:**

  | writer | how it writes | can declare in S1 | stores otherwise | where a dropped declaration is caught |
  |---|---|---|---|---|
  | `POST /api/definitions` | the store's `DeployWorkflowDef`, on the worker | yes, `sortable_state_keys` | new version NULL; existing keeps its set | the one silent path: a pre-S1 worker ignores unknown fields (`server.go:81`). The reply carries the stored set; the reference docs tell callers to compare; cleat#4878 S4's OpenAPI field check sees it once the field is in the schema |
  | `cleatctl deploy workflow` | `DeployWorkflowDef` in process (`deploy.go:356`) | yes, `--sortable-state-key` | the same | an old `cleatctl` rejects the flag; a new one against an unmigrated store gets `ErrSortableStateKeysUnsupported` from the gate |
  | `deploy-workflow --driver` | `DeployWorkflowDef` (`main.go:261`) | no flag | the same | the flag is unknown, so passing it fails |
  | `cleat deploy` | its own `postgresDeployUpsert` (`deploy_target.go:344-355`), PG only | no | NULL on insert, set kept on conflict (also on a cleat#3497 replacement) | the flag is unknown; adding it is a follow-up after cleat#4878 S4/S5 |
  | library install (PG, SQL Server; MySQL refuses) | `INSERT … SELECT` / `MERGE` from `library.members` | no | NULL; the refresh branch does not name the column | no input to drop; a library-installed version is never sortable |

  The S1a PR re-runs the census (§1 item 12) and lists any writer not in this table.
- **Migration gate.** With a set stated (including `[]`), `DeployWorkflowDef` reads in its transaction whether the S1 migration
  is recorded in the tracking table (`migration/runner.go:86-122`); if not, `ErrSortableStateKeysUnsupported` (400 / named CLI
  error), nothing written. With none stated, neither the column nor the tracking table is named. Needed because `cleatctl`
  runs no schema check and a MySQL migration that failed part-way can leave the column without its triggers.
- **`cleatctl` skip rule.** Skip only when no set is stated or the stated set equals the latest version's stored set (NULL as
  empty). Otherwise deploy `MAX+1` with the same binary, printing
  `Deployed <name> v<N+1> (the same binary as v<N>; sortable state keys: <keys>)`. Runs on v<N> stay there and sort absent; new
  runs start on the latest version. Existing runs **do not move** to v<N+1> (§1 item 10). `deploy-workflow`'s skip is unchanged.
- **Rollout steps:**
  0. A version and its declarations commit together on every store and shard (one row, one statement); no run of a version
     exists before that row commits (FK).
  1. The column, side table and triggers are one migration per dialect in one slice, so a database that can hold a declaration
     has its triggers.
  2. A declaration is written only through `DeployWorkflowDef` after its gate finds the migration recorded, whoever calls it.
     Sharded: per-shard gate in the pre-pass.
  3. PG and SQL Server migrations are one transaction; MySQL DDL commits per statement, but nothing serves until the record,
     written after the last statement (S1b reads where).
  4. Pre-S1 versions store NULL and can never be declared, so every publish of a declaring version passes through the trigger:
     no backfill, and none needed. Product consequence: sorting begins with a new version.
  5. Silently dropped declarations per path: HTTP (pre-S1 worker; the reply echo and its absence are the signal); `cleatctl`
     (none; an old binary rejects the flag; the skip no longer swallows it); `cleat deploy`, `deploy-workflow` (no flag). A
     version without keys is a 400 to the listing, never silently absent.
  6. Old workers on a migrated database still publish and are projected; their upsert stores NULL on a new version and keeps an
     existing set; their marker insert fires the marker-table trigger and still succeeds. **On a PG database whose default
     isolation is above READ COMMITTED, any writer cleat has not pinned (a pre-S1 worker, an operator script) gets 55000 when it
     publishes on a declaring version.** A declaring deploy is refused with `ErrSortableStateKeysIsolation` while the default is
     above READ COMMITTED, and every PG worker logs a startup WARN while it is (§5.5). The remedy is `ALTER DATABASE … SET
     default_transaction_isolation = 'read committed'` (or the role-level equivalent), or finishing the worker upgrade.
  7. S1a ships the shared plumbing and PG; until S1b and S1c ship, MySQL and SQL Server refuse a deploy stating the field with a
     400 (`ErrSortableStateKeysUnsupported`); S3 needs all three.
- **Reference docs.** S1a updates the field's reference docs and `docs/reference/worker-config.md` (the passage at `:862-868`
  says the marker has no supported path back "short of operating on `payload_encryption_ever_enabled` directly"; after the
  REVOKE an application connection doing that gets 42501 and only the owner can, and the text must say so).
- **Atomicity and immutability tests** (family 12): a hook failing after the upsert and before commit leaves no readable
  definition (KP: an autocommitted upsert); sharded failure injection; the immutability matrix (NULL+`["rank"]` → 409,
  `["rank"]`+`[]` → 409, reordered → 200, omitted → 200 kept, same digest + different set → 409, replacement + different set →
  409 with old bytes, and a **case-only direct change `["rank"]` → `["Rank"]`** refused under SQL Server's binary comparison);
  concurrent first deploys (one 200, one 409); today's upsert text as a constant inserts NULL and keeps a
  set; `cleat deploy` and library refresh keep the set. `cleatctl`: B as v1, then B with `--sortable-state-key rank` → v2, same
  digest, `["rank"]`; again → skipped; again with no flag → skipped (KP: today's skip prints "skipped", creates no v2).

### 5.2 Side table and index-key arithmetic

- **Table.** `workflow_state_sort(tenant_id, run_id, state_key, sort_bytes)`:
  - `run_id` has the id column's type and collation, FK `ON DELETE CASCADE` to `workflow_instances(id)`;
  - `state_key` PG `text COLLATE "C"`, MySQL `varchar(64)` ascii_bin, SQL Server **`nvarchar(64)`** BIN2 (in both the table and
    the trigger's key rows);
  - `sort_bytes` `bytea` / `varbinary(512)`, NOT NULL (absent has no row);
  - PK `(run_id, state_key)`; index `ix_workflow_state_sort_order (tenant_id, state_key, sort_bytes, run_id)`.
  - **Why the PK need not carry the tenant (PG):** only the trigger writes the table (§5.4), and it writes `run_id = NEW.id` of
    a `workflow_payloads` row whose PK is `(id)` (`001_schema.sql:1579`): one payload row per run id, so two tenants never
    contend for one `(run_id, state_key)`. The tenant boundary is the absence of write grants plus the read policy.
- **Arithmetic** (DERIVED from vendor limits; re-read widths at write time): PG 16 + 65 + 516 + id, under ≈2,704 bytes, and a run
  id over 1,024 bytes gets no row (DESIGN CHOICE; `text` is unbounded); MySQL tenant + 64 + 512 + 1,020 under 3,072; SQL Server
  nonclustered 16 + **128** + 512 + 510 = **1,166** ≤ 1,700, clustered PK 510 + **128** = **638** ≤ 900.

### 5.3 Write path

- **Invariant:** *a run's side rows are exactly the present string values, cut to 512 bytes with trailing `0x00` stripped, of
  the keys its current `(def_name, def_version)` declares.* It holds at insert; every UPDATE that changes `query_state` or a
  definition field re-establishes it in full; declarations never change (enforced by the trigger above, not only by the deploy path); deletion cascades; the marking truncates and the guard
  keeps the table empty. A definition change (direct SQL, import or restore; §1 item 10) always reconciles in full, including to an
  empty set; the "declares nothing → return" exit is taken only when the definition did not change.
- **Gate order (no version gate):** (1) definition changed? `OLD.def_name`/`def_version` vs `NEW`, null-safe → full reconcile.
  (2) Document unchanged? PG `OLD.query_state IS NOT DISTINCT FROM NEW.query_state` (jsonb, semantic); MySQL
  `OLD.query_state <=> NEW.query_state` (as `018_…:264`); SQL Server 031's null-safe BIN2 compare (`031_…:93-96`) → return.
  (3) Declaration probe (a current read): NULL → return. `query_state_version` is never read: the database does not enforce that
  a writer bumps it, and a tenant-role SQL write does not (§1 item 15).
- **Per dialect:**
  - **PG: two triggers on `workflow_payloads`:** `AFTER INSERT … FOR EACH ROW WHEN (NEW.query_state IS NOT NULL AND
    NEW.query_state <> '{}'::jsonb)` (the column defaults to `'{}'`, §1 item 8, so without the second predicate every run creation
    would call the definer function for an empty document), and `AFTER UPDATE OF query_state, def_name, def_version … FOR EACH
    ROW WHEN (OLD.query_state IS DISTINCT FROM NEW.query_state OR OLD.def_name IS DISTINCT FROM NEW.def_name OR OLD.def_version
    IS DISTINCT FROM NEW.def_version)`. Gate 3 runs in the body. Both call one function (§5.4). Family 15 measures run
    creation as well as publishes.
  - **MySQL: `AFTER INSERT` and `AFTER UPDATE` on `workflow_instances`**, per row; the UPDATE trigger runs for every UPDATE and
    evaluates the gates in order.
  - **SQL Server: one `AFTER INSERT, UPDATE` trigger on `dbo.workflow_instances`, branched as 031 branches.** 031's zero-row
    exit; if `deleted` is non-empty and none of `UPDATE(query_state)`, `UPDATE(def_name)`, `UPDATE(def_version)` is true,
    return. The affected-run work set is `inserted i LEFT JOIN deleted d ON d.id = i.id` (`d` NULL on insert), keeping rows
    where `d.id IS NULL` or gate 1 holds or gate 2 does not return; **it is derived from the affected runs**, so it survives a
    changed or empty declaration. Join `workflow_defs`, `CROSS APPLY OPENJSON(wd.sortable_state_keys) WITH (state_key
    nvarchar(64) '$')` to build `P_new` for each affected run (empty when the new declaration is NULL/empty or declares no
    matching keys). Apply per (run, key) with **LEFT** semantics: insert where no row and a value; update where both and
    different; **delete stale rows by an anti-join from the affected run's existing `workflow_state_sort` rows against
    `P_new`** (`DELETE s … WHERE s.run_id IN (affected runs) AND NOT EXISTS (SELECT 1 FROM P_new p WHERE p.run_id = s.run_id
    AND p.state_key = s.state_key)`), not by iterating only the new declaration's `OPENJSON` rows: a dropped key, or a move
    to a version declaring nothing, has no row in the new declaration yet must still delete its old side row (when `P_new` is
    empty the anti-join deletes every side row of each affected run).
- **Body, all dialects:**
  1. `K` = the declared set. If the document is SQL NULL or not a JSON object (PG `q IS NULL OR jsonb_typeof(q) <> 'object'`, the
     `IS NULL` required because `jsonb_typeof(NULL) <> 'object'` is NULL; MySQL `q IS NULL OR JSON_TYPE(q) <> 'OBJECT'`; SQL
     Server `q IS NULL OR ISJSON(q, OBJECT) = 0`), **`P_new = ∅`**: no early return, no run-wide delete. A sealed value is a
     JSON string, so this is also the second line behind the marker.
  2. Otherwise per key, type first, then extract; only a JSON string is a value.
     - PG: `jsonb_typeof(q->k)='string'`, then `q->>k`; iterate `K` (`text[]`).
     - MySQL: `JSON_TYPE(JSON_EXTRACT(q, CONCAT('$."',k,'"')))='STRING'`, then `JSON_UNQUOTE(…)` (quote the path: `.` and `-`
       are legal in a key); iterate `K` with `JSON_TABLE(K,'$[*]' COLUMNS (k varchar(64) CHARACTER SET ascii COLLATE ascii_bin
       PATH '$'))`.
     - SQL Server: `OPENJSON(i.query_state) j JOIN <key rows> dk ON j.[key] COLLATE Latin1_General_100_BIN2 = dk.state_key
       COLLATE Latin1_General_100_BIN2 AND DATALENGTH(j.[key]) = DATALENGTH(dk.state_key)`, **grouped by (run, key) with no type
       predicate in the join**, `HAVING COUNT(*) = 1 AND MAX(j.[type]) = 1`, value `MAX(j.[value])`: count every exact-name
       match, then check the survivor's type. The explicit `COLLATE` avoids the implicit-collation conflict (`OPENJSON`'s
       `[key]` is BIN2); `DATALENGTH` because BIN2 equality pads trailing spaces. Never `JSON_VALUE`.
  3. **Cut**, then strip: pre-cut to 1,024 characters (UTF-16 units on SQL Server), encode as UTF-8, keep 512 bytes, **then
     strip trailing `0x00`**.
     - PG: `rtrim(substring(convert_to(left(v,1024),'UTF8') from 1 for 512), '\x00'::bytea)` (PG ≥ 14). A no-op in practice:
       `jsonb` cannot hold `\u0000` (DERIVED; family 5 asserts it).
     - MySQL: `TRIM(TRAILING 0x00 FROM SUBSTRING(CAST(CONVERT(LEFT(v,1024) USING utf8mb4) AS BINARY),1,512))`.
     - SQL Server, **the expression S1c must measure before it is settled (UNMEASURED)**: `SUBSTRING(CAST(CAST(LEFT(v,1024)
       COLLATE Latin1_General_100_BIN2_UTF8 AS varchar(4096)) AS varbinary(4096)),1,512)`, then the trailing-zero strip. The
       `varchar … _UTF8` step is what is meant to make the bytes UTF-8 (a bare `CAST(nvarchar AS varbinary)` gives UTF-16LE);
       UTF-8 collations exist from 2019 and the floor is 2022. Where the `COLLATE` sits (on the `nvarchar` source before the
       cast, as written, or on the `varchar` target), what the cast does to a lone surrogate, and `RTRIM` with a character
       argument on 2022 are all measured by S1c; the note does not claim this placement works until that row is green.
     - Go: `bytes.TrimRight(b[:min(len(b),512)], "\x00")`.
     - **Pre-cut safety:** every code point (PG, MySQL) or UTF-16 unit (SQL Server) is at least one UTF-8 byte, so 1,024 of them
       hold at least 1,024 bytes and the first 512 bytes equal the whole value's. A surrogate pair split at unit 1,024 lies
       beyond byte 512 and is cut away. The 512-byte cut may end inside a character; a byte-prefix compare is still
       order-consistent.
     - **Zero-padding (DERIVED):** if neither operand ends in `0x00`, comparing with the shorter zero-padded orders as
       `bytes.Compare`. The strip is after the cut because a NUL at byte 512 would otherwise end a stored value.
  4. If `P_new` is non-empty on PG: **the isolation check, then the lock, then the marker read**, three separate statements
     (§5.5). If the marker is set, delete the run's rows and return.
  5. **Reconcile against `P_new`.** PG and SQL Server read the run's side rows (current reads), delete keys not in `P_new`,
     upsert changed pairs. MySQL never reads the side table: `P_old` from `OLD` under the old version's set (SQL NULL or
     non-object `OLD` ⇒ `P_old = ∅`), delete each key of `P_old \ P_new` by exact PK, upsert changed pairs with
     `ON DUPLICATE KEY UPDATE`. An unchanged publish writes nothing.
- **Current reads.** A trigger runs in the writer's transaction, whose snapshot may predate the run lock it waited for, and it
  cannot choose the isolation level (pre-S1 workers fire it too).
  - **MySQL:** the side table is never read; `OLD`/`NEW` are the row as the UPDATE's locking read saw it (DERIVED).
    Declarations are read `SELECT sortable_state_keys … WHERE tenant_id=? AND name=? AND version=? FOR SHARE`, once for `NEW`'s
    version and, when gate 1 fired, once for `OLD`'s: a current read at any level, an exact PK match on a row the run's FK
    guarantees exists, so a record S lock and no gap lock (DERIVED). Writes are by exact PK only. Cost, stated: a side row
    written beneath the trigger that `P_old` does not predict is not removed by a later publish (only the owner can write one).
  - **PG:** at READ COMMITTED each statement of the VOLATILE PL/pgSQL body takes a fresh snapshot after the firing UPDATE got the
    run lock (DERIVED). Above READ COMMITTED a non-empty `P_new` is refused (§5.5); a delete-only reconcile still runs, and a
    repeatable-read UPDATE of a payload row changed after the snapshot fails with 40001 first (DERIVED).
  - **SQL Server:** reads of `workflow_state_sort` carry `WITH (UPDLOCK, ROWLOCK)`, the read of `workflow_defs`
    `WITH (READCOMMITTEDLOCK)`: locking reads of the latest committed row under RCSI or not (DERIVED). Only this run's trigger
    writes this run's rows, and it holds the run's X lock, so the U locks never wait on another publisher. A SNAPSHOT writer
    would get error 3960; S1c reads whether any writer uses SNAPSHOT.
- **Two-session tests (family 10):**
  - *Reconcile.* Run R on a version declaring `rank`, `rank` absent. Session 1 establishes its snapshot (MySQL `START TRANSACTION
    WITH CONSISTENT SNAPSHOT` at REPEATABLE READ; PG `BEGIN ISOLATION LEVEL READ COMMITTED`; SQL Server under the database's
    RCSI setting). Session 2 publishes `rank = "b"` on R and commits. Session 1 updates R's `query_state` without `rank` and
    commits. Assert: no side row for (R, `rank`). KP: on MySQL a plain `SELECT` of the side table; on SQL Server the trigger
    without the hints.
  - *Declaration.* Session 1 establishes its snapshot. Session 2 deploys V declaring `rank`, starts R with no state, commits.
    Session 1 publishes `rank = "a"` on R and commits. Assert: R's side row holds `"a"`. KP (MySQL): the probe without `FOR
    SHARE` writes no row. On PG at REPEATABLE READ, session 1's UPDATE affects 0 rows; assert that and that nothing is written.
  - A KP that stays green on a dialect is reported as a finding (the hint is not load-bearing there), not as a pass.

### 5.4 PG privileges, the effective ACL and the marker boundary

- **The projection trigger function** `<schema>.state_sort_project()`: `LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET
  search_path = pg_catalog`, created in the pool schema, owned by the migration role that owns `workflow_state_sort`,
  `workflow_defs` and `payload_encryption_ever_enabled`, naming every table through `format('%I.<table>', TG_TABLE_SCHEMA)`
  (016's naming, §1 item 15). EXECUTE is revoked from `PUBLIC` and `cleat_app`; a trigger function cannot be called directly anyway
  (DERIVED), so the revoke states the ACL rather than closing a path.
  - **Where ownership comes from:** `tenant_id := NEW.tenant_id` and `run_id := NEW.id`, from the `workflow_payloads` row being
    written. That row passed `tenant_isolation_payloads` (`001_schema.sql:2718`), whose `USING` clause, with no `WITH CHECK`,
    also checks new rows on INSERT and UPDATE (DERIVED, vendor docs), so `NEW.tenant_id` is the writer's tenant. Nothing in the
    body takes a tenant or run id from anywhere else.
  - **Why definer, departing from 016's `SECURITY INVOKER`:** 016's rows are the writer's own record. Here the writer must not
    be able to write the table at all, so the only principal that can is the owner, reached only through the trigger. The seal
    guard (§5.5) therefore sits on the only write path.
  - **RLS still applies to the owner's writes** under `FORCE ROW LEVEL SECURITY` unless the owner is a superuser: the policy
    `tenant_id = cleat.assert_tenant_set()` then needs the writer's tenant setting, which equals `NEW.tenant_id`. A writer that
    fires the trigger with no tenant set gets `cleat.tenant_id is not set`; the only `BYPASSRLS` role is `cleat_dispatcher`
    (§1 item 16), and family 8 publishes as every role S1a's census finds writing `workflow_payloads`.
- **Why REVOKEs and not only GRANTs.** The pool schema's default privileges give `cleat_app` SELECT, INSERT, DELETE, UPDATE on
  every table and ALL on every function the migration role creates (`001_schema.sql:3112-3117`; the `admin` schema's at
  `:3104-3106`). A SELECT grant alone would leave INSERT, UPDATE and DELETE in place and the trigger could be bypassed. So the
  migration, in the transaction that creates the objects, states the ACL explicitly, as `022_…:107-108` does:

      REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON workflow_state_sort FROM PUBLIC, cleat_app;
      GRANT SELECT ON workflow_state_sort TO cleat_app;
      REVOKE ALL ON FUNCTION <schema>.state_sort_project(), <schema>.state_sort_clear_on_seal() FROM PUBLIC, cleat_app;
      REVOKE UPDATE, DELETE, TRUNCATE ON payload_encryption_ever_enabled FROM PUBLIC, cleat_app;

- **Effective ACL after the migration** (family 7(e) checks every cell with `has_table_privilege` / `has_function_privilege`
  after the real migration chain):

  | object | `cleat_app` | seed tenant role | existing tenant roles | future tenant roles |
  |---|---|---|---|---|
  | `workflow_state_sort` | SELECT only (explicit REVOKE of the defaults) | SELECT (explicit) | SELECT (`DO` loop over `admin.tenant_roles`) | SELECT (`admin.grant_core_tables_to_tenant_role` redefined) |
  | `state_sort_project()`, `state_sort_clear_on_seal()` | no EXECUTE | no EXECUTE | no EXECUTE | no EXECUTE |
  | `payload_encryption_ever_enabled` | **SELECT, INSERT only** (UPDATE, DELETE revoked; was all four, `:3019`) | none | none | none |

  Tenant roles never received the defaults (they name `cleat_app` only), so they need no REVOKE; family 7(e) still checks them.
  **Test-harness caveat:** `engine/testutil/schema.go:744` grants the test role `PostgresRLSTestRole` DML on every table in
  `public`, which would include the side table and the marker; the boundary tests run as `cleat_app` and as real tenant roles,
  never as that role.
- **The marker boundary.** Monotonic for application roles: once inserted, `cleat_app` cannot update, delete or truncate it, so
  the projection trigger and every cached reader (§5.6 caches `true`) agree for the database's lifetime. SELECT and INSERT stay,
  so every binary, old or new, still marks (`store_payload_encryption_state.go:44-54`) and reads (`:57`). READ: no non-test code
  updates or deletes the marker (`git grep -n payload_encryption_ever_enabled -- '*.go' ':!*_test.go'` shows inserts and reads
  only); three tests reset it (`engine/a_keyless_worker_cannot_recognise_sealed_history_test.go:30`,
  `tests/crash/payload_decrypt_failure_test.go:352`, `cmd/cleatctl/a_plaintext_compaction_state_is_sealed_by_reseal_test.go:158`)
  on the test's owner connection, which keeps the right; S1a runs them. The owner can still remove the marker: an operator act
  that already defeats today's keyless-worker refusal (`setup.go:2538-2540`); after it, projection resumes for new writes only
  and every worker must be restarted to drop its cached `true`. **Rejected:** a `BEFORE UPDATE OR DELETE` trigger on the marker
  (it would also block the owner's resets and is a second mechanism for one rule; `TRUNCATE` would need a third).
- **The topology this assumes.** `cleat_app` is created NOLOGIN and the deployment supplies its credential
  (`001_schema.sql:23-35`). A deployment that runs the application as the migration/owner role gets neither the write boundary
  nor the marker's monotonicity, exactly as RLS does not apply to it.
- **No role but the owner has INSERT, UPDATE, DELETE or TRUNCATE on `workflow_state_sort`.** Deletes happen by the FK cascade
  (RI actions run as the referencing table's owner, DERIVED), by the definer trigger, by the marker-table trigger, and by
  `admin.drop_tenant` and the cleanup paths, which S1a reads (§5.10). If S1a finds a path that needs DELETE as an application
  role, it grants DELETE only, to that role, and says why. INSERT and UPDATE are never granted.
- The redefined grant routine carries **all** of the latest definition's lines plus the new SELECT line (`CREATE OR REPLACE`).
- Whether firing a trigger checks EXECUTE on its function at run time: DERIVED no (EXECUTE is checked at `CREATE TRIGGER`).
  Families 1 and 8 measure it; if a publish fails 42501 naming the function, S1a grants EXECUTE back to those roles and records
  that.
- **RLS:** `ENABLE` + `FORCE ROW LEVEL SECURITY`, policy `tenant_isolation_workflow_state_sort USING (tenant_id =
  cleat.assert_tenant_set())`, as `024_…:11-15`. The marker-table function `state_sort_clear_on_seal()` is `SECURITY DEFINER`,
  same owner, `search_path = pg_catalog`.
- **SQL Server (no per-tenant principals):** `cleat_app_role` holds INSERT, UPDATE and DELETE on the whole `dbo` schema
  (`migrations/mssql/001_schema.sql:904-910`), so the new table inherits them. The migration adds `DENY INSERT, UPDATE ON
  dbo.workflow_state_sort TO cleat_app_role`, as `001_schema.sql:880-886` does for `deployment_secrets`. DELETE stays (retention
  deletes the table through `mssqlWorkflowChildTables`). The trigger still writes because trigger and table share the owner
  `dbo`, so ownership chaining skips the permission check and the DENY with it (DERIVED; family 7 measures both halves).
  **Fallback if it measures wrong:** create the trigger `WITH EXECUTE AS OWNER`. A login outside `cleat_app_role` gets a
  permission error on its first qualifying write (031's warning). **Corrected 2026-12-27 UTC (cleat#5087):** measured, it does not: a login outside
  the role with DML on `workflow_instances` only wrote through both triggers, so 031's warning is wrong for this design and the `DENY` design is
  valid; see `docs/operations/change-feed.md`.
- **MySQL:** the migration chain carries no GRANT or REVOKE (`migrations/mysql/019_…:10`) and there is no per-tenant database
  principal, so the application user is the only writer. The trigger runs as its DEFINER (018's model). MySQL's write boundary
  is the application, not the database. Neither MySQL nor SQL Server has a marker, so neither has a seal guard to bypass.

### 5.5 Sealing (PG)

- **Prevention at READ COMMITTED.** Step 4 of the body is three statements, in this order: (i) the isolation check, (ii) `LOCK
  TABLE <schema>.workflow_state_sort IN ROW EXCLUSIVE MODE`, (iii) `SELECT EXISTS (SELECT 1 FROM
  <schema>.payload_encryption_ever_enabled) INTO marked`. **(ii) and (iii) must stay separate statements in the VOLATILE
  body:** at READ COMMITTED, (iii) then takes its snapshot after the lock is granted (DERIVED). Folding the read into (ii)'s
  statement, or into a STABLE or IMMUTABLE helper (which reuses the calling statement's snapshot, DERIVED), voids the guard;
  family 9(b) catches that. The marking's `TRUNCATE` (ACCESS EXCLUSIVE) conflicts with ROW EXCLUSIVE: if the writer locked
  first, the marking waits for it to commit and then truncates its row; if the marking locked first, the writer waits, reads
  `true`, and writes nothing.
- **Cleanup in the database.** `CREATE TRIGGER payload_encryption_marked_clears_state_sort AFTER INSERT ON
  payload_encryption_ever_enabled FOR EACH ROW EXECUTE FUNCTION <schema>.state_sort_clear_on_seal()`. Body:
  `PERFORM set_config('lock_timeout', '10s', true); TRUNCATE <schema>.workflow_state_sort;`.
  - Row-level, so it fires on the first marking only (`ON CONFLICT DO NOTHING` inserts no row afterwards, DERIVED). Old
    binaries' bare insert fires it; `MarkPayloadEncryptionEnabled` is unchanged.
  - In the marking transaction, so marker and empty table commit together (§5.6 depends on it).
  - `TRUNCATE` is not subject to RLS (DERIVED), so it clears every tenant's rows though the marking sets no tenant; the definer's
    ownership permits it and no one is granted TRUNCATE.
  - **`lock_timeout` (DESIGN CHOICE, 10 s, local to the marking transaction):** without it, the ACCESS EXCLUSIVE request waits
    behind every ROW EXCLUSIVE holder, and every later publisher on a declaring version **and every state-ordered listing**
    queues behind it, unbounded if a session sits idle in a transaction. With it, the worst case is one 10 s stall. On timeout
    the marking raises 55P03 and rolls back; `checkPayloadEncryptionState` returns an error and the worker exits 1
    (`setup.go:2529-2530`). No sealed write has happened, because the worker had not started; a restart retries.
  - `ShardedStore` marks each shard, so each shard truncates its own table.
- **The isolation refusal.** Under REPEATABLE READ or SERIALIZABLE every statement reads the transaction's snapshot. A writer
  whose snapshot predates the marking, publishing to a payload row the marking never touched, is not refused by 40001, reads
  the marker as `false` whatever lock it takes, and would insert plaintext into a freshly truncated table. So step (i) is
  `IF current_setting('transaction_isolation') IN ('repeatable read','serializable') THEN RAISE EXCEPTION USING ERRCODE =
  '55000', MESSAGE = 'cleat: a state-sort projection is written only at READ COMMITTED (this transaction is ' ||
  current_setting('transaction_isolation') || ')'`. 55000 names a state, not a bug (DESIGN CHOICE). A delete-only reconcile is
  not refused (a delete never exposes plaintext). It lives in the trigger, so it covers older writers.
- **The writer census, what is done with each writer, and who holds the pin.** READ: every PG Go writer of `query_state` runs on
  a `*sql.Tx` that begins in `beginTxWithRLS` (`engine/db.go:367-368`) **except one**: `finalizeWorkflowSegmentInner`
  (`store_lifecycle.go:917`) opens `s.db.BeginTx(ctx, nil)` directly and calls `s.setRLSOnTx(tx)` itself (`:923`), so it is
  unpinned by the helper and is named here explicitly. The writers are `PublishQueryState` (`store_publish_query_state.go:28`),
  `writeResultPayload` (`store_lifecycle.go:2036`, called from the transactions at `:864`, `:1066`), `writeErrorPayload`
  (`:1136`, `:1511`), the `finalize_workflow_status` call (a procedure, which runs at its caller's level; its caller is
  the direct-`BeginTx` finalizer above) and `store_defer_phase_failure.go:39`. The existing guard `TestEveryQueryStateWriterBumpsTheVersion`
  (`engine/every_query_state_writer_bumps_the_version_test.go`) scans SQL literals for an assignment of `query_state` and
  **never looks at how the surrounding transaction is opened**, so it is a list of writers and not a check of the pin.
  - A writer in a transaction: S1a opens it through an RC variant of `beginTxWithRLS` (`BeginTx` with
    `sql.LevelReadCommitted`), not a change to every caller. **The finalizer at `store_lifecycle.go:917` is retrofitted by
    replacing its `s.db.BeginTx(ctx, nil)` + `setRLSOnTx` pair with the RC variant**, so it is pinned like the rest. A procedure is pinned by pinning its caller.
  - A bare statement (none seen; UNMEASURED until S1a's census): wrapped in a one-statement RC transaction.
  - A writer cleat cannot pin (an operator's `psql`, a pre-S1 worker, a role whose `ALTER ROLE … SET
    default_transaction_isolation` differs from what the checks below read): **refused by the trigger** with 55000 and the
    message above, its transaction rolls back, the payload row is unchanged.
  - **Two tests hold the pin (family 9(d)).** *Dynamic:* with the database default set to `repeatable read`, **every** census
    writer is driven once and writes its side row: `PublishQueryState`, `CompleteWorkflow` (through `writeResultPayload` and
    the procedure), the finalizer reached through `finalizeWorkflowSegmentInner` (`:917`, its own case, with a `queryState` argument), the failure
    path (`writeErrorPayload`) and the defer-phase failure writer; KP: each writer's `BeginTx`
    unpinned in turn makes that writer's case fail with 55000. *Static:* a sibling of the census test,
    `TestEveryQueryStateWriterTransactionIsPinned`, takes the same set of files and fails if any writer's transaction is opened
    by the unpinned `beginTxWithRLS`, or by a direct `s.db.BeginTx(ctx, nil)` (the `:917` shape), rather than the pinned variant, and fails on a writer file it does
    not know, so a sixth writer cannot be added without the pin (KP: an unpinned call in a census file; a new file with an
    `UPDATE … query_state`). The dynamic test proves the behaviour of the five; the static test is what notices a sixth.
  - On a default-RC server none of this changes anything.
- **Two checks so an operator learns before the first failed write.** (i) **Deploy:** `DeployWorkflowDef` stating a non-empty
  set on PG reads `current_setting('default_transaction_isolation')` in its transaction; above `read committed` it refuses with
  `ErrSortableStateKeysIsolation` (400 over HTTP; a named `cleatctl` error), nothing written (DESIGN CHOICE: cleat cannot know
  that every writer pins). (ii) **Startup:** a PG worker reads the same setting once and, above `read committed`, logs one WARN
  naming it and saying that unpinned writers' publishes on declaring versions will fail with 55000. This catches the operator who
  raises the level after a declaring version exists. Both read what the worker's own connection sees; a per-role setting on
  another role is covered only by the trigger's refusal, and this note says so.
  **Rejected:** a transaction-start marker read (the same snapshot); an advisory lock (it changes no snapshot, and an old
  worker's marking would not take it); refusing worker startup above READ COMMITTED (it would stop workers that never touch a
  declaring version).
- **Deadlock with the marking (DERIVED; no new mechanism).** A publisher T1 holding payload row X and the side table's ROW
  EXCLUSIVE, then waiting for payload row Y held by T2, while T2's trigger waits for ROW EXCLUSIVE queued behind the marking's
  ACCESS EXCLUSIVE, which waits for T1, is a cycle. PG breaks it with 40P01 after `deadlock_timeout` (1 s default), before the
  10 s `lock_timeout`; the victim is the session whose check runs first, not one cleat chooses. A marking victim fails startup
  like 55P03 and a restart retries; a publisher victim rolls back and its retry wrapper re-runs it (S1a confirms each census
  writer retries 40P01 and adds the retry where missing).
- **Family 9(c), written out:** T1 `BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT 1` (takes the snapshot). T2: the marker insert;
  commit (truncates). T1: `UPDATE workflow_payloads SET query_state = '{"rank":"a"}'` on a run of a declaring version whose
  payload row no one else touched → raises 55000. Afterwards `workflow_state_sort` is empty. KP: the migration without the check
  → a row with `"a"` exists after T1 commits.
- Already-marked databases: the table is created empty and stays so. Keyless writers from before the marking keep writing
  plaintext `query_state` (today's behaviour, outside this design) and no projection.

### 5.6 Sealed read and routing

- **The marker rule in the handler:**

      marked := false
      if pes, ok := st.(engine.PayloadEncryptionState); ok {
          m, err := s.markerCache.read(ctx, pes)  // cached true forever (monotonic for application roles, §5.4); re-read while false
          if err != nil { 503 "could not establish whether this database seals published state"; no rows, no cursor }
          marked = m
      }

  A store not implementing it is `marked = false` (every MySQL and SQL Server store; they cannot hold a sealed row, §1 item 13). A
  sharded store errors if any shard lacks it: 503. The **same rule applies to the after-arms read, once per selection attempt
  whose rows could be returned** (the first selection and every reselection of §2): an error discards the rows and answers 503;
  a marker that reads true discards the rows and answers 422, **but only for a selection made from the unsealed projection
  (`localSeals` false), including every reselection of it**. A selection made on the sealed window (S4, `localSeals` true) is
  never rejected for a true marker, because a sealing worker has set it before serving; there only a read error (503) discards
  the page. Neither read falls back to the unsealed route.
- **Before and after the arms (unsealed projection only):** the TRUNCATE and the marker commit together, so an arm that saw an emptied table is followed by
  a marker read that sees the marker; a read that saw the table before saw consistent pre-seal data and is refused anyway if the
  marker is now set. The after-arms read is performed after the **final** selection attempt's arms (and its hydration), not
  once before hydration/reselection: a reselection re-reads the arms and is followed by its own marker read before any rows
  or cursor are returned (§2).
- **Routing table:**

  | `localSeals` | marker | store | route | pagination |
  |---|---|---|---|---|
  | false | false (incl. "not implemented") | any | unsealed (two arms) | `offset>0` → 400 naming the cursor; v2 decoded and bound to the key |
  | false | true | PG/sharded | 422 `ErrStateOrderUnavailableUnderEncryption`, naming `--encrypt-sensitive-payloads` (as `setup.go:2539`) | none |
  | — | read error | PG/sharded | **503** | none |
  | false | false | sharded, a shard lacking the byte-equivalent collation or the validated id-shape constraint (§2) | 422 `ErrStateOrderShardNotEligible`, naming the prerequisite and the operator step | none |
  | true | either | single PG, window on (S4) | window | `cursor` → 400 naming offset |
  | true | either | single PG, window off | 422 naming `--query-state-search-window` | none |
  | true | either | sharded | 422 naming encryption | none |
  | true | either | before S4 ships | 422 naming encryption | none |

  The state-order path decides the sealed case before calling `searchSealedQueryState` and never calls it for `marked &&
  !localSeals`. The state-*filter* route keeps today's behaviour.
- **Handler order (and so which error wins):** (1) parameter checks that need no state: key syntax, `redact`, `cursor` empty or
  combined with `offset`, malformed `offset` — **the cursor's content is not judged here**; (2) exclusions (fail-closed 503);
  (3) resolver (400); (4) sealed decision: the 422s and the marker 503, then **the sharded-eligibility 422** (catalog read per shard; it needs no cursor and precedes cursor decoding, so any cursor gets it; a sealed route's 422 or the marker 503 wins over it, because an unservable route needs no operator DDL); (5) the route's pagination check: unsealed decodes the
  cursor (structure, hash, key binding, `sh` membership, §2), window answers a cursor with its 400 without decoding it; (6) count
  and arms; (7) the final-page read (state hydration under `MaxStateBytes`), with reselection when a selected run vanished (up to
  the 3 attempts of §2); (8) **after-arms marker read on the final selection attempt** (after its last arms read, including a
  reselection): on the unsealed projection, true discards the rows and answers 422 with no cursor; on the S4 window true is
  expected and ignored; on either route an error discards the rows and answers 503; (9) the cursor
  header, then the response. So a malformed cursor against a sealed route, or an ineligible shard, gets 422, never
  `errCursorMalformed`: the route cannot serve any cursor, and the answer must not depend on the token.
- **Tests:** S3's row in §6. Mixed-worker (PG only): keyless worker lists 200; mark from a second handle; the same worker with
  and without the old cursor answers 422 (KP: marker check removed → 200). Unsealed `offset=1` → 400 with no rows and no header;
  `offset=0` → 200. Marked + keyless + window on → 422 with no offset, `offset=1`, and an old cursor (KP: routing through
  `searchSealedQueryState` → 200). **A marked worker that seals locally (S4) serves a window page with 200**, including when
  hydration forces a reselection (KP: the after-arms 422 applied to the window → every window page is a 422). A malformed token against a sealed route → 422 (KP: decode before routing → 400).

### 5.7 Lock conflicts

- **Census of trigger-firing writers per dialect** (statements writing `query_state`, `def_name` or `def_version`), each with its
  retry wrapper: `retryingLockConflict` (MySQL, `mysql_ops.go:1667`), `PublishQueryState`'s retry (018), or
  `withRollbackGuaranteedRetry` (SQL Server, `mssql_retry.go`). A MySQL writer outside a wrapper is wrapped in S1b; a 1205 rolls
  back only the statement by default (`innodb_rollback_on_timeout=OFF`, DERIVED), so the wrapper re-runs the whole transaction.
  SQL Server's wrapper retries only server-rolled-back errors; S1c wraps the rest or states why one cannot be.
- **MySQL gap locks (DERIVED):** exact-PK writes of existing rows take record locks; a new `(run_id, state_key)` takes an
  insert-intention lock, which conflicts only with a gap lock, and nothing here takes one (listings are consistent reads; the
  trigger never range-deletes, deletes a missing key, or reads the side table). The FK check's S lock is on the run row the
  transaction already holds X. The `FOR SHARE` probe's S locks do not conflict with each other.
- **Isolation:** correctness does not depend on the level (MySQL reads no snapshot; SQL Server reads lock), except PG's rule in
  §5.5.
- **Test (family 11):** 32 runs on one declaring version publishing adjacent values (`"v-000100"`, `"v-000101"`, …), interleaved
  with status transitions and heartbeats, **six rounds** (cleat#1755: one round of eight detected a narrow race 4 times in 10).
  Assert every call returns nil and the side table equals the final projection. KP: retry removed from `PublishQueryState`; if it
  stays green the PR says so as a finding.

### 5.8 Resolver, query shape and the state budget

- **Resolver.** `Store.ResolveStateOrder(ctx, filter WorkflowFilter, key string) error`, reading `filter.DefName` and
  `filter.ExcludeDefNames` (taken after the handler sets them, §1 item 3), returning `ErrStateKeyNotDeclared` (400) or nil. `SELECT 1
  FROM workflow_defs WHERE tenant_id=? [AND name=?] [AND name NOT IN (…)] AND <contains> LIMIT 1`: PG `? =
  ANY(sortable_state_keys)`; MySQL `? MEMBER OF (sortable_state_keys)` under `ascii_bin` (S1b checks case-exactness, else
  `JSON_TABLE`); SQL Server `EXISTS (SELECT 1 FROM OPENJSON(sortable_state_keys) WHERE value COLLATE Latin1_General_100_BIN2 =
  ?)`. No index (DESIGN CHOICE; S3 records the plan). Sharded: union over shards. Tests: declared on shard A only; hidden-only
  400 identical to undeclared; hidden plus visible lists no hidden run.
- **Present arm** (skipped when the cursor has `a=true`): `SELECT s.run_id, s.sort_bytes FROM workflow_state_sort s JOIN <run
  tables> ON <id> = s.run_id WHERE s.tenant_id=? AND s.state_key=? AND <shard-dependent keyset on (s.sort_bytes, s.run_id)> AND
  <filters incl. ExcludeDefNames> ORDER BY s.sort_bytes <dir>, s.run_id <dir> LIMIT limit`; the keyset is expanded
  (`sort_bytes > ? OR (sort_bytes = ? AND run_id > ?)` ascending, descending operators swapped) on MySQL and SQL Server. On a
  sharded store the bound is **inclusive** for a shard whose name sorts after the cursor's `sh` in the sort's direction:
  ascending `sort_bytes > ? OR (sort_bytes = ? AND run_id >= ?)` for those shards, strict `run_id > ?` for the rest
  (descending operators swapped); see §2. Returns k rows.
- **Absent arm** (when k < limit): `SELECT <id> FROM <run tables> WHERE tenant_id=? AND <filters> AND NOT EXISTS (SELECT 1 FROM
  workflow_state_sort s WHERE s.run_id = <id> AND s.state_key = ?) [AND <shard-dependent id bound>] ORDER BY <id> <dir> LIMIT
  limit`. The id bound applies when the incoming cursor has `a=true`: ascending, `id > ?` for shards at or before `sh` and
  inclusive `id >= ?` for shards whose name sorts after `sh` (descending operators swapped; single store strict). **Limit
  `limit`, not `limit−k`.**
- **Assembly:** k present rows, then absent rows skipping ids already on the page, until `limit` or exhausted.
  **Sharded:** each shard assembles **ids and sort bytes only**; the merge asks each shard for `clampWorkflowListLimit(limit)`
  rows, not `shardListChunk` (DESIGN CHOICE; the chunk comment's reasoning is restated in the S3 PR); a second chunk would need an
  offset, which is refused. The global page is chosen from these candidates, then hydrated (below), so a losing shard's
  oversized candidate never reaches the budget.
- **Hydration and the byte budget (the arms never read state).** Both arms select ids and sort bytes only; neither carries
  `MaxStateBytes`, so a candidate that the refill discards, or a duplicate, cannot make a page fail. When the request sets
  `include=state`, the store then reads state **for the final page's ids only** (one bounded statement per store or shard), in
  page order, and applies `MaxStateBytes` to that set, exactly as today's scanner does to a page (§1 item 5); on a sharded store the sum runs over the winners of
  all shards in page order, not per shard. A page over the bound
  returns `*ListedStateTooLargeError` from `ListWorkflows`, so the handler answers before it sets `X-Next-Cursor`: **a refused
  page has no next cursor**. On the window (S4) the same rule applies to the sorted, paged ids. Tests (S3 and S4): (a) a selected
  page whose state exceeds the bound is refused with the same error as today's listing and carries no cursor header; (b) a page
  that fits whose discarded refill candidates carry oversized state is returned (KP: the bound applied inside the arms → refused);
  (c) on the cursor path the refusal has no `X-Next-Cursor` (KP: header set before hydration → a cursor on a refused page); (d) **sharded, limit 1: a losing shard's candidate carries state over the bound while the winning row fits** → the page is returned (KP: each shard hydrates its own page under the bound → refused).
- **Cost, named (UNMEASURED):** ordered walks past non-matching entries; a planner abandoning index order; the absent arm's
  per-candidate probe; sparse tails repeating the walk. No planner hints (DESIGN CHOICE).
- **S3 measures on the issue's 250k load** (its re-derive scripts adapted): present-arm first and middle pages beside A and B/F;
  `status` filters at ~1%, 10%, 50%; the issue's case E; the transition page at 0% and 99% absent; **a complete multi-page
  traversal with 1% absent runs spread uniformly by id, reporting per-page time and rows read for every page of the absent
  tail**; on PG a second tenant present; each dialect's absent-arm plan.
- **Id parity (S3):** on a non-C PG database, the traversal's tie order equals `ORDER BY id` for present ties and the tail.

### 5.9 Sealed window (S4)

1. **Route:** the window row of §5.6. The condition at `server.go:893` widens to `filter.HasQueryStateCondition() ||
   filter.OrderState != ""`, after the route's pagination check. Never for `marked && !localSeals`. Disabled window → today's 422;
   sharded → 422 naming encryption.
2. **Validity:** `SearchQueryStateWindow` accepts no state condition when `OrderState` is set, and `OrderAsc` with it; still
   refuses a cursor, and asc for a `created_at` order.
3. **Candidates:** the newest `window` runs by `workflowListOrder(desc)` under the non-state filters, whatever the requested
   direction; select `def_name`, `def_version` and `id_rank`: `SELECT c.*, row_number() OVER (ORDER BY c.id) AS id_rank FROM
   (<candidate query> LIMIT window) c`.
4. **Declaration set:** the `(def_name, def_version)` pairs whose `sortable_state_keys` contains the key (`? = ANY(…)`).
5. **Extraction:** `decryptPayloadJSON`, then a new `openQueryStateRaw` → `map[string]json.RawMessage` (not `queryStateFromJSON`,
   which collapses types), then `extractStateSortValue(raw json.RawMessage) StateSortValue`: a JSON string → its UTF-8 cut to
   512 bytes with trailing `0x00` stripped; null, other types, missing → absent. The caller makes a non-declaring version absent
   and **a run id over 1,024 bytes absent** (`len(id) > 1024`, as the trigger's `octet_length(id) > 1024`). Unreadable state
   counts in `Unreadable` and is excluded.
6. **Filter (optional):** `holdsEveryCondition`, only with state conditions.
7. **Sort, then page:** absent last, `bytes.Compare`, then `id_rank` in the direction; then `pageBounds(offset, limit)`. No Go
   comparison of id strings.
8. **Hydration keeps page order and the budget:** reorder the page query's rows by an `id → position` map; set `ListSortValue`;
   `MaxStateBytes` applies to the paged ids only (§5.8).
9. **Headers:** as today; `X-Total-Count` = matched, absent included; no cursor.

**S4 tests:** order-only both directions; order + filter; mixed versions; a string, `10`, `null`, an object, missing; a value
over 512 bytes and two sharing a 600-byte prefix; `"a\u0000"` (Go-built document) vs `"a"` tie; hydration order; the byte-budget
cases of §5.8; disabled window 422; asc for `created_at` refused; sharded 422; offset `2/2` equals positions 3-4 of `0/4`; cursor
400; **id parity** on a database created with a non-C collation (the test fails, not skips, if it cannot create one), tied values
with ids `a-1`, `B-1`, `b-2`, absent runs with such ids, and a present run with a 1,025-byte id inserted with SQL: the window's
order equals the S3 traversal in both directions and the long id is in the absent tail (KPs: Go tie by `a.ID < b.ID`; the id
rule dropped).

### 5.10 Operational contract and restore

- **Isolation:** PG policy as §5.4; SQL Server joins the tenant security policy as 031's feed tables do (re-find it in
  `003_procedures.sql`); MySQL `tenant_id = ?` in every statement.
- **Lifecycle:** FK cascade with the run; SQL Server retention through `mssqlWorkflowChildTables` (add the table there and to the
  cleat#1265 test list); add to the three cleanup lists (`postgresCleanupTables` and counterparts, checked by
  `cleanup_lists_test.go`); declarations go with the definition row; tenant drop (`cmd/cleatctl/droptenant.go`, `coretables.go`)
  and reseal (`resealpayloads_sensitive_tables.go`): S1 adds the table where the list is "every tenant table" and records which
  role runs each delete (§5.4).
- **MySQL install order and re-run:** column and table first, then triggers (018's header records its gap); `IF NOT EXISTS`,
  `DROP TRIGGER IF EXISTS` before `CREATE TRIGGER`.
- **Restore (nothing measured; all UNMEASURED in §7):** a full `pg_dump`/`pg_restore` (`docs/operations/disaster-recovery.md`;
  re-find) creates triggers in post-data, after rows load, so the side table restores as consistent data (DERIVED). A data-only
  restore fires the payload trigger and collides with the side table's own data on the PK: use `--disable-triggers`
  (superuser). No rebuild command, because there is no backfill. mysqldump writes triggers after data (DERIVED). SQL Server
  backup/restore is page-level and fires nothing (DERIVED).

### 5.11 No-raise table (S1 tests each row per dialect)

| input | behaviour | PG | MySQL | SQL Server |
|---|---|---|---|---|
| non-string JSON value under a declared key | absent | `jsonb_typeof` first | `JSON_TYPE` first | count, then `[type] = 1` |
| JSON `null` | absent | same | same | `[type] = 0` |
| SQL NULL document | `P_new = ∅`, reconciled | `q IS NULL` → ∅ (not `jsonb_typeof`, which yields NULL) | `q IS NULL` → ∅; delete `P_old` by PK | `q IS NULL` → ∅ |
| JSON scalar or string document (incl. sealed) | `P_new = ∅`, reconciled | `<> 'object'` | `<> 'OBJECT'`, `P_old` from `OLD` | refused by `ck_workflow_instances_query_state` before the trigger (§1 item 8) |
| JSON array document | `P_new = ∅`, reconciled | same | same | `ISJSON(q, OBJECT) = 0` |
| marker set (PG) | nothing written; rows deleted | lock, then marker read | n/a | n/a |
| RR/SERIALIZABLE writer, non-empty `P_new` (PG) | raises 55000 | isolation check | n/a | n/a |
| 2 MiB value | cut before encoding | `left()` | `LEFT()` | `LEFT([value])` |
| 5,000-character value (finding 1's shape) | first 512 bytes, present | | | `OPENJSON`, not `JSON_VALUE` |
| two values sharing a 1,100-byte prefix (finding 2's shape) | tie at 512, broken by id | | 512 < 1,024 | |
| multi-row statement | each run projected | per row | per row | set-based over `inserted`/`deleted` |
| PG run id > 1,024 bytes | no row; absent | `octet_length(id) > 1024` | n/a | n/a |
| key containing `.` or `-` | the exact key | `->` text key | quoted path | `[key]` compare |
| definition changed to a version declaring a subset / nothing (direct SQL, §1 item 10) | exactly the new projection | gate 1 | gate 1 | gate 1 |
| property `"rank "` alone | absent | exact | exact | `DATALENGTH` |
| `"rank "` beside `"rank"` | `rank`'s value, one row | exact | exact | `DATALENGTH`, one match |
| `{"rank":"a","rank":null}` | PG/MySQL last wins → absent; SQL Server absent | `jsonb` keeps last | `JSON` keeps last | `COUNT(*) = 1` fails |
| `{"rank":null,"rank":"a"}` | PG/MySQL `"a"`; SQL Server absent | | | `COUNT(*) = 1` fails |
| `"a\u0000"` beside `"a"` | same bytes; tie by id | refused by `jsonb` | strip | strip |
| NUL at byte 512 | stripped | n/a | strip after cut | strip after cut |
| `{"rank":"\ud800"}` (lone surrogate) | no raise from the trigger | refused by `jsonb` (DERIVED) | refused by `JSON` (DERIVED) | stored bytes as converted (UNMEASURED; ≤ 512, no trailing `0x00`) |
| `query_state` changed, version not bumped | projection follows the document | gate 2 compares the document | same | same |
| concurrent publish after the writer's snapshot | final projection matches final document | fresh statement snapshot (RC) or 40001/55000 | `P_old` from `OLD`, `FOR SHARE` | `UPDLOCK` / `READCOMMITTEDLOCK` |

### 5.12 Numbers and rejected options

- **Numbers (not in v1):** every supported publisher writes strings (§1 item 7), so a `number` type would parse strings with one
  grammar in three trigger languages plus Go (JSON-number syntax only; no `+`, leading zeros, `NaN`, `Infinity`, hex, `1_000`; a
  range rule; `-0` and subnormals) and need a per-tenant type registry (a deploy 409, a sharded conflict). Ship strings; document
  zero-padding and fixed-width ISO-8601; a follow-up names the grammar as prerequisite; additive later.
- **Rejected, one line each:** per-site Go writes; a text column with a collation (dialects disagree); options 1 and 2; declaring
  keys on an existing version — **priced**: a per-version reconciliation job reading every run document of the version (about
  1 GB on the issue's 4 KB load, DERIVED), with progress, resumption and per-shard state, and a "declared but not yet projected"
  state the listing must expose (409/503) or it silently sorts unprojected runs absent; nothing on a sealing deployment;
  additive later; routing filters through the side table (Q2); a snapshot cursor; bytes as the id order; an opaque cursor in v1; a
  `number` type in v1; a version filter; a transaction-start marker read and an advisory lock (§5.5); write grants on the side
  table with a tenant-keyed FK instead of the definer trigger (it closes the cross-tenant collision but still lets a role write a
  projection the seal guard never sees).

## 6. Slices

S1a, S1b, S1c, S3, S4: declarations are part of S1 so that no declaration exists before its projection. Until a dialect's S1
part ships, its store refuses a deploy that states `sortable_state_keys` with `ErrSortableStateKeysUnsupported` (400). Numbering
is kept to match the issue; "S1" alone means S1a-S1c together, each for its own dialect. Every code slice adds **a
`scripts/skip-ledger.d/` fragment and a `changelog.d/` fragment**.

| # | slice | depends on | size | deliverable / acceptance |
|---|---|---|---|---|
| S1a | **Shared declaration plumbing + PostgreSQL.** Deploy field, reply echo, `CreateDefRequest` OpenAPI field; validation; immutability including the `workflow_defs` declaration trigger (PG; §5.1); store migration gate; `cleatctl --sortable-state-key` and its skip rule; writers-table re-census (§5.1) and the multi-line `def_version` scan (§1 item 10); MySQL and SQL Server stores refuse a stated set. PG migration: column, `workflow_state_sort`, RLS and policy, the definer projection trigger pair (with the `'{}'` guard), the marker-table trigger with `lock_timeout`, the REVOKEs and SELECT grants (§5.4). READ COMMITTED pinned on every census transaction, with the dynamic and static pin tests; the declaring-deploy isolation refusal and startup WARN; 40P01 retry on census writers; PG cleanup and lifecycle lists; reference docs including `docs/reference/worker-config.md:862-868`; fragments | none | **XL** (it holds the shared plumbing, the PG migration with its privilege and seal work, the pin retrofit and eleven of the fifteen families; if the schedule needs it, the pin retrofit and its two tests move to their own slice S1a-2, depending on S1a, which changes no other dependency) | families 1, 2, 3, 5 (PG), 6 (PG), 7, 8, 9, 10 (PG), 12, 13 (PG), 15 (PG); MySQL and SQL Server refuse a stated set with 400 (KP: the refusal removed → MySQL errors on the missing column, not 400) |
| S1b | **MySQL.** Migration: column, side table, `AFTER INSERT`/`AFTER UPDATE` triggers with the `OLD`-based reconcile and `FOR SHARE` probes; the store's gate and column-naming upsert replacing the refusal; the `workflow_defs` `BEFORE UPDATE` declaration trigger (§5.1); retry wrapping; MySQL cleanup lists; fragments | S1a | M | families 1-3, 5, 6, 10, 11, 12 (MySQL immutability and atomicity), 13, 14, 15, on MySQL |
| S1c | **SQL Server.** Migration: column with `ISJSON` check, side table with `nvarchar(64)` keys, `DENY INSERT, UPDATE` to `cleat_app_role`, the set-based trigger (count before type, `DATALENGTH`, the UTF-8 cut as measured); the gate and upsert; the `workflow_defs` `AFTER UPDATE` declaration trigger (§5.1); `mssqlWorkflowChildTables` and cleanup lists; retry wrapping; fragments | S1a | M | families 1-6, 7 (SQL Server line), 10, 11, 12, 13, 15, on SQL Server |
| S3 | Listing: parse, the 400s, routing, resolver, two arms with refill, `ListSortValue`, cursor v2 with its decode rules, key binding and route-first precedence, the final-page hydration under `MaxStateBytes`, the sharded comparator and per-shard limit, the marker rule, **the sharded eligibility check (per-shard catalog read for the byte-equivalent collation and the definition comparison, the 422 `ErrStateOrderShardNotEligible`, the operator DDL and its docs; §2) and the `(sort value, id, shard name)` order with cursor `sh` (§2)**, **the reselection rule with `ErrListReselectExhausted` mapped to 503 with `Retry-After: 1` (§2)**, global selection before hydration on a sharded store (§5.8), `find-a-run.md`, `design-an-application-on-cleat.md`, the Python SDK docstring; fragments | S1a, S1b, S1c | L | the §5.8 measurements incl. the sparse multi-page traversal; guarantee tests incl. the sharded `(shard, id)` carve-out; refill race (KP: `limit−k`); one test per cursor decode rule incl. `sh` missing on sharded, `sh` present on single store and unknown `sh` (KP: today's v1-only decoder), the key-binding case (a valid-hash v2 token with another `k` → `errCursorMalformed`) and the malformed-token-on-sealed-route case (422); the byte-budget cases (a)-(d) of §5.8; the §2 sharded tests (a)-(f) incl. the uppercase-hex id, the weaker same-named constraint, two shards holding one id in both directions and the numeric-collation refusal; the two reselection tests (delete between selection and read; repeated → 503, KP: drop the lost row silently) and the deletion-plus-sealing interleaving (422, no rows, no cursor; KP: marker read only before reselection → page returned); the 422 precedence cases (ineligible shard vs sealed 422, marker 503, malformed cursor); hidden-only 400; redact 400 with no header; PG mixed-worker 422 (KP: marker check removed → 200); marker read error → 503 (KP: error read as false → 200); MySQL and SQL Server listings with a store that does not implement the interface → 200, a fake that implements it and errors → 503; single-store id parity |
| S4 | Sealed PG single store: order-only window, candidates with `id_rank`, `openQueryStateRaw` + `extractStateSortValue`, sort before offset, order-keeping hydration under the budget **and the reselection rule of §2 (the same two tests on the window, run on a marked, locally sealing worker, which must return 200)**; fragments | S3 | M | the §5.9 test list incl. id parity on a non-C database with a 1,025-byte id; the reselection tests; a marked, locally sealing worker returns 200 for a window page, also after a hydration reselection (KP: the true-marker 422 applied to the window → 422) |

Critical path: S1a → S1b ∥ S1c → S3 → S4. S1b and S1c touch disjoint migration directories and store files; both add one line to
the shared cleanup-list file, a trivial merge.

**S1 test families** (the dialects follow the slice table; KP = the known-positive that must turn the family red):

1. **First publish through the real host call** on a freshly declared version, never republished: side rows exist. KP: migration
   without the trigger → no side row.
2. **Transitions:** (a) present → absent → present → absent; (b) a definition change to a version declaring a subset, and (c) to
   one declaring nothing, **both written as direct SQL** (§1 item 10: no engine writer moves a run); (d) an unchanged publish writes 0
   rows; (e) a direct SQL write of `query_state` that leaves `query_state_version` unchanged (the pattern at
   `the_change_feed_rows_are_tenant_isolated_test.go:113`) updates the side row. KP for (b)/(c): a body that skips reconcile on a
   definition change keeps the stale row. KP for (e): a reinstated "version unchanged → return" gate keeps the stale row.
3. **Clear an existing projection (storage-aware):** PG and MySQL to SQL NULL, `3`, `"s"` and `[1]`; SQL Server to SQL NULL and
   `[1]`, plus an assertion that `3` and `"s"` are refused by `ck_workflow_instances_query_state`, not by the trigger. Zero side
   rows afterwards. KP: a MySQL "non-object → run-wide delete and return" body; a body that returns early without reconciling.
4. **Duplicates and types on SQL Server:** `{"rank":"a","rank":null}` and `{"rank":null,"rank":"a"}` absent; `"rank "` alone
   absent; `"rank "` beside `"rank"` one row. KP: filtering on type before counting projects `"a"`. On PG and MySQL assert
   last-wins.
5. **NUL and padding:** on MySQL and SQL Server `"a\u0000"` beside `"a"` ties and is broken by id; a NUL at byte 512 is stripped;
   measure SQL Server's `0x61 = 0x6100`. A Go unit test of the normalisation. On PG assert `jsonb` refuses `"\u0000"`. KP: without
   the strip, SQL order differs from Go's or stored bytes end in `0x00`.
6. **Shapes:** a multi-row SQL Server statement; every no-raise row per dialect (§5.11) incl. the lone surrogate; a 5,000-character
   value; two values sharing a 1,100-byte prefix.
7. **Write boundary (PG):** (a) a seeded side row of another tenant is invisible (KP: policy dropped → visible); (b) tenant role A
   `INSERT`s `(A, <B's run>, 'rank', …)` → 42501, then B publishes on a declaring version and its row is written (KP: tenant roles
   granted INSERT → A's row lands and B's publish fails with 23505); (c) as `cleat_app` and as a tenant role, `INSERT`/`UPDATE` of
   `workflow_state_sort` after the marking → 42501 and the table stays empty (KP: INSERT granted → a row exists); (d) a publish
   writes `tenant_id` equal to the payload row's, read as the owner; (e) effective privileges after the real migration chain: as
   `cleat_app`, `has_table_privilege` for INSERT, UPDATE, DELETE, TRUNCATE on the table and `has_function_privilege` EXECUTE on
   both functions are false, and the same four table checks for an existing and a new tenant role (KP: the REVOKE lines removed →
   INSERT is true through the default privileges and a direct INSERT lands). Assert on message text, not only SQLSTATE. SQL
   Server: as `cleat_app_role`, a direct `INSERT` is refused (error 229) while a publish through the trigger still writes (KP:
   the `DENY` removed → the direct row lands). MySQL: none (§5.4).
8. **Role grants (PG):** publish on a declaring version as an **existing** tenant role (created before the S1a migration, then
   migrate) and a **new** one (`newTenantWithRole`) → side row written; the existing role's `SELECT` on
   `payload_encryption_ever_enabled` → 42501; its `SELECT` on `workflow_state_sort` succeeds under RLS. KP: the trigger function
   as `SECURITY INVOKER` → the publish fails 42501 naming `workflow_state_sort`; the `DO` loop removed → the existing role's
   SELECT fails 42501. Also publish as every role the census (§1 item 16) finds writing `workflow_payloads`.
9. **Sealing (PG):** (a) the pre-S1 marker statement, copied verbatim as a test constant, run as `cleat_app` with no tenant set,
   empties seeded rows of two tenants with no republish, and a second marking takes no lock (KP: no marker-table trigger); (b) RC
   race: a publish blocked across the marking writes nothing (KP: the marker read folded into the `LOCK` statement or moved before
   it); (c) a repeatable-read snapshot before marking, then marking, then a publish to an untouched payload row raises 55000 and
   the table stays empty (KP: isolation check removed → a plaintext row); (d) **a database with `default_transaction_isolation =
   'repeatable read'`** (set after a declaring version is deployed at RC, then reconnect): (i) **every census writer** is driven
   once and writes its side row, because RC is pinned: `PublishQueryState`, `CompleteWorkflow` (result path and the
   `finalize_workflow_status` procedure), the failure path (`writeErrorPayload`), the defer-phase failure writer, **and the finalizer reached through `finalizeWorkflowSegmentInner` (via `FinalizeWorkflowSegment`, `store_lifecycle.go:2517`) as its own case, since it is the most-called writer** (KP: each
   writer's `BeginTx` unpinned in turn → that case fails with 55000); (ii) the static `TestEveryQueryStateWriterTransactionIsPinned`
   is green and goes red on an unpinned census file or an unknown writer file; (iii) a **bare** `UPDATE workflow_payloads SET
   query_state = …` as a tenant role outside an explicit transaction → 55000 with the message asserted and the payload row
   unchanged (KP: isolation check removed → the row lands); (iv) a declaring deploy → `ErrSortableStateKeysIsolation`, nothing
   written (KP: check removed → 200); (v) worker startup logs the WARN naming `default_transaction_isolation` (KP: check removed →
   no line); (e) a publish transaction held open longer than the timeout makes the marking fail with 55P03 and leaves no marker
   (KP: no `lock_timeout` → the marking waits past the test's deadline); (f) **marker monotonicity:** after the first marking, as
   `cleat_app`, `DELETE FROM payload_encryption_ever_enabled` and an `UPDATE` of it → 42501, the marker remains, and a qualifying
   publish leaves `workflow_state_sort` empty; the three marker-resetting tests (§5.4) still pass on their owner connection (KP:
   the marker REVOKE removed → the DELETE succeeds and the publish writes a plaintext row).
10. **Two-session current-read tests** (reconcile and declaration) on every dialect, as in §5.3. KP: the plain-read variant. A KP
    that stays green is reported as a finding.
11. **Concurrent same-key publishes** on MySQL and SQL Server, six rounds: no 1213/1205/1222 reaches a caller. KP: retry removed.
12. **Declaration:** atomicity with failure injection on one store and on a shard; immutability cases, **including a direct `UPDATE workflow_defs SET sortable_state_keys` as the existing tenant role (add, change, remove, and a case-only `["rank"]` → `["Rank"]` change on SQL Server's binary comparison) refused with the set and side rows unchanged; KP: drop the trigger → the add case leaves runs sorting absent under an accepted key**, and a SQL Server move to a version declaring nothing deletes the affected runs' old side rows; concurrent first deploys;
    the migration gate; the HTTP reply echo; the `cleatctl` skip (KP: today's skip creates no v2); the writers that cannot
    declare keep or store NULL (§5.1).
13. **Lifecycle:** run delete and SQL Server retention leave no row.
14. **MySQL trigger features first:** the migration applies on 8.4 (`JSON_TABLE` over a local, a `CONCAT` path, `FOR SHARE` in a
    trigger); state the minimum versions against `>=8.0`.
15. **Overhead** on 250k runs at 0 and 8 keys: publish, **run creation**, and status/heartbeat workloads (4 KB documents),
    beside today's tree.

If time runs short, a slice's acceptance compresses to this list: one line per family with its known-positive named.

## 7. Not measured, not done

- **UNMEASURED:** every indexed timing (all three options); trigger overhead for publishes, run creation and for non-publishing
  UPDATEs of a run row on MySQL and SQL Server; option 1/2 write-path and backfill costs; whether the trigger produces
  1213/1205 on MySQL or 1205/1222 on SQL Server under concurrent same-key publishes; the metadata-only column add per dialect; a
  `TRUNCATE` from a trigger, the row-level marker trigger not firing on `ON CONFLICT DO NOTHING`, and the 10 s `lock_timeout`
  path; the absent-arm plan, the transition page and the sparse-tail cost; filter-selectivity plans; the SQL Server UTF-8 cast
  and its `COLLATE` placement, the `OPENJSON` long value, and what a lone surrogate converts to; SQL Server zero-padding of
  `varbinary` comparisons and `RTRIM(…, CHAR(0))` on 2022; whether PG admits a run id over 1,024 bytes; whether any PG writer of
  `query_state` is a bare statement (S1a's census; none seen at `b19cc225`); whether a multi-line `SET` assigns `def_name` or
  `def_version` (§1 item 10); `TRUNCATE` bypassing RLS; whether firing a trigger checks EXECUTE on its function; SQL Server ownership
  chaining past the DENY; which session PG picks as the 40P01 victim against the marking; data-only restore with the side table;
  mysqldump trigger order; where each dialect records `schema_migrations` relative to the migration's statements; the MySQL
  trigger features and their minimum versions (vendor docs suggest 8.0.4, 8.0.1, 8.0.17, DERIVED); the current-read claims per
  dialect (the two-session tests decide); SQL Server BIN2 padding of `OPENJSON`'s `[key]`, and PG/MySQL keeping the last
  duplicate; whether any writer runs at SQL Server SNAPSHOT isolation; the cost of the ROW EXCLUSIVE lock and of the definer call
  per projection-writing statement.
- **DERIVED:** the index-key arithmetic; the refill proof; the lock-before-read argument; the after-read marker argument; the
  pre-cut argument; the zero-padding argument; the MySQL FK collation rule; the reconcile invariant; the MySQL gap-lock argument;
  the current-read argument per dialect; the migration gate's coverage of non-server writers; the backfill's ~1 GB read; the
  options' DDL lock behaviour; the payload policy checking new rows (so `NEW.tenant_id` is the writer's tenant); PG `jsonb`
  refusing `\u0000` and lone surrogates; the default privileges reaching the new table and functions (read from
  `001_schema.sql:3112-3117`, checked by family 7(e)); the deadlock cycle with the marking.
- **REPORTED:** the MySQL functional-index observation (§3 option 2), UNMEASURED here.
- **MEASURED:** nothing. Nothing from the issue was re-run, and no container was started.
- **DESIGN CHOICE numbers:** 512 bytes; the 1,024 pre-cut; the 64-byte key; 8 keys; the 1,024-byte PG id skip; the per-shard
  state-order limit; the offset 400; the redact 400; the isolation refusal (55000); READ COMMITTED pinned on PG writers; the
  declaring-deploy refusal above READ COMMITTED and the startup WARN; the marker REVOKE; 503 on a marker read error; the 10 s
  marking `lock_timeout`; hydration of the final page only.
- **Not done, each a named follow-up:** `cleat deploy --sortable-state-key` (after cleat#4878 S4/S5); a flag for
  `deploy-workflow`; library-member declarations; sorting runs of versions deployed before S1 or without keys (needs the priced
  backfill in §5.12 with a visible "not yet projected" state); numbers (prerequisite: the string grammar); a `def_version`
  filter; an opaque cursor allowing redaction; a sharded window; absent-marker rows if S3's sparse-tail measurement is poor (a
  measured trigger for a new issue, not planned work).
