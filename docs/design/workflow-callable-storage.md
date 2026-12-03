# Workflow-callable kvstore and eventstore functions: replay, tenant rules and SDK wrappers (cleat#4518)

**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.

Written 2026-12-03, code read on `develop` at `307cec13`. The task that asked for this document cited its places at `a3a70265`; `git diff --stat a3a70265 307cec13` over `plugins/kvstore plugins/eventstore plugin/plugin.go engine/plugins.go engine/plugin_call_context.go engine/plugindb_tenant.go python-sdk/cleat_sdk/plugins.py` is empty (**READ**, run 2026-12-03), so none of those files differ. Where a line number is cited it is the line at `307cec13`.

---

## 1. Questions a maintainer must answer

**Already decided (2026-12-03):** the storage plugins `kvstore` and `eventstore` ARE to be callable from a workflow in 0.7.0. This document asks HOW, with what guarantees and in what order. No row below reopens whether.

Every open question in this document is a row here, each with a recommendation and the section that argues it. A reader of this table alone can decide. Rows marked **(owner)** are limits and policies the owner sets; the recommendation is a starting value or a shape, not a number.

| # | Question | Recommended answer | § |
|---|---|---|---|
| 1 | What is missing, and so what is in scope? | Host functions for `kvstore` and `eventstore` (neither registers any), registered with `plugin.RegisterTyped`; a Python `audit_record_event`; and a wrapper census for the SDKs that have typed wrappers (Python, Rust, Java), against a shrink-only baseline. `jobqueue` comes later: it is a dispatcher, not state. | 3 |
| 2 | Which `kvstore` functions? | `get`, `put` (an optional `expected_version`), `delete` and `list` (prefix; keys, versions and sizes, **no values**). | 4 |
| 3 | Which `eventstore` functions? Does the SSE stream apply? | `append` and `read` (`from_sequence`, `limit`, and a byte budget). SSE has no meaning for a workflow, which receives one recorded answer per call. | 4 |
| 4 | How does a workflow tell a conflict, a missing key and an oversize value apart? | As typed response fields (`found: false`; `conflict: true` with `current_version`; `too_large: true` with `size`), so a workflow branches on a field and does not parse a message. A missing or unusable tenant, a refused key or an over-cap write are errors. | 4 |
| 5 | **(owner)** What is the largest response and request a storage host call may carry? | A cap the owner sets at or below 64 KiB (the smallest buffer an SDK offers on its first call; on Java also the whole request region). The function measures its **encoded** response, after `json.Marshal`, against it; `put` and `append` measure their re-encoded request against it. | 4 |
| 5a | What does `get` or `read` return when the encoded response would exceed the cap? | `found: true, too_large: true, size: N, version: V` with no value, decided after marshalling, never errCode 7 with a truncated prefix. `size` is the encoded length the function measured. HTTP's `MaxValueSize` stays as it is. | 4 |
| 5b | **(owner)** Page bounds for `list` and `read`? | At most 100 items **and** a byte budget on the encoded page below the cap in row 5; a page stops at whichever comes first and returns a `next` cursor. An event whose own encoded entry exceeds the budget is returned as an entry with `too_large` and `size`. | 4, 7 |
| 5c | **(owner)** Largest key and stream id? | At most 255 **bytes** of UTF-8, refused by the function before any statement, on every dialect. The columns are `TEXT` on PostgreSQL and 255 characters on MySQL and SQL Server; 255 bytes fits all three, and without a bound one call succeeds on one dialect and fails on two. | 4, 7 |
| 6 | Replay policy for the reads (`kvstore.get`, `kvstore.list`, `eventstore.read`)? | `Idempotent: true`, `SameValueOnReplay: false`, as `pgvector.search` is registered, so a replay serves the recorded answer. | 5 |
| 7 | Replay policy and crash-window behaviour for the writes (`put`, `delete`, `append`)? | Not `Idempotent`. **The storage function derives a dedup token** from `CallContext` (tenant, `WorkflowID`, `RunID`, `Step`) as `record_event` derives its row id, and stores the token with the first result in a per-plugin dedup table **in the same transaction as the write**; a re-execution returns the first result, and a concurrent duplicate loses on the token's primary key, rolls back and returns the stored result. For `eventstore.append` this needs a change to `appendOnce` (section 5). | 5 |
| 7a | What does a write do when `CallContext.RunID` is empty (a test harness, an embedder that builds `CallContext` itself)? | No dedup, as `record_event` does, stated in the wrapper's documentation. Refusing would make every harness test of a writing workflow fail. | 5 |
| 7b | Can a deliberately re-executed step hit an old token and skip a write the operator meant? | No for retry and re-replay, which resume from the existing history; a continue-as-new successor has a fresh id. Reuse of a workflow id after its row is deleted is **UNMEASURED** (command in section 12), and the recommendation is to read that answer before the write slice ships. | 5 |
| 7c | Is a non-writing outcome (a conflict, a missing key on `delete`, `too_large`) stored under the token? | No. Only an outcome that wrote stores a token: a non-writing outcome has no side effect to protect, and after a crash its first answer was never recorded, so a re-execution may answer differently without contradicting anything a workflow saw. | 5 |
| 8 | Ship the writes before the dedup storage exists? | No. Ship the reads first, and the writes in the same slice as the dedup table (three dialects), never with a caller-supplied key alone. | 5, 11 |
| 8a | **(owner)** How long are dedup rows kept? | Longer than a run can stay resumable, swept by each plugin's background job: `eventstore` adds a statement to its existing `Run`; `kvstore` has no background job and gains one. The owner sets the days. | 5, 7 |
| 9 | Where is a call with a missing or unparseable tenant refused, on PostgreSQL, SQL Server and MySQL? | In the storage function, before any statement, on every dialect, through one private helper per storage plugin (no new public `plugin` API). Thirteen plugins write this refusal inline today. | 6 |
| 10 | How is cross-tenant isolation tested per dialect? | One known-positive per dialect: a row of **another** tenant that must be neither read nor changed. On MySQL it is statement-level (`WHERE tenant_id`). One skip-ledger fragment per dialect-gated test. | 6 |
| 11 | **(owner)** A per-tenant quota (keys, bytes, events)? | A per-tenant key-count and byte quota checked on `put` and `append`; the owner sets the values. `tenantquota` exists and bounds no storage. | 7 |
| 12 | **(owner)** An expiry for `kvstore`, a retention for `eventstore`? | No `kvstore` TTL in v1 (there is no column). `eventstore` keeps its global `RetentionDays` sweep, which runs across tenants; the document says so. | 7 |
| 13 | **(owner)** How is a workflow that loops on `put` stopped? | Today a tight loop is interrupted by the per-invocation bounds (READ), but what becomes of the run afterwards is UNMEASURED, and a loop that suspends between writes meets a fresh bound each segment. Recommend a per-tenant write rate on the storage functions (the owner sets it); no limit in v1 is acceptable only with that residual written down. | 7 |
| 14 | A value written through a host call lands in the run's history and in a plaintext plugin table. Is it audited? | Document it and add **no separate audit row in v1**: the run's history (input and output) is the trail. `SecretOnlyFields` does not apply (input-only, and it forbids re-invoke). | 8 |
| 14a | **(owner)** When payload encryption is configured, history seals plugin input and output but the storage tables are plaintext. Seal the stored values too? | Not in v1: state the contrast here and in the wrappers' documentation; sealing is a later per-plugin slice if the owner wants it. | 8 |
| 15 | Generate the SDK wrappers, or census them? | A census per SDK with typed wrappers (Python, Rust, Java), run by extending the cleat#3789 Go test (not a new script): it fails on a registered `(plugin, function)` with no wrapper unless the pair is in a shrink-only baseline, and fails when a listed pair gains a wrapper. Go stays generated. TypeScript and C# have only a generic call, so they have no census until they have typed wrappers. Generation for the three hand-written SDKs is priced and deferred. | 9 |
| 16 | The smallest slice: the Python `audit_record_event`? | Ship it first with the Python census and its baseline. It keeps `record_event`'s present input (`event_type`, `details`, `event_id`), so it does not wait for the `actor` decision. | 9, 11 |
| 17 | What does the vendor comparison decide? | Nothing by itself. It shows prior art, not a requirement; a claim not found on a vendor's own pages is UNVERIFIED and is not used in the argument. | 10 |
| 18 | In what order are the slices? | S1 the Python audit wrapper plus the Python census; S2 the tenant helper plus the `kvstore` reads; S3 the `kvstore` dedup table (three dialects) plus the `kvstore` writes; S4 `eventstore` `read`, then `append` with its dedup table and the `appendOnce` change; S5 the other SDKs' wrappers and censuses; S6 documentation. `jobqueue` comes later. | 11 |

**Which code tasks this document feeds.** `plugins/kvstore/`, `plugins/eventstore/`, `python-sdk/cleat_sdk/plugins.py`, the other SDKs' plugin wrappers (`crates/cleat-sdk/src/plugins.rs`, `crates/cleat-java/src/main/java/cleat/Plugins.java`, `packages/cleat-ts/groups/plugins.ts`) and `cmd/cleat-gen/`. **None of them starts before this document has merged and a maintainer has answered the table above.** The document changes no behaviour and adds one file.

**The labelling rule of this document.** Every claim is marked **READ** (a place: file and function or line, the issue, or a vendor URL with a date), **DERIVED** (worked out from READ rows; not run), **INFERRED** (reasoned from documentation or from how something is built; not run) or **UNMEASURED** (not settled; section 12 gives the command or test). A claim that carries none of the four is not made. **Nothing here was run** beyond reading files and listing them with `grep` and `git`; no container, database, build or benchmark was started. Every test named below is *proposed*, never existing, unless a row says READ. Vendor claims are READ from the vendor's own page on 2026-12-03 or are marked UNVERIFIED.

---

## 2. What happens today

### 2.1 What exists

| # | Fact | Label, where |
|---|---|---|
| 1 | **Neither `kvstore` nor `eventstore` registers a host function.** Neither plugin has a `RegisterHostFunctions`. | READ, `grep -rln 'func .*RegisterHostFunctions' plugins/*/ \| grep -v _test` at `307cec13` lists thirteen files (auditlog, blobstore, email, eventtriggers, featureflags, kafkaconnect, llm, notifications, pagerdutyalert, pgvector, scheduler, slacknotify, webhookingest) and neither plugin is among them. `jobqueue` is absent too. |
| 2 | `scheduler`'s `RegisterHostFunctions` registers nothing: it returns nil. | READ, `plugins/scheduler/host_functions.go:12-16` |
| 3 | The issue's table (audit-log and notifications have functions; the rest have none) is **out of date**: twelve plugins register functions, and `kvstore`, `eventstore` and `jobqueue` are not among them. The names registered (the `Register` and `RegisterTyped` calls in `plugins/*/host_functions.go`; a bare `grep -n 'Name:'` also prints non-registration lines such as `plugins/llm/host_functions.go:346,355`): auditlog `record_event`; blobstore `put`, `get`; email `send`, `send_template`, `check_status`; eventtriggers `await_event`; featureflags `evaluate_flag`; kafkaconnect `produce`; llm `chat`, `chat_stream`, `embed`, `list_models`; notifications `send_webhook`; pagerdutyalert `trigger_incident`, `resolve_incident`; pgvector `search`, `upsert`, `delete`; slacknotify `send_message`; webhookingest `await_webhook`. | READ, the command above at `307cec13` |
| 4 | Only three plugins use `plugin.RegisterTyped` (auditlog, email and webhookingest, five call sites between them); the rest use a plain `scope.Register`, which `cleat-gen plugin-client` cannot see. These are the three plugins `cleat/pluginclients/` holds. | READ, `grep -rn 'plugin.RegisterTyped' plugins --include='*.go' \| grep -v _test \| wc -l` prints 7 lines at `307cec13`, of which two are comments (`plugins/auditlog/host_functions.go:67`, `plugins/webhookingest/host_functions.go:38`) and five are call sites (auditlog 1 at `:76`, email 3 at `:25,28,31`, webhookingest 1 at `:23`); a text search cannot tell a call from a sentence about one, so count the calls with `grep -rn 'plugin.RegisterTyped(' plugins --include='*.go' \| grep -v _test \| grep -v '//'`; `cmd/cleat-gen/pluginclient.go` header |
| 5 | **The Python `Plugins` class has no audit method and no email method.** It wraps blobstore, `await_event`, `evaluate_flag`, `produce`, `send_webhook`, incident, `send_message`, `await_webhook`, llm and pgvector. | READ, `python-sdk/cleat_sdk/plugins.py:335` (`class Plugins`) and its `def` lines (:403 to :1043); `grep -n 'audit\|email\|record_event\|send_template' python-sdk/cleat_sdk/plugins.py` prints nothing |
| 6 | The HTTP surface of `kvstore`: `GET`, `PUT` and `DELETE /kv/{key}` and `GET /kv`. An `If-Match` header carries the expected integer version (`409` on a mismatch); no `If-Match` is an unconditional upsert; `413` over `MaxValueSize` (default 1 MiB). | READ, `plugins/kvstore/routes.go:20-23` (routes), `handlePut` (`If-Match`, 409, 413), `plugins/kvstore/plugin.go:42,74-75` |
| 7 | The HTTP surface of `eventstore`: `POST /events/{stream_id}` (append), `GET /events/{stream_id}` (read), and an SSE stream. `MaxEventSize` defaults to 1 MiB. | READ, `plugins/eventstore/routes.go` (`RegisterRoutes`), `plugins/eventstore/plugin.go:45,78-79` |
| 8 | The tables: `kv_store (tenant_id, key, value, version, created_at, updated_at)` with primary key `(tenant_id, key)` and **no expiry column**; `event_stream (tenant_id, stream_id, sequence, event, created_at)` with primary key `(tenant_id, stream_id, sequence)`; `event_stream_head` carries the sequence per `(tenant, stream)`. | READ, `plugins/kvstore/migrations.go:14-45`; `plugins/eventstore/migrations.go:12-51,189-207` |
| 9 | `key` is `TEXT` on PostgreSQL, `VARCHAR(255)` on MySQL and `NVARCHAR(255)` on SQL Server; `stream_id` is `TEXT`, `VARCHAR(255)` and `NVARCHAR(255)` likewise. HTTP `PUT /kv/{key}` checks only that the key is non-empty. | READ, `plugins/kvstore/migrations.go:14,25,37`, `plugins/eventstore/migrations.go:14,27,42`, `handlePut` |
| 10 | The value column differs per dialect: `JSONB` on PostgreSQL (which normalises: whitespace and key order are not preserved), `LONGTEXT` with a `JSON_VALID` check on MySQL after the third migration of `kvstore` (kept as sent), and `NVARCHAR(MAX)` on SQL Server (kept as sent). So **the stored length is not the response length**, and a workflow that stores an object and reads it back may see its keys reordered on PostgreSQL. `event_stream.event` is likewise `JSONB` on PostgreSQL and `JSON` on MySQL (`plugins/eventstore/migrations.go:14,27`), so an event read back is normalised too, and the encoded-length rule in section 4.3 applies to `read` entries the same way. | READ, `plugins/kvstore/migrations.go:14-45,80-96`; the normalisation of `JSONB` is **INFERRED** from the PostgreSQL documentation and not run |
| 11 | `kvstore` `list` defaults to 50 items and caps at 1000; its `prefix` is bound as the Go string `prefix + "%"` with no escaping, so a `%` or `_` in a prefix is a wildcard. `eventstore` `read` defaults to 100 and caps at 1000. | READ, `plugins/kvstore/routes.go:269-297`, `plugins/eventstore/routes.go:370-378` |
| 12 | `eventstore`'s background job deletes events older than `RetentionDays` (default 30 when `RetentionDays` is 0; only a **negative** value disables it) across **every tenant**, hourly, under `plugin.AcrossAllTenants`; `event_stream_head` is never deleted. `kvstore` has **no background job** and no expiry. | READ, `plugins/eventstore/background.go:15-100` (`cleanup` sets 30 when the value is 0 and skips only when it is below 0; the field comment at `plugins/eventstore/plugin.go:46`, "<=0 disables cleanup", is stale), `deleteEventsOlderThan`, `plugins/kvstore/` has no `background.go` |
| 13 | `eventstore` `append` runs in a transaction that `appendOnce` opens itself with `p.db.Begin(ctx)` and commits before returning; on a duplicate-key error on the event insert it resyncs the stream head and inserts again at `MAX+1`; `handleAppend` retries a retryable error up to 32 times. | READ, `plugins/eventstore/routes.go:259-340` (`appendOnce`), `:73-85` (`isRetryableAppendError`), `:167-190` (`maxAppendAttempts = 32`) |
| 14 | `isPKConflict` matches **any** error text containing `duplicate`, `unique`, `PRIMARY KEY`, `2627`, `1062` or `23505`, and `isRetryableAppendError` returns true for every such error. | READ, `plugins/eventstore/routes.go:26-37,73-85` |

### 2.2 How a plugin function is reached, recorded and replayed

| # | Fact | Label, where |
|---|---|---|
| 15 | A plugin function is reached through the existing `plugin_call` import, with the plugin and function names passed as strings. **A new plugin function needs no new import and no `ABI.md` change.** | READ, `ABI.md:1693` (section 2.49, `plugin_call`), `engine/imports.go:566-588` |
| 16 | No per-function step spec exists: one step kind covers every plugin call. | READ, `engine/plugins.go:481-504` (`pluginCallStep`, its `Identity` and `Reinvoke`) |
| 17 | A replayed `plugin_call` re-runs its function only when the registry says it is BOTH `Idempotent` and `SameValueOnReplay`; otherwise the recorded answer is served. The registry decides, not the record. | READ, `plugin/plugin.go:755-` (`FuncOptions`), `engine/plugins.go:552-554` (`mayReinvokePluginCall`) |
| 18 | **Plugin calls carry no write-ahead intent.** The function runs, and then the event is recorded; a crash between the two re-runs the function on resume. That is a re-execution, not an `ErrAmbiguous`, unlike the `cleat_call` path. | READ, `plugin/host_helpers.go:14-19`, `plugins/auditlog/host_functions.go:113-122`; `ABI.md:395` ("At-Least-Once Semantics", which describes `cleat_call`) and `docs/durable-calls.md` sections 1 and 2; `grep -n 'Pending\|intent' engine/plugins.go` finds nothing |
| 19 | `plugin.CallContext` carries `TenantID`, `WorkflowID`, `RunID` and `Step`, and no response bound and no call count. `RunID` is `execRunID`, which the engine sets to the workflow id; `Step` is `guestStepAt(step)`, the recorded step with operator audit rows not counted, so it stays equal to the step the same call carried before an operator acted. | READ, `plugin/host_helpers.go:11-48`, `engine/plugin_call_context.go:65-85`, `engine/executor.go:285,632`, `engine/operator_audit_rows.go:104-116` |
| 20 | A function's Go error reaches the guest as errCode 1 with its message; a response over the host ceiling is errCode 7 (`OutputTruncated`), a failure. | READ, `ABI.md:154-158,270-279` |
| 21 | `RegisterTyped` decodes the input strictly into `Req` (an unknown field is refused), calls the function, and encodes `Resp` with `json.Marshal`. The function never sees the guest's raw bytes. | READ, `plugin/typed.go:52-68` |
| 22 | `auditlog.record_event` is the model for a write: it derives a row id from `(tenant, WorkflowID, RunID, Step)` under its own namespace (`recordEventStepID`), dedups on that id inside its own append transaction, and falls back to no dedup when `RunID` is empty. | READ, `plugins/auditlog/host_functions.go:206-216,322-333` |
| 23 | The closest read: `pgvector.search` (`Idempotent: true`, `SameValueOnReplay: false`, because the index is mutable). The closest write: `pgvector.upsert` and `delete` (a DB write, deliberately not `Idempotent`), plus `auditlog.record_event` for the dedup. | READ, `plugins/pgvector/host_functions.go:21-47` |

### 2.3 How the tenant reaches a plugin function (the three tenant facts, re-read at `307cec13`)

| # | Fact | Label, where |
|---|---|---|
| 24 | **Fact 1, the tenant reaches a workflow-invoked plugin function.** `pluginCallContext` sets `plugin.CallContext.TenantID` from the session's tenant, calls `plugin.WithCallContext`, and returns `s.tenantScopedContext(ctx)`; that function ends in `tenantctx.With(ctx, tid)`; `beginTenantTx` reads `tenantctx.From(ctx)` and sets `cleat.tenant_id` on the transaction. An earlier reading held that a workflow-invoked plugin table would not be protected because the keys differ; **at this head that is refuted for PostgreSQL and SQL Server**. | READ, `engine/plugin_call_context.go:65-85,100-113`, `engine/plugindb_tenant.go:100-140` and the comment at :28-45, `git log -S tenantctx.With -- engine/plugin_call_context.go` prints `3f1a1205` (#1492); the test the comment names is `TestBothPluginCallPathsCarryTheTenant` (`engine/both_plugin_call_paths_carry_the_tenant_test.go:34`) |
| 25 | `pluginCallContext` is called at exactly two places, `PluginCall` and the streaming entry point, and `plugin.WithCallContext` has one non-test call site, inside `pluginCallContext`. So no second path builds a plugin context without `tenantScopedContext`. | READ, `grep -n 'pluginCallContext' engine/plugins.go` (:721, :936); `grep -rn 'plugin.WithCallContext' --include='*.go' . \| grep -v _test` (one line, `engine/plugin_call_context.go:83`) |
| 26 | **Fact 2, `tenantScopedContext` is not fail-closed.** With an empty tenant it returns `ctx` unchanged; with a tenant that does not parse as a UUID it logs a warning and returns `ctx` unchanged; the plugin call goes on with no `tenantctx`. The function's own comment says a caller that requires a tenant must fail closed on its absence. | READ, `engine/plugin_call_context.go:100-113`; a test pins that the call goes on (`TestAnUnparseableTenantDoesNotFailThePluginCall`, `engine/both_plugin_call_paths_carry_the_tenant_test.go:121`) |
| 27 | Nothing validates a tenant id where it is set: `WithTenantID` stores a plain string. Whether the worker can ever pass a non-UUID is UNMEASURED. | READ, `engine/engine.go:301`; the worker's call site is `cmd/cleat-worker/setup.go:4134` (`engine.WithTenantID(wf.TenantID)`); where `wf.TenantID` can be non-UUID is **UNMEASURED** (section 12) |
| 28 | With no `tenantctx`, on PostgreSQL and SQL Server `beginTenantTx` returns `(nil, nil)` at the tenant check, so the statement runs with the session value unset and a row-level policy refuses it. That refusal is the policy's, not the function's. | READ, `engine/plugindb_tenant.go:125-129`; the policy's fail-closed behaviour is **INFERRED** from `plugins/kvstore/migrations.go` (the `TenantScoped` migration comment) and not run |
| 29 | **Fact 3, MySQL has no row-level-security transaction.** `beginTenantTx` returns `(nil, nil)` for any dialect other than PostgreSQL and SQL Server. `CallContext.DB` is **not** `getPluginDB`: `pluginCallContext` sets it to `s.engine.db`, the handle `WithDB` installs (under `--tenant-isolation=role`, the tenant's own pool), and no plugin reads it (`cmd/cleat-worker/setup.go:4187-4209`). `getPluginDB` builds `plugin.Environment.DB`, the handle a plugin keeps from `Init`, one `SQLDBAdapter` over the shared plugin pool (or the main pool). **A storage host function should use its own `p.db`**, as every plugin statement does today; reading `cc.DB` would run the statement on a different pool. `scopeToTenant` for the MySQL store does no per-call scoping. So on MySQL a plugin function's isolation rests on the `tenant_id` in every statement and on that pool. **MySQL is single-tenant only by a documented product decision** (`tiers.yaml` D1, `:508-550`, component `multi-tenancy-mysql` at `:652-660`: a unique key on `tenants` refuses a second tenant; `plugin/migration.go:777-779`: on MySQL tenancy is a database boundary rather than a policy). So nothing here designs or claims MySQL multi-tenant isolation. | READ, `engine/plugindb_tenant.go:100-103`, `cmd/cleat-worker/server.go:3497-3502` (`getPluginDB`), `cmd/cleat-worker/main.go:320-335` (`scopeToTenant`), `cmd/cleat-worker/main.go:1714,2111` (its callers), `engine/plugin_call_context.go:76-78` (`cc.DB = s.engine.db`) |
| 30 | Every `kvstore` statement carries `tenant_id` in all three dialect query sets and in the inline statements of `routes.go`; every `eventstore` statement does too, **except** the retention sweep `deleteEventsOlderThan`, which runs cross-tenant on purpose. | READ, `plugins/kvstore/queries.go`, `plugins/kvstore/routes.go:64,146,207,247,284`; `plugins/eventstore/queries.go:130-137`, `plugins/eventstore/background.go:48`. A scan of those four files for a statement literal with no `tenant_id` reports the sweep and two fragments of statements split across a string concatenation (`queries.go:37` and `routes.go:281`), which carry `tenant_id` in the neighbouring fragment (READ, by opening both) |

### 2.4 The SDK wrappers today

| # | Fact | Label, where |
|---|---|---|
| 31 | **Go: generated.** `cleat-gen plugin-client` loads a plugin package with type information and emits a typed client from its `plugin.RegisterTyped` call sites; `cleat/pluginclients/` holds three (`auditlog`, `email`, `webhookingest`); `scripts/check-generated-plugin-clients.sh` (a `CLIENTS` array) checks they are current, and CI runs it. A function registered with a plain `scope.Register` is invisible to it. | READ, `cmd/cleat-gen/pluginclient.go` header, `ls cleat/pluginclients/`, `scripts/check-generated-plugin-clients.sh:64,104,187`, `.github/workflows/ci.yml:1327-1328` |
| 32 | **Python, Rust, Java: hand-written**, with no generator. **One guard already spans the registry and two wrappers, in the other direction:** `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` (cleat#3789) builds the registry from `plugin.Discover` and each plugin's `RegisterHostFunctions`, reads `python-sdk/cleat_sdk/plugins.py` and `crates/cleat-java/src/main/java/cleat/Plugins.java` with regexes, and fails when a wrapper names a `(plugin, function)` the worker cannot resolve (a known-positive control, an extractor floor `minCalls`, and a shrink-only grant `notLinkedOnPurpose`). It does not read Rust, and it does not ask whether a registered function **has** a wrapper, which is what a census adds. | READ, `python-sdk/cleat_sdk/plugins.py:335`, `crates/cleat-sdk/src/plugins.rs:173-431`, `crates/cleat-java/src/main/java/cleat/Plugins.java` (a nested result class per function) |
| 33 | **TypeScript and C# have no per-plugin wrapper**, only a generic call: `pluginCall<T>(plugin, func, input)` in TypeScript and `PluginCall(pluginName, functionName, inputJson)` in C#. "A function with no wrapper" is vacuous there. | READ, `packages/cleat-ts/groups/plugins.ts:55-61`, `packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33-42` |
| 34 | `wasm/generator.go` is the `//go:wasmimport` stub generator. It emits the **generic** `plugin_call` import stub (`pluginName`, `functionName`, `inputJSON`, `response`) and no typed per-function wrapper, so it has nothing to do with plugin wrappers and a new plugin function changes nothing in it. | READ, `wasm/generator.go:359-368` |

### 2.5 Response size: three different quantities

| # | Fact | Label, where |
|---|---|---|
| 35 | The host ceiling on one host-call response is **2 MiB by default** (`DefaultMaxHostCallResponseBytes = 2097152`); over it the call fails with errCode 7. The Go and Rust guests compile their own 2 MiB ceiling in. | READ, `engine/response_buffer.go:7-27` |
| 36 | The entry-point input and output region is 1 MiB (`DefaultOutBufSize`). `ABI.md`'s `response_max_len` row quotes that constant ("1048576"), and `scripts/check-doc-consistency.sh` requires the quoted figure to match it; **that is not a stale figure**. | READ, `engine/memory.go:37`, `ABI.md:148,433,465,1712` (the last is the `plugin_call` row), `scripts/check-doc-consistency.sh:52-77` |
| 37 | What each SDK offers as `response_max_len` for `plugin_call`: Java a fixed **64 KiB** that never grows (`HostCalls.java:1660-1682`, `Memory.java:30`); Rust and TypeScript start at 64 KiB and double toward 2 MiB **only after** a truncation, and the call that truncated fails (`crates/cleat-sdk/src/memory.rs:6-20`, `host_calls.rs:1175-1182`; the TypeScript guest calls the Rust binding, `crates/cleat-js-plugin/src/groups/plugins.rs:9,22`); Go a 64 KiB floor and 2 MiB ceiling (`wasm/adapter_component.go:214-215`; which generated stub a Go guest's `plugin_call` uses is **UNMEASURED**, `grep -n 'plugin_call' wasm/*.go`); Python and C# are WIT component imports with no guest buffer, bound by the host's 2 MiB (`python-sdk/cleat_sdk/host_calls.py:260-262`, `packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33-40`). | READ, the places given |
| 38 | `encoding/json`'s `Marshal` compacts a `json.RawMessage` and escapes `<`, `>`, `&`, U+2028 and U+2029 as six-byte `\u00XX` sequences by default. So a stored value of 60 KiB of `<` encodes to about 360 KiB, and a whitespace-padded 70 KiB value can encode under 64 KiB: **the stored length bounds the encoded response in neither direction.** | DERIVED from `plugin/typed.go:66` (READ) and the `encoding/json` documentation (**INFERRED**; a three-line Go program would settle it, section 12) |
| 39 | **The Java request is a second bound on the same 64 KiB.** `packStrings` packs plugin name, function name and input JSON consecutively from `SCRATCH_BASE`, the output region starts at `SCRATCH_BASE + OUT_BUF_SIZE`, and `Memory.writeString` writes at most `maxLen` bytes while `packStrings` reports the full length. A single argument over 64 KiB is silently truncated while the host is told its full length, and three strings together over 64 KiB run into the output region. What the host then does with that request is **UNMEASURED**. | READ, `crates/cleat-java/src/main/java/cleat/HostCalls.java:451-476`, `Memory.java:30-36,159-169`; the consequence is DERIVED |

### 2.6 Limits, secrets and audit today

| # | Fact | Label, where |
|---|---|---|
| 40 | **No quota on stored data exists.** `tenantquota` bounds how much a tenant consumes of workflow starts and holds per-tenant duration ceilings in `tenant_settings`; it meters no storage. `ratelimiter` bounds HTTP requests. | READ, `plugins/tenantquota/plugin.go:1-30` |
| 41 | A run that executes without suspending is bounded **per invocation**: 30 s of guest execution by default (`DefaultWasmtimeExecutionTimeout`) and a 5-minute wall-clock ceiling, host calls included (`DefaultWasmWallClockCeiling`, `--wasm-wall-clock-ceiling`). A per-segment duration bound (`--max-workflow-duration`) is **off by default** and a tenant or a run may set a lower one. A run that suspends gets a fresh segment each time. | READ, `engine/wasmtime_options.go:29,34`, `cmd/cleat-worker/config.go:382,645`, `engine/engine.go:685-700` |
| 42 | At `--max-quota-events` (off at 0) a run **continues as new** with its original input; it is not stopped. | READ, `engine/durablecalls.go:191-205` (`atEventCap`, `triggerEventCapContinueAsNew`) |
| 43 | What a run does after an invocation bound fires (fails, or is retried from history so that recorded writes replay and the loop resumes) is not read. | **UNMEASURED**, section 12 |
| 44 | Redaction happens where data **leaves** the system, not where a workflow reads it: a store hands back what it stored and replay acts on that. The comment on `FuncOptions.SecretOnlyFields` says `engine.Redact` "runs on every read of PluginOutput", which `engine/egress_redaction.go:7-15` contradicts; this document uses the latter. | READ, `engine/egress_redaction.go:7-15`, `plugin/plugin.go:777-824` |
| 45 | `SecretOnlyFields` names top-level **input** fields that must be exactly one secret reference; a function declaring it is refused re-invoke. A return value has no equivalent declaration. | READ, `plugin/plugin.go:777-824` |
| 46 | Plugin tables are not sealed; payload sealing through `Environment.Payloads` is opt-in and applies to history columns. Neither storage plugin audits anything. | READ, `plugin/secrets.go`; `grep -rn -i audit plugins/kvstore/*.go plugins/eventstore/*.go` prints only test lines (an exact command is in section 12) |

---

## 3. Decision: what is missing, and the scope

**The first thing established** (section 2.1, rows 1 to 5): at `307cec13` neither storage plugin has a host function, the Python wrapper has no audit method, and twelve plugins register functions. The issue's table is incomplete and the issue's two proposals still stand: (a) a Python `audit_record_event` and a rule that keeps wrappers complete, and (b) workflow-callable `kvstore` and `eventstore`.

**Options.**
1. **Storage only**: register `kvstore` and `eventstore` functions. Smallest, but leaves the wrapper gaps (audit, email, pgvector in some SDKs) to recur with every new function.
2. **Storage plus the completeness rule** (recommended): the storage functions, the Python audit wrapper as the first slice, and a census per SDK that has typed wrappers, starting green against a baseline of today's gaps.
3. **Storage plus `jobqueue`**: `jobqueue` is a dispatcher with claim and lease semantics, not state; a workflow-callable `enqueue` is a different design (delivery, ordering, visibility) and is not argued here.

**Recommendation (row 1): option 2. `jobqueue` comes later**, in its own document, because it is neither a read nor a write of state a workflow can replay, and because the change feed (cleat#4553) owns the cross-run delivery question.

**Test that shows it right or wrong:** the census (section 9) names every registered pair with no wrapper; if the baseline lists pairs this document does not expect, the scope row is wrong.

---

## 4. Decision: the functions, their shapes, and response size

Function names are scoped to their plugin (the registry is per plugin), so `get` in `kvstore` does not collide with `get` in `blobstore` (READ, `plugins/pgvector/host_functions.go:14-15`). All six are registered with `plugin.RegisterTyped`, so `cleat-gen plugin-client` can generate the Go client (rows 31, 4).

### 4.1 The functions

| Plugin | Function | Request fields | Response fields |
|---|---|---|---|
| `kvstore` | `get` | `key` | `found`, `value` (absent when not found or `too_large`), `version`, `too_large`, `size` |
| `kvstore` | `put` | `key`, `value`, `expected_version` (optional) | `written` (true when it wrote), `created`, `version`, `conflict`, `current_version`; an oversize request is an error, not a field |
| `kvstore` | `delete` | `key` | `deleted` (the key existed and is gone), `found` |
| `kvstore` | `list` | `prefix`, `limit`, `after` (cursor) | `entries` (`key`, `version`, `size`; **no value**), `next` |
| `eventstore` | `append` | `stream_id`, `event` | `sequence` |
| `eventstore` | `read` | `stream_id`, `from_sequence`, `limit`, `max_bytes` (optional, never above the cap) | `events` (`sequence`, `event`, `created_at`, or `too_large` and `size`), `next` |

`list` returns **no values**: a page of values can reach 1000 MiB through the HTTP shape (1000 items at `MaxValueSize` 1 MiB; DERIVED from rows 6 and 11), far above the 2 MiB host ceiling, and a workflow that wants a value calls `get`. `list` escapes `%` and `_` in the prefix, because the HTTP route does not (row 11); the escaping is a design point so a workflow's prefix is a prefix.

`eventstore` has no `stream` function. The SSE stream is a long-lived HTTP response polled once a second, and a host call returns one recorded answer; the stream has no meaning for a workflow (row 3). A workflow that wants to wait for the next event polls `read` from a cursor, or uses `await_event`.

### 4.2 How a workflow tells outcomes apart

A function's Go error becomes errCode 1 with its message (row 20), and **there is no typed error code**. A workflow that must tell a conflict from a missing key would parse the message, and a message is not a contract. So:

| Failure | Becomes | Why |
|---|---|---|
| a missing key on `get` | `found: false` | an answer, recorded and replayed as one |
| a version mismatch on `put` | `conflict: true`, `current_version: N` (absent when the key does not exist, in which case `found: false` is returned so a wrapper can tell a missing key from a version mismatch), no write | a workflow's normal control flow, not a failure; the HTTP `409` is the same fact |
| a missing key on `delete` | `deleted: false` | the same |
| a value or page over the cap | `too_large: true`, `size: N`, no value | section 4.3 |
| a missing or unusable tenant, an over-long key, a request over the cap, an invalid input | an **error** | the call is wrong, not the world; retrying it unchanged does not help. **A workflow cannot see that from the class:** every plugin-function error reaches the guest as errCode 1, class `Unavailable` (`engine/plugins.go:613-614,765`, `engine/callerrors.go:83-86`), which every SDK reports as retryable (`cleat/runtime.go:583-589`; Python raises `CleatCallTransientError`). The storage functions accept that class and put the refusal kind in the message prefix (`invalid_input:`, `tenant:`, `too_long:`) so a workflow can branch on it; a workflow that retries on `Retryable()` alone will retry a refused call at new steps |
| a database failure | an **error** | **recorded, not retried.** `invokePlugin` records the failed call with its error before it checks for one and flushes it (`engine/plugins.go:648-663`); the error is packed with `callFailureCode` (`:762-766`) and served from history on replay, because a read or write is not `Idempotent` plus `SameValueOnReplay`. Nothing retries the function and no SDK wrapper does. A workflow that wants a retry makes a **new call at a new step**; a transient database fault is therefore a permanent answer for that step |

**Options.** (a) typed fields as above; (b) every failure an error, with the HTTP status in the message; (c) a mix, errors for conflicts. **Recommendation (row 4): (a).** Cost: the response types carry optional fields, which every wrapper must model, and a workflow that ignores `conflict` loses a write silently, so each wrapper documents it. A conflict returned as an error is a recorded, permanent error for that step, so the workflow must make a new call at a new step to retry, and a caller who does not parse the message cannot tell a conflict from a database fault (both arrive as the retryable `Unavailable` class).

### 4.3 Response and request size (rows 5, 5a, 5b, 5c)

Three quantities exist and the document keeps them apart (rows 35 to 37): the **2 MiB** host ceiling, the **1 MiB** entry-point region, and the **per-SDK first-call buffer**, of which the smallest is Java's fixed **64 KiB**. `MaxValueSize` and `MaxEventSize` are 1 MiB, so a value written through HTTP can exceed every SDK's first-call buffer and Java's permanently. A `get` that returns it fails with errCode 7 on every attempt in Java and on the first call in Go, Rust and TypeScript (DERIVED from rows 35 and 37); that is the defect to name.

**The length that matters is the encoded response, not the stored value** (row 38). So the recommended rule is: the function marshals its response, measures the result against the cap, and only then decides `too_large`. For a page it adds entries while the encoded page stays under the budget. A rule stated on the stored length leaves exactly the defect it is meant to close.

**The request is a second bound.** A function receives a decoded `Req` (row 21); it can measure its own re-encoded request plus the static names, which bounds the decoded payload, not what the guest sent. The Java truncation (row 39) is an SDK defect this document names and does not design around; the Java test below settles the wire case.

| Option | Cost |
|---|---|
| (i) a host-call cap at or below the smallest first-call buffer, with a typed `too_large` (**recommended**) | a value over the cap is unreadable from a workflow (it is still readable over HTTP), so the cap is a product limit the owner sets; one new response field |
| (ii) keep 1 MiB and accept errCode 7 | the named defect: a Java `get` fails forever |
| (iii) a `max_bytes` request field each wrapper fills from its own buffer | per-SDK code, and a recorded answer that depends on which SDK asked |
| (iv) make Java's buffer grow | an SDK change, and Go, Rust and TypeScript still fail the first oversize call |
| (v) lower `MaxValueSize` for HTTP as well | a behaviour change for HTTP clients; not a storage-plugin decision alone |
| (vi) a ranged read (`offset`, `length`) | new API and several calls per value |

**Recommendation: (i)**, decided on the encoded length after `json.Marshal`, for a value and for a page; the cap is the owner's (row 5). `size` is the encoded length the function measured, not a stored length, which differs per dialect (row 10). **Key and stream id (row 5c):** at most 255 UTF-8 bytes, refused before any statement. The 255 counts characters on MySQL and UTF-16 code units on SQL Server, and every code point takes at least as many UTF-8 bytes as either, so 255 bytes fits all three (DERIVED). What an over-long key does on MySQL (an error under strict `sql_mode`, truncation otherwise) and on SQL Server is **UNMEASURED**; the function-level check makes it moot for host calls, and HTTP `PUT /kv/{key}` has no such check (row 9).

**Tests (proposed) and the mutant each turns red.**
- *Known-positive, `MaxValueSize`:* write a value of `MaxValueSize` through HTTP `PUT`, then call `get` from a Java and from a Python workflow. Expect `too_large` with `size`. Mutant: remove the size check; the Java test goes red with errCode 7.
- *Known-positive, encoding:* a value whose stored length is under the cap but which is made of `<` characters (20 KiB of `<` inside one string encodes to about 120 KiB), read from a Java workflow. Expect `too_large`, not errCode 7. Mutant: measure the **stored** length instead of the encoded one; this test goes red with errCode 7 while the `MaxValueSize` test stays green, which is what shows the pair discriminates.
- *Page:* `list` over keys whose values total more than 2 MiB returns no value bytes; `read` stops at the encoded byte budget with a `next` cursor, including a page of `<`-filled events. Mutant: stop on item count only.
- *Request bound:* `put` with an encoded request over the cap is refused by the function. What a Java guest sends for an input over 64 KiB is **UNMEASURED**; a Java workflow calling `put` with a 70 KiB value and asserting the host's error settles it.
- *Key length (row 5c):* a 256-byte key is refused with the same error on all three dialects and writes nothing; a key of 63 four-byte code points plus three ASCII bytes (255 bytes) succeeds on all three. The MySQL tables declare no character set, so they take the database's default, and under a three-byte character set a four-byte code point is refused at any length: the test either pins the character set it expects or is **UNMEASURED** on MySQL until `SHOW CREATE TABLE kv_store` is read on the test database. Mutant: remove the check; the 256-byte case then passes on PostgreSQL and errors differently on the other two.

---

## 5. Decision: replay policy per function

**The heart of it.** Every host call from a workflow is a recorded step, executed at least once (rows 17, 18): the function runs, the worker dies, the event is not recorded, and the step runs again on resume. A plugin call has no write-ahead intent, so the crash window is a **re-execution**, not an ambiguity.

### 5.1 The reads

`get`, `list` and `read` write nothing, so re-running is safe (`Idempotent: true`); but a re-run on replay would hand the workflow a value it never branched on, because the world changes between the run and its replay, so `SameValueOnReplay: false` and a replay serves the recorded answer. That is how `pgvector.search` is registered, for the same reason (row 23). **Recommendation (row 6).** *Test:* register the function, replay a run whose `get` result has since changed, and assert the workflow sees the recorded value. Mutant: set `SameValueOnReplay: true`; the replay then sees the new value and the test goes red.

### 5.2 The writes, and what a re-execution does without protection

| Function | A crash-window re-execution without dedup |
|---|---|
| `put` (unconditional) | the version is bumped twice, the second `updated_at` overwrites the first |
| `put` with `expected_version` | the first execution succeeded (version 3 to 4); the re-run finds version 4 and reports `conflict`, although the write happened |
| `delete` | the second run reports `deleted: false` for a key the first run deleted |
| `append` | a **second event** at the next sequence |

None is safe to re-run, so none is `Idempotent`, and none can be re-invoked on replay (a write issued during a reconstruction of a past execution is a live write; this is why `pgvector.delete` is registered without the flag, row 23).

### 5.3 Options

| Option | What it is | Cost |
|---|---|---|
| (a) at-least-once, documented, a caller-supplied idempotency key | the workflow passes a key; the function dedups on it | every caller must remember; a forgotten key is a silent double write; the key must be unique per step, which the workflow cannot easily derive |
| (b) **a dedup token derived in the plugin from `CallContext`, stored with the first result** | as `record_event` derives its row id from `(tenant, WorkflowID, RunID, Step)` | a dedup table per plugin and per dialect (a new migration in each plugin, three dialects), a retention sweep, and a change to `appendOnce` for `eventstore` |
| (c) refuse the non-idempotent functions from a workflow | the workflow may read, not write | meets the issue's "keep a small piece of durable shared state" with half the answer |

**Recommendation (row 7): (b).** Option (a) alone is rejected (row 8): it leaves the double write the default. A caller-supplied key may be added later as an override, as `record_event` has `EventID`, but never as the only protection.

### 5.4 How option (b) is built, and the properties it needs

- **The token** is derived **by the plugin**, not by the engine, from `CallContext`: a namespaced hash of tenant, function name, `WorkflowID`, `RunID` and `Step`, as `recordEventStepID` does with its own namespace prefix so it cannot collide with another key source (READ, row 22). `RunID` equals the workflow id today (row 19), so the token is effectively `(tenant, workflow, step)`.
- **Why it is stable across a crash and an operator action:** `Step` is `guestStepAt(step)`, which does not count operator audit rows (row 19, cleat#4535), so an operator who inserts an audit row before the re-executed write does not shift the step and the token still matches.
- **The table**, one per plugin (each plugin owns its tables and migrations): `(tenant_id, token)` primary key, the first result as JSON, `created_at`. The result (`version` for `put`, `sequence` for `append`) is not known when the token is inserted first, so the row is inserted with a null result and **updated after the write, in the same transaction**; a racer can only read the token after that commit, so it never reads an empty result. A column would not do: a column on `kv_store` keeps only the last writer, and a column on the events table covers `append` but not `put` or `delete`. It carries a `tenant_id`, so the tenant-scope declaration guard applies (section 11).
- **Atomicity is the property that makes it work.** The token lookup, the write and the token insert commit in **one** transaction (`PluginDB.Begin`, READ at `plugin/plugin.go:142`, used by `eventstore` append and by auditlog). If they commit separately, a crash between them leaves the write done and the token missing, and the re-run writes again.
- **Order: the token insert comes first, for every write.** `put` (conditional or not), `delete` and `append` all insert the token, then write, in one transaction, and a **non-writing outcome** (a `conflict`, `deleted: false`) rolls the whole transaction back, token included, which keeps row 7c. Without that order a duplicate can reach a false conflict: both executions miss the token; A updates the row (version 3 to 4), inserts its token and commits; B's `UPDATE ... WHERE version = 3` was blocked on A's row lock, re-evaluates, matches no row and answers `conflict` (`deleted: false` for `delete`) having written nothing, so it never inserts a token and never meets A's. If B's answer is the one recorded, the workflow sees a conflict for a write that happened. With the token first, B blocks on A's token key, then fails on it and returns A's stored result. (The alternative, re-reading the token after every non-writing outcome, also works and costs a statement on the conflict path.)
- **The concurrent duplicate.** Two executions of one step can race (a worker thought dead is still running, a retry beside the original). Both miss the token; the second's token insert fails on the primary key. It must classify that error as a duplicate key **per dialect** (PostgreSQL 23505, MySQL 1062, SQL Server 2627 and 2601), roll back its whole transaction (the write included), read the stored result in a fresh statement and return it. No exported classifier exists in `plugin/`; per-plugin ones exist (`plugins/ratelimiter/middleware.go:298`, `plugins/tenantquota/middleware.go:280`) and the engine's are not importable by a plugin (`engine/mysql_store.go:24`, `engine/mssql_errors.go:101`). **Recommend a private per-plugin copy of the dialect switch that matches 2601 as well as 2627.** A classifier is only a fix if the token-insert path calls it, so the test below must reach it; a function that is present, tested and called by nothing answers "does this handle X?" with yes.
- **Why a stored first result and not just a flag:** the re-execution returns the first answer unchanged (`version: 4`), so the workflow sees one consistent history.

### 5.5 What a non-writing or failed result does (row 7c)

A write that did not write (a `conflict`, a `delete` of a missing key, a refused oversize request, any error) has no side effect to protect. **Recommendation: store a token only when the call wrote.** After a crash the first answer was never recorded, so a re-execution may answer differently from the lost first run without contradicting anything a workflow saw; an outcome that was recorded is never re-run, because the recorded answer is served. The alternative, storing every outcome, freezes a `conflict` for the life of the token, writes a row for a call that changed nothing, and gains nothing a workflow can observe. The cost of the recommendation is the case a reader will ask about: a `put` that conflicts, crashes, and re-runs may *succeed* on the second run. That is correct, and the document says so.

### 5.6 The `eventstore.append` change is not free

Under the token-first order the token row is inserted with no result and updated with the `sequence` after the insert, in the same transaction (section 5.4).

Row 7 is true for `kvstore` with a new statement in a transaction the function can open. **It is not implementable for `eventstore.append` against the code as it stands**, and slice S4 must price it:

1. **`appendOnce` owns its transaction.** It calls `p.db.Begin(ctx)` and commits before returning (row 13). A host function cannot add the token insert to a transaction it never sees. The slice needs either `appendOnce` taking a dedup step to run inside its transaction, or an append-with-token variant that shares the head-lock and insert code.
2. **A token collision looks like a stale sequence to the existing code.** `isPKConflict` matches any duplicate-key text (row 14), and `appendOnce` answers it by resyncing the stream head and inserting the event again at `MAX+1`. If the token insert's error reached that check, the path would write a **second event** at a new sequence instead of rolling back. The token insert therefore runs **before** the head upsert and the event insert, its error is wrapped in a sentinel, and the sentinel is checked with `errors.Is` before any text match.
3. **The HTTP-level retry loop would swallow it.** `isRetryableAppendError` returns true for every duplicate-key error, and `handleAppend` retries up to `maxAppendAttempts = 32` before a 500 (rows 13, 14). The host-function path does not use that loop for a token collision: it returns the stored result. It may reuse the loop for a deadlock or serialisation failure, which carry no information about who should win.

Ordering the token insert first also takes the cheap failure first: a duplicate never locks `event_stream_head`.

### 5.7 Empty `RunID`, workflow-id reuse and continue-as-new (rows 7a, 7b)

- **Empty `RunID` (row 7a):** no dedup, as `record_event` does, because a harness or an embedder that builds `CallContext` leaves it empty. The wrapper's documentation says so; a test pins it.
- **Retry and re-replay (row 7b):** `RetryWorkflow` (`engine/admin_ops.go:214`) and `ReReplay` (`:116`) both resume from the existing history, so a recorded step is served and only an unrecorded one re-runs, which is the case to dedup (READ).
- **Continue-as-new:** the successor is a new instance row with a **fresh id**, with the predecessor recorded in `continued_from` (READ, `engine/continue_as_new_chain_test.go:53`). DERIVED: its `RunID` differs, so it cannot hit its predecessor's token, and its `Step` restarting is harmless.
- **Workflow-id reuse** (a client-supplied id, a deleted row): **UNMEASURED**; `grep -rn` for where `workflow_instances.id` is generated and whether a deleted id can be re-admitted settles it. If an id can be reused, a new run of the old id would hit an old token until the token's retention expires; that is why row 8a's retention matters.
- **Is there a reset-to-step?** `grep -rniE 'reset|rewind' engine/admin_ops.go cmd/cleatctl/*.go` found no reset-to-step; its only hits are the status reset in `engine/admin_ops.go:112,134` ("resets a workflow to 'ready' state") and `changefeed reset-epoch`, neither of which rewinds a step (READ at planning, to be re-run).

### 5.8 Tests (proposed), each with its mutant

Model them on the crash drivers: `engine/fault_injector.go` (`FaultWorkerCrash`) and the process-kill tests in `tests/crash/` (`TestCrashWithIdempotencyKeysDoesNotDuplicate`, `tests/crash/crash_test.go:197`, drives a kill between a call and its record for a `cleat_call`). **How a fault is placed between a plugin function's commit and the history record is UNMEASURED**; section 12 gives the question.

1. **Crash after the transaction commits, before the history record.** The re-run returns the stored result: one version bump, no false conflict, one event. Mutant: skip the token lookup; every case in the test goes red.
2. **Fault inside the transaction, between the token insert and the write.** Nothing commits, and the re-run writes once. Mutant: split the transaction (commit the token insert, then write in a second transaction); a crash between the two leaves a token with no write, and the re-run returns a stored result for a write that never happened, so this test goes red while test 1 stays green.
3. **Empty `RunID`:** no dedup, pinned. Mutant: dedup on an empty `RunID`; two distinct harness calls collapse into one and the test goes red.
4. **Concurrent duplicate:** run it for an unconditional `put`, for a `put` with `expected_version`, and for a `delete`, each as N executions of one step (the same `CallContext`) racing on one write, **over several rounds** (for example six rounds of eight): expect one write and N identical results on each dialect, the racers' returned `version` (or `sequence`) equal to the writer's. The window is milliseconds wide: a measured race of the same shape was caught by one round of eight about 40% of the time and by six rounds ten times in ten (measured on the engine's idempotency-key race, cleat#1755), so the rounds are the argument, not padding. Mutant: return the duplicate-key error as a plain failure; the test goes red with an error result. A second mutant removes 2601 from the SQL Server classifier. A third moves the token insert **after** the write: the conditional `put` and the `delete` then answer a false `conflict` or `deleted: false` for one of the racers, which the unconditional `put` alone would not show.
5. **Operator audit row:** record a step, insert an operator audit row before it, re-execute the write: it still hits the stored token. Mutant: use the recorded step instead of `guestStepAt`; the test goes red with a second write.
6. **`append` token collision:** a duplicate token returns the stored sequence and writes **no** second event, and `event_stream_head` does not advance. Mutant: let the collision reach `isPKConflict`; the test goes red with two events.

---

## 6. Decision: tenant isolation and the dialect rule

**What the database does, and what it does not** (rows 24 to 30). On PostgreSQL and SQL Server the workflow's tenant reaches the plugin through the bridge and row-level security applies when the tenant is a UUID. On MySQL there is no such transaction; isolation rests on the `tenant_id` in every statement. **MySQL is single-tenant only (`tiers.yaml` D1, row 29)**, so the rows below describe a statement-level guard against a configuration D1 forbids, not tenant isolation on MySQL. A tenant that is empty or not a UUID reaches a function with no `tenantctx` (row 26); on PostgreSQL and SQL Server the policy then refuses the statement, and on MySQL nothing does.

**The question (row 9): where does a storage function refuse a call whose tenant is missing or unparseable, per dialect?**

| Option | Where | Cost |
|---|---|---|
| (1) inline in each function | the function, before any statement | no new API; thirteen plugins already write it this way (below), so the wording drifts |
| (2) **a private helper per storage plugin** (recommended) | one function in each of `kvstore` and `eventstore`, called first by every host function | two small copies, no public API, one place per plugin to test |
| (3) a new public helper in `plugin/` | `plugin/`, every plugin | public API, which could later replace the inline sites, but that is a separate change |
| (4) refuse at the engine | `tenantScopedContext` or `beginTenantTx` | **out of scope**: this document does not propose a change to either (below) |

**Recommendation (row 9): (2).** The helper reads `CallContext.TenantID` and parses it as a UUID, and returns an error naming the plugin before any statement runs, on **every** dialect. `auditlog` does exactly this (`no tenant context`, `tenant %q is not a UUID`); the census of inline refusals is the command `grep -rn 'no tenant context\|is not a UUID' plugins --include='*.go' | grep -v _test`, which printed 26 lines across 13 plugin directories on 2026-12-03 (a count of a growing population, so the document gives the command and not a figure for later use; the per-file counts sum to the line count). Because the session's tenant feeds both `CallContext.TenantID` and `tenantctx`, a tenant the helper accepts is one `tenantScopedContext` also accepted, so the policy's tenant and the statement's `tenant_id` agree (DERIVED from rows 24 and 26).

**What backs it per dialect.**

| Dialect | Refusal in the function | Backing |
|---|---|---|
| PostgreSQL | yes | the row-level policy installed from `TenantScoped` (READ, `plugin/migration.go:780-806`), as a second layer |
| SQL Server | yes | a security policy over the session context (READ, `plugin/migration.go:784-785,954-974`), as a second layer **on a freshly migrated database**: the comment at `plugins/kvstore/migrations.go:66` ("On MySQL and SQL Server this version is recorded and does nothing") has been stale since #1629 made declaration-only migrations apply on SQL Server, and a database that recorded kvstore v2 before #1629 never re-runs it, so it may carry no policy on `kv_store` (UNMEASURED; section 12) |
| MySQL | yes | **nothing beyond the statements' own `tenant_id`**; the function's refusal and the `WHERE tenant_id` are a cheap statement-level guard in a deployment that D1 limits to one tenant. This is not a claim of MySQL multi-tenant support |

**Nothing here proposes or specifies a change to `tenantScopedContext`, `beginTenantTx` or MySQL isolation.** The storage function's own refusal is the only mitigation this document designs; the maintainers decide on the rest.

**Tests (proposed).**
- *No usable tenant:* a call with no tenant, and one with a non-UUID tenant, is refused and **writes nothing** (count rows before and after), on each dialect. Mutant: remove the helper call; on PostgreSQL and SQL Server the policy then refuses it instead (so the test must assert the **function's** error text, or it passes for the wrong reason), and on MySQL the call is not refused and the test goes red on the missing refusal (assert that nothing is written and the function's error text, not a specific row: how an empty tenant would become a UUID there depends on the helper-less code).
- *Cross-tenant known-positive:* extend the existing end-to-end tests rather than start a second kind: `TestAPluginStatementIsScopedToTheWorkflowsTenant` (`engine/a_plugin_statement_is_scoped_to_the_workflows_tenant_test.go:38`, cleat#1278, the whole chain through a non-RLS-bypassing role) and `TestKVStoreRowsAreScopedByAPolicyNotOnlyByTheQuery` (`plugins/kvstore/kv_store_has_a_policy_behind_its_predicate_test.go`, cleat#1277). New is the host-function entry and the `eventstore` side. Seed a row of **another** tenant, then `get`, `put`, `delete`, `list` and `append` as the tenant under test, and assert the other tenant's row is neither read nor changed. Seed the row the policy must **exclude**, never one it would admit; and the tables must be non-empty, because a policy's `USING` clause is never evaluated over zero rows and a read then succeeds whatever the policy is. On MySQL it is a statement-level guard (D1 forbids a second tenant in a real deployment; the test seeds the second tenant's row directly). Mutant on MySQL: remove `tenant_id` from one statement.
- *Skip ledger:* a test written for one dialect needs a ledger fragment in `scripts/skip-ledger.d/` (one file per declaration), and the test is run once per dialect with only that dialect's DSN set.

---

## 7. Decision: limits and lifetime

Rows 5, 5b, 5c, 8a, 11, 12 and 13 are the owner's. Each is given with its options and a starting recommendation; the numbers are the owner's.

| Limit | Today (READ) | Options | Recommendation |
|---|---|---|---|
| key and stream-id length (5c) | none in the function; the columns differ per dialect (row 9) | (a) none, (b) 255 UTF-8 bytes in the function | (b), so one call means one thing on three dialects |
| value and event size (5, 5a) | 1 MiB for HTTP; the host ceiling is 2 MiB (rows 35, 37) | section 4.3, options (i) to (vi) | (i): a cap at or below 64 KiB with `too_large` |
| page size (5b) | 50 or 100 default, 1000 maximum over HTTP | (a) copy HTTP, (b) 100 items and a byte budget | (b); a page stops at the first of the two limits and returns a cursor |
| quota per tenant (11) | none for storage; `tenantquota` meters workflow starts only (row 40) | (a) none, (b) a key-count and byte quota checked on `put` and `append` | (b), values set by the owner; it bounds growth |
| expiry and retention (12) | `kvstore` none; `eventstore` 30 days, a global hourly sweep across tenants (row 12) | (a) none for `kvstore`, `eventstore` unchanged; (b) a per-key `expires_at` | (a) in v1: `kvstore` has no expiry column, so (b) is a migration per dialect and a sweep the first slice should not carry |
| dedup-row retention (8a) | not applicable yet | (a) sweep in each plugin's background job; (b) a lazy sweep on write | (a); the period is longer than a run can stay resumable, the owner sets the days |
| write rate (13) | none | see below | see below |

**The `eventstore` sweep is global.** `deleteEventsOlderThan` carries no tenant (row 30) and runs under `AcrossAllTenants`; a per-tenant retention would need a different statement and the cross-tenant bypass is exactly what the sweep needs. The document says so rather than hiding it, and does not propose changing the bypass. `event_stream_head` is never deleted, so a stream's head row outlives its events.

**Dedup retention, priced.** `eventstore` adds one statement to its existing `Run` (`plugins/eventstore/background.go:21`). `kvstore` has **no background job today** (row 12), so its sweep is a new `background.go` implementing `plugin.HasBackground` (`plugin/plugin.go:690-693`) with an `AcrossAllTenants` scope like `eventstore`'s and a cross-tenant sweep test of the kind `kvstore`'s own sweep-scope test already models. The alternative, a lazy sweep on write, adds no file and leaves an idle tenant's table unbounded.

**How a workflow that loops on `put` is stopped (row 13)** is a question, not an assumption. What is READ:

- A run that executes without suspending is interrupted per invocation: 30 s of guest execution by default and a 5-minute wall-clock ceiling, host calls included (row 41). A tight `put` loop never suspends, so those bounds reach it by default.
- What becomes of the run after the interrupt is **UNMEASURED** (row 43). If the run **fails**, the loop is stopped. If the invocation is retried from history, the recorded puts replay and the loop resumes where it stopped, so the loop continues. `grep -rn 'WasmWallClockCeiling\|ErrWasmTimeout' engine --include='*.go'` and a test that runs a looping workflow past the bound settle it.
- A loop that suspends between writes (a durable sleep, a signal wait) gets a fresh segment each time, so the per-invocation bounds never accumulate. A per-segment duration bound is off by default (row 41).
- At `--max-quota-events` the run **continues as new** with its original input rather than stopping (row 42), so a loop goes on across successive runs.
- A quota bounds growth. It does not bound a loop that rewrites one key.

**Nothing bounds the write rate of a looping workflow** (READ: no call count in `CallContext`, row 19; no storage-side rate). Options: (a) no limit in v1, with that residual stated in the document and the wrappers' documentation; (b) **a per-tenant write rate on the storage functions** (the owner sets it; a token bucket like `ratelimiter`'s, in the plugin's own table, three dialects); (c) a per-run call limit, which needs engine state a plugin cannot see.

**Recommendation (row 13): (b) as the owner's choice; (a) is acceptable only with the residual written down.** *Test for (b):* a workflow looping on `put` to one key is refused after the rate. Mutant: disable the check; the loop's write count then exceeds the rate and the test goes red.

---

## 8. Decision: sealed payloads, history and audit

**What a host call records.** The input and the output of every plugin call are recorded in the run's history, so a value written through `put` or `append` lands there **twice** (as input and, for `get` and `read`, as output), and in the storage table once. A secret stored as a value ends up in all of them.

**The contrast to state.** When payload encryption is configured, plugin input and output in the history are sealed (READ, `engine/mysql_events.go:630-634` decrypts `PluginInput` and `PluginOutput`; the encrypting side and the other two dialects' equivalents were not read, **UNMEASURED**), while `kv_store` and the `eventstore` tables are **plaintext** (row 46). So a sealed deployment gains a plaintext copy of data its history keeps sealed.

**What redaction does and does not do.** Redaction happens where data leaves the system (row 44, `engine/egress_redaction.go:7-15`): the history and event APIs, the stream, logs and the terminal mask a field whose name contains a secret-like word, while a store hands back what it stored. So a replayed `get` returns the value unredacted to the workflow, and a stored field with a name like `token` or `password` is masked in the history API while it sits raw in the table. The field list that `Redact` matches was not re-read here (**UNMEASURED**; `grep -n 'token\|password' engine/redact.go`). The comment on `FuncOptions.SecretOnlyFields` says redaction "runs on every read of PluginOutput", which `egress_redaction.go` contradicts; this document follows the latter.

**`SecretOnlyFields` does not apply** (row 45): it covers top-level input fields that must be exactly one `${secret:NAME}` reference, it forbids re-invoke, and a return value has no equivalent. A `put` of a secret has no mechanism to keep the value out of history.

**What is audited.** Neither storage plugin audits anything (row 46). The audit-log plugin's middleware records each HTTP request (method, path, status, subject, no body) when it is installed; whether it wraps plugin routes is **INFERRED** from `plugins/auditlog/middleware.go:47-95` and not run, and **a host call does not pass through HTTP**, so no host-call equivalent exists.

| Option | Cost |
|---|---|
| (a) document it, no audit row in v1 (**recommended**, row 14) | the history is the trail; a value is in history; no new write on each call |
| (b) a `record_event` row per write | a second write per call, a second dedup, and it records the key but not the value; couples storage to the audit chain |
| (c) seal the stored value with `Environment.Payloads` (row 14a) | a per-plugin change, and a migration only if the column type must change; and a sealed value cannot be filtered or listed by content |

**Recommendation: (a) for v1, with the contrast stated in the document and in each wrapper's documentation** (a wrapper's docstring says "the value is stored in plaintext and recorded in the run's history"). (c) is a later per-plugin slice if the owner wants it.

*Test:* a `put` of a value carrying a field named `password` is recorded in history; the history API masks it and the table holds it raw (a known-positive for the contrast). Mutant: none, it is a documented residual and the test pins the behaviour so a change is noticed.

---

## 9. Decision: SDK surface

### 9.1 What exists, per SDK

| SDK | File | Generated or hand-written | What makes a new registered function appear | Generation possible today |
|---|---|---|---|---|
| Go | `cleat/pluginclients/` (three clients) | **generated** by `cleat-gen plugin-client` from `plugin.RegisterTyped` | a regeneration; `scripts/check-generated-plugin-clients.sh` fails when a listed client is stale | **yes**, for `RegisterTyped` only; a plain `scope.Register` is invisible to it, and a plugin not in the script's `CLIENTS` array is not checked |
| Python | `python-sdk/cleat_sdk/plugins.py:335` | hand-written | someone writing a method | no generator exists |
| Rust | `crates/cleat-sdk/src/plugins.rs` | hand-written | someone writing a method | no generator exists |
| Java | `crates/cleat-java/src/main/java/cleat/Plugins.java` | hand-written | someone writing a class and a method | no generator exists |
| TypeScript | `packages/cleat-ts/groups/plugins.ts:55-61` | generic `pluginCall<T>` only | nothing: there is no per-function wrapper to miss | not applicable until a typed layer exists |
| C# | `packages/cleat-csharp/src/Bindings/HostCalls.H.cs:33-42` | generic `PluginCall` only | nothing | not applicable until a typed layer exists |

`wasm/generator.go` emits the generic `plugin_call` import only (row 34); it has nothing to do with wrappers and no slice here touches it, because no slice needs a new import.

### 9.2 The options

| Option | What it is | Cost |
|---|---|---|
| (A) **generate** the wrappers from the registrations (the issue's proposal) | extend `cleat-gen` (or add a manifest `cleat-gen` emits) so Python, Rust and Java wrappers come from `RegisterTyped` call sites | a type-to-type mapping per language (a Go struct to a Python dataclass, a Rust struct, a Java nested class with `fromJson`), a template and a drift check per language, and **every function must move to `RegisterTyped` first**: nine of the twelve registering plugins use a plain `scope.Register` and are invisible to the generator (row 4); a hand-maintained manifest is the alternative the generator's own header rules out after one drifted |
| (B) **a census per SDK** (recommended) | a test that fails when a registered `(plugin, function)` pair has no wrapper, against a shrink-only baseline | no new language mapping; wrappers stay hand-written; the census guarantees **presence**, not shape |
| (C) neither | wrappers as today | the gap in row 5 recurs with each new function |

**Option (A) is priced and deferred**, not rejected: a generated Python client is the natural next step once the three hand-written SDKs share a manifest, and the census is what tells the maintainers when that is worth building. (A) also depends on moving nine registrations to `RegisterTyped`, which changes each plugin's input strictness (a typed `Req` refuses an unknown field, row 21); that is a separate and larger change.

### 9.3 What the census counts, per SDK, and how it starts green

- **Python, Rust, Java:** the set of registered `(plugin, Name)` pairs minus the pairs the wrapper calls. The test fails on a missing pair that is **not** in a per-SDK baseline file, and fails when a listed pair gains a wrapper, so the baseline cannot rot. It starts green on today's tree because the baseline holds today's gaps; slice S1 removes the audit pair from the Python baseline.
- **Where it runs, because it reads two languages.** One side reads Go source and the other reads a Python, Rust or Java file. **The recommended mechanism is to extend the existing cleat#3789 Go test** (row 32), which already builds the registry at run time and reads two non-Go files from `cmd/cleat-worker`, so "a Go test cannot read a non-Go file" is not a reason against it; what it lacks is Rust and the inverse direction. S1 adds a Rust reader and a registered-has-a-wrapper pass, reusing its extractor, controls and grant. A script under `scripts/` wired into Lint is the fallback only if the structural Go read below cannot be had inside a test. The Go side is read **structurally** (load the plugin packages with type information, as `cleat-gen` does, and read the `FuncOptions{Name: ...}` of each `Register` and `RegisterTyped` call), **not** by grepping `Name:`: that also matches struct fields and comments (`plugins/llm/host_functions.go:346` and `:355` carry a `Name:` that is not a registration), and a comment can quote a name. The SDK side is read by method name against a stated naming rule per language. S1 therefore trips the cleat#3789 test (section 11).
- **Go:** the census counts only `RegisterTyped` registrations against the clients in `CLIENTS`; plugins not in the array go in the baseline.
- **TypeScript and C#:** no census until a slice adds typed wrappers; the document says so rather than claiming coverage.
- **Why a list of pairs and not a count.** `scripts/sdk-host-call-coverage-baseline.json` (read by `scripts/sdk-host-call-coverage.py`) covers host-call **imports** per SDK and stores counts; a count cannot say which pair went missing and a swap hides. The model for the shrink-only list is `scripts/plan-references-baseline.txt` (a list, no `--update` flag, fails when a listed entry starts resolving).

### 9.4 The smallest slice (row 16)

`Plugins.audit_record_event(event_type, details, event_id=None)` in Python. It calls the existing `record_event` with its **present input** (`event_type`, `details`, `event_id`; READ, `plugins/auditlog/host_functions.go`, `RecordEventInput`), so **it does not depend on the audit design's `actor` decision**. It touches only `python-sdk/cleat_sdk/plugins.py` and adds the census and its baseline.

### 9.5 Tests (proposed)

- **Known-positive:** register a scratch function in a test fixture; the census names it.
- **Mutant:** delete one wrapper method that is not in the baseline; the census goes red naming that pair.
- **Stale-entry check:** add a wrapper for a listed pair; the census asks for the baseline line to be deleted. Mutant: remove the stale-entry check; the test goes red because the grant that covers nothing is no longer reported.

---

## 10. What other durable-execution systems offer

Every claim below was **READ** on the vendor's own public documentation page on **2026-12-03**, with its URL, and quoted briefly. A claim not found on those pages is **UNVERIFIED** and is not used in any argument. No account, login or private data was used, and nothing from cleat was sent. The vendors' words, not cleat's own notes, are the source.

### 10.1 Temporal (docs.temporal.io)

| Claim | URL | Quote |
|---|---|---|
| Workflow state is recovered by replaying a durable event log. | https://docs.temporal.io/encyclopedia/event-history.md | "a complete and durable log of everything that has happened in the lifecycle of a Workflow Execution" |
| Replay checks regenerated commands against the history. | https://docs.temporal.io/workflow-execution | "During a Replay the Commands that are generated are checked against an existing Event History." |
| Workflow-local state is private to one execution. | https://docs.temporal.io/workflow-execution | "Each Temporal Workflow Execution has exclusive access to its local state." |
| History has hard limits. | https://docs.temporal.io/workflow-execution/limits.md | "limited to 51,200 Events or 50 MB" |
| Queries read, Signals and Updates write; Queries add nothing to history. | https://docs.temporal.io/encyclopedia/workflow-message-passing.md | "Signals are asynchronous write requests."; "Queries are efficient–they never add entries to the Workflow Event History" |
| Search Attributes are metadata in the visibility store, unencrypted, and lag the workflow. | https://docs.temporal.io/search-attribute.md | "Each Search Attribute is a key-value pair metadata object included in a Workflow Execution's Visibility information."; "Search Attributes are not encrypted in the system." |
| Activities are at-least-once; idempotency is the called service's job. | https://docs.temporal.io/activity-definition | "Because Activities may be retried, these functions may be executed more than once."; "use a combination of the Workflow Run ID and the Activity ID as an idempotency key" |
| A Side Effect's result is recorded, and a failed one may run more than once. | https://docs.temporal.io/workflow-execution/event.md | "A Side Effect does not re-execute upon replay, but instead returns the recorded result." |
| The Namespace is the unit of isolation, and is still multi-tenant. | https://docs.temporal.io/namespaces.md | "A Namespace is a unit of isolation within the Temporal Platform"; "A single Namespace is still multi-tenant." |
| **Workflow Streams** exist: a durable event channel hosted inside a Workflow, in **Public Preview** (page last updated 2026-10-06). | https://docs.temporal.io/workflow-streams.md | "A Workflow Stream is a durable event channel hosted inside a Workflow."; "The stream lives inside a Workflow, not on a separate broker." |
| One stream per workflow, replay-safe, carried across Continue-As-New. | same | "A Workflow can have at most one stream."; "it is replay-safe and is carried across Continue-As-New via Workflow Stream state" |
| Publishing is deduplicated by `(publisher_id, sequence)`, with a window. | same | "Each `(publisher_id, sequence)` batch lands in the log at most once"; the dedup state is retained for 15 minutes by default |
| Loss and reprocessing are named windows. | same | "Events still in a publisher's in-memory buffer are lost if the process crashes before they ship." |
| Scale and a limit. | same | "modest fan-out: tens of publishers and subscribers per Workflow"; "Subscribing from inside the Workflow that hosts the stream isn't supported." |

**UNVERIFIED for Temporal:** a Memo page (none found in the pages and `llms.txt` fetched); an explicit delivery guarantee for Signals (not found on the message-passing or streams pages); a workflow-callable general key-value store (none found; Queries over workflow state and Search Attributes are the nearest things and none is described as one); Task Queues are for dispatching work to workers and not described as a user message queue.

### 10.2 DBOS (docs.dbos.dev)

| Claim | URL | Quote |
|---|---|---|
| Events are key-value pairs attached to a workflow (`set_event`, `get_event`). | https://docs.dbos.dev/python/tutorials/workflow-communication.md | "Workflows can publish events, which are key-value pairs associated with the workflow." |
| A `get_event` inside a workflow is persisted, so a replay sees the same value. | same | "if `get_event` is called in a workflow, the retrieved value is persisted ... even if the event is later updated" |
| `send` and `recv` queue messages per topic; delivery from a workflow is exactly once, from outside it needs an idempotency key. | same | "If you're sending a message from a workflow, DBOS guarantees exactly-once delivery."; "you can pass an `idempotency_key` to `DBOS.send` to guarantee exactly-once delivery" |
| Streams are append-only; a write from a workflow is exactly once, from a step at least once. | same | "DBOS streams are immutable and append-only."; "Writes to a stream from a workflow happen exactly-once."; "Writes to a stream from a step happen at-least-once" |
| Step retries are visible to stream readers. | same | "Readers will see all values written to the stream from all tries of the step" |
| Steps are at-least-once but are not re-executed after completing. | https://docs.dbos.dev/python/tutorials/workflow-tutorial.md | "[Steps] are tried _at least once_ but are never re-executed after they complete." |
| A datasource transaction runs exactly once even when the workflow is retried. | https://docs.dbos.dev/python/tutorials/transaction-tutorial.md | "ensuring that each database operation inside a workflow runs exactly once even if the workflow is interrupted and retried" |
| A workflow id behaves as an idempotency key. | https://docs.dbos.dev/python/tutorials/workflow-tutorial.md | "if a workflow is called multiple times with the same ID, it executes only once" |
| Applications sharing one system database are isolated in execution, not in addressing. | https://docs.dbos.dev/explanations/sharing-a-system-database.md | "Applications sharing a system database are isolated from one another by default"; "Workflow IDs are also unique across the entire system database ... sending messages or reading events and streams work across applications" |
| Queues carry a deduplication id. | https://docs.dbos.dev/python/tutorials/queue-tutorial.md | "only one workflow with a specific deduplication ID can be enqueued in the specified queue" |

**UNVERIFIED for DBOS:** a per-tenant isolation statement inside one application (searched the queue, sharing, sharding, architecture, FAQ and authentication pages; the isolation unit found is the application); a page named multi-tenancy; a general key-value store beyond per-workflow events.

### 10.3 What the comparison does and does not show for the decision

- **It shows** that both vendors expose durable state to a running workflow **scoped to a workflow**: Temporal's Workflow Stream and DBOS's events, messages and streams. Neither documents a general, **cross-workflow, tenant-scoped** key-value store of the kind `kvstore` is. `kvstore` and `eventstore` are therefore not a copy of a vendor feature; the nearest analogue is DBOS's `set_event` and Temporal's stream, each attached to one workflow.
- **It shows** the shape of the guarantee both vendors give and this document recommends: a write made from the workflow's own deterministic path is exactly once (DBOS: "Writes to a stream from a workflow happen exactly-once"), while a write made from work that can be retried is at least once and the user must dedupe (DBOS and Temporal both say so about steps and activities). That is the crash window in section 5; cleat's host call is the second kind, which is why the dedup token in section 5 is needed.
- **It shows** that both vendors state windows and limits openly (Temporal's 15-minute dedup state and its history limits, the loss window for an unshipped event), which argues for stating cleat's retention (row 8a) and cap (row 5) in the wrapper documentation.
- **It does not show** that cleat must add these functions, or how to scope them to a tenant: neither vendor's isolation is described in tenant terms in the pages read. A competitor having a feature is not a reason by itself. **Recommendation (row 17):** the comparison decides nothing; it is prior art, and the argument for the functions is the issue's (a workflow cannot keep a small piece of durable shared state without an external service) and the maintainers' decision that they are to be callable in 0.7.0.
- **It does not show** behaviour: nothing here was tested against either product.

---

## 11. Slicing into pull requests

Smallest first, each reversible. A slice is reversible if it adds files and registrations only, or if its migration is additive (a new table, no change to an existing one). **No slice starts before this document has merged and a maintainer has answered section 1.**

| Slice | Content | Files | Guards it trips | Depends on | Serial conflicts | Needs answered |
|---|---|---|---|---|---|---|
| S1 | The Python `audit_record_event` and the wrapper census for Python, Rust and Java with their baselines | `python-sdk/cleat_sdk/plugins.py`, the wrapper census (an extension of the cleat#3789 test) and its baseline files | the census it adds; the cleat#3789 wrapper test; the Python SDK's own tests | nothing | `python-sdk/cleat_sdk/plugins.py` is also touched by the attested-actor design's Python accessor (cleat#4514, slice S2): the two edit different methods in one file, so land them serially. `plugins/auditlog/` is untouched (the audit-split work owns it) | 15, 16 |
| S2 | The tenant helper and the `kvstore` reads (`get`, `list`) | `plugins/kvstore/host_functions.go` (new), `plugins/kvstore/plugin.go` | no step-spec guard: one step kind (`EventTypePluginCall`) covers every plugin call, so a new function has no per-function step spec (row 16), and what applies is that a registered function is replayed as recorded; the skip ledger for any dialect-gated test; `check-generated-plugin-clients.sh` if a client is generated | S1 (census baseline lists the new pairs) | none open | 2, 4, 5, 5a, 5b, 5c, 6, 9, 10 |
| S3 | The `kvstore` dedup table (three dialects) and the `kvstore` writes (`put`, `delete`), and the `kvstore` background sweep | `plugins/kvstore/migrations.go`, `plugins/kvstore/queries.go`, `plugins/kvstore/host_functions.go`, `plugins/kvstore/background.go` (new) | `engine/every_tenant_id_plugin_table_declares_its_scope_test.go` (the new table has a `tenant_id`), `engine/every_registered_plugin_table_matches_the_live_schema_test.go`, `plugin/no_two_plugins_declare_the_same_table_test.go` (a unique table name), the skip ledger | S2 | none open | 7, 7a, 7b, 7c, 8, 8a, 11, 13 |
| S4 | `eventstore` `read`, then `append` with its dedup table (three dialects), the `appendOnce` change and the sweep statement | `plugins/eventstore/host_functions.go` (new), `plugins/eventstore/routes.go` (`appendOnce`), `plugins/eventstore/migrations.go`, `plugins/eventstore/queries.go`, `plugins/eventstore/background.go` | the same table guards; the skip ledger; `eventstore`'s own concurrency tests (the append path changes) | S2's helper pattern; S3's dedup design | none open | 3, 7, 7c, 8a, 12 |
| S5 | The wrappers for the other SDKs and their censuses | `crates/cleat-sdk/src/plugins.rs`, `crates/cleat-java/src/main/java/cleat/Plugins.java`, the TypeScript and C# typed layers if asked | the census; each SDK's own tests; for TypeScript and C# the cross-language guards | S2 to S4 (the pairs exist) | `packages/cleat-ts/groups/plugins.ts` has no other open edit | 15 |
| S6 | Documentation | the plugin and wrapper docs, `ABI.md` **only if** a slice adds an import (none does) | `scripts/check-doc-consistency.sh` | S2 to S5 | none | none |

**What the plugin-table guards read** is each guard's header, not just its name: the first two are the guards for a table with a `tenant_id` column (row-level scope declaration, and the live-schema check, PostgreSQL only); which guard checks a plugin migration's **version** number is **UNMEASURED** (the repository's migration-number scripts read the core SQL files, not a plugin's Go `Migration` values; `ls scripts/ | grep -i migrat` and each script's header settle it). **ABI.md is untouched**: row 15.

**`wasm/generator.go` is untouched by every slice** (row 34), so it does not conflict with the work on cleat#4539, which edits it.

**`jobqueue` comes later**, in its own document: it is a dispatcher with claim and lease semantics, so a workflow-callable function there has to say what a replayed enqueue does to a job that already ran, which is a different question from state. The change feed is cleat#4553; neither slice depends on it.

---

## 12. Not measured, and what would measure it

Every INFERRED and UNMEASURED item in this document (and two READ items, rows 15 and 18, kept here because their commands re-derive them), each with the command or test that would settle it. Nothing below was run.

| # | Item | Label | What would measure it |
|---|---|---|---|
| 1 | `encoding/json` escapes `<`, `>`, `&` in a `RawMessage` and compacts whitespace as row 38 says | INFERRED | a three-line Go program: `json.Marshal(struct{V json.RawMessage}{...})` over a value of 60 KiB of `<` and over a whitespace-padded value, printing both lengths |
| 2 | PostgreSQL `JSONB` does not preserve whitespace or key order (row 10) | INFERRED | `INSERT` a padded object into `kv_store` on a scratch PostgreSQL and `SELECT value` |
| 3 | What an over-long key does on MySQL and SQL Server, and the MySQL character set the tables use | UNMEASURED | `PUT /kv/<300 bytes>` against each dialect; `SHOW CREATE TABLE kv_store` on the MySQL test database |
| 4 | What the host does with a Java request over 64 KiB (row 39) | UNMEASURED | a Java workflow calling `put` with a 70 KiB value, asserting the host's error |
| 5 | Which generated stub a Go guest's `plugin_call` uses and whether it reads the growing buffer | UNMEASURED | `grep -n 'plugin_call' wasm/*.go`, and a Go workflow calling `get` on a 100 KiB value |
| 6 | Whether a non-UUID tenant can reach `WithTenantID` from the worker (row 27) | UNMEASURED | trace the sources of `wf.TenantID` (`cmd/cleat-worker/setup.go:4134`) and what admits a tenant id: `grep -rn 'TenantID' cmd/cleat-worker/*.go \| grep -v _test` |
| 7 | That PostgreSQL's policy refuses a statement with no tenant in session (row 28) | INFERRED | a call with no tenant against a migrated PostgreSQL, asserting the error text names `cleat.tenant_id` |
| 8 | What a run does after a per-invocation bound fires (fails, or retries so the loop resumes) (row 43) | UNMEASURED | a workflow looping on a recorded host call past `--wasm-wall-clock-ceiling`, then `GET` its status and history |
| 9 | Whether a workflow id can be reused after its row is deleted (row 7b) | UNMEASURED | `grep -rn 'workflow_instances' engine/*.go \| grep -i 'insert\|delete'` and where the id is generated |
| 10 | How a fault is placed between a plugin function's commit and the history record | UNMEASURED | read `engine/fault_injector.go` and `tests/crash/crash_test.go:197`; if no hook exists between `freshPluginCallInternal`'s function call and its record, a slice adds one |
| 11 | Which guard checks a plugin migration's version number | UNMEASURED | `ls scripts/ \| grep -i migrat` and each script's header; `grep -rn 'Version' plugin/migration*_test.go` |
| 12 | Whether the audit middleware wraps plugin routes (section 8) | INFERRED | read where `plugins/auditlog/middleware.go` is installed in `cmd/cleat-worker/main.go` |
| 13 | The encrypting side of history sealing, and the other two dialects (section 8) | UNMEASURED | `grep -rn 'PluginInput' engine/*.go \| grep -i 'seal\|encrypt'` |
| 14 | `Redact`'s field list (section 8) | UNMEASURED | read `engine/redact.go` |
| 15 | That neither storage plugin audits anything, exactly | READ at planning | `grep -rn -i audit plugins/kvstore/*.go plugins/eventstore/*.go \| grep -v _test`, which should print nothing |
| 15a | Whether a SQL Server database that recorded kvstore v2 before #1629 has a policy on `kv_store` | UNMEASURED | on such a database, `SELECT * FROM sys.security_policies` and its predicates over `kv_store` |
| 16 | The behaviour of every vendor product | UNMEASURED | a trial of each product; this document read documentation only |
| 17 | A MySQL `put` that is a same-value write reports rows **changed**, not matched | UNMEASURED for the new function; READ from a run measured 2026-09-14 on an `UPDATE` that set a column to the value it already held (`ROW_COUNT() = 0`); not run for the new function | when S3 writes `put` for MySQL, a test of a same-value write asserts it does not report a conflict |
| 18 | The per-plugin `Name` census is current | READ at `307cec13` | re-run `grep -n 'Name:' plugins/*/host_functions.go` |

The vendor pages read, each on 2026-12-03: `docs.temporal.io` (`/encyclopedia/event-history.md`, `/workflow-execution`, `/workflow-execution/limits.md`, `/encyclopedia/workflow-message-passing.md`, `/search-attribute.md`, `/activity-definition`, `/workflow-execution/event.md`, `/namespaces.md`, `/workflow-streams.md`) and `docs.dbos.dev` (`/python/tutorials/workflow-communication.md`, `/python/tutorials/workflow-tutorial.md`, `/python/tutorials/transaction-tutorial.md`, `/explanations/sharing-a-system-database.md`, `/python/tutorials/queue-tutorial.md`, `/architecture.md`).
