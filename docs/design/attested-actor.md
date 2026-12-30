# Who sent each signal and update, and a verified on-behalf-of identity (cleat#4514)

**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.

## 1. Questions a maintainer must answer

Each row has a one-sentence recommendation. The argument is in the section named in the last column. A name marked "proposed" does not exist yet.

| # | Question | Recommended answer | Argued in |
|---|---|---|---|
| 1 | Where is the authenticated caller recorded? | On the `update_received` and `signal_received` history events as a `caller` key that is in the checksum only when set and mirrored both ways in compaction, because a record held only in the audit log can neither be read by a workflow nor joined to the event today. | 3 |
| 2 | The event is written at poll time, long after the request. How does the caller reach it? | One nullable admission-time column on `workflow_update_requests` and `workflow_signals` holding a JSON caller document, which the poll copies into the event and which never touches the caller's payload bytes. | 3 |
| 3 | How does the caller reach the store without breaking the exported `engine.WorkflowStore`? | Through a new optional store interface (proposed `engine.CallerRecordingStore`, taking a proposed engine-defined `engine.Caller`), asserted at the handler like `SignalIdempotencyStore`, so a store without it refuses an on-behalf-of request with 501. | 3 |
| 4 | What is recorded, and for which routes? | The subject the edge already resolves (`key:<id>`, `operator:<id>`, the OAuth session's subject) plus a proposed `workflow:<id>` for a run-to-run delivery, on updates and signals in v1, with start and cancel left to a later slice. | 3 |
| 5 | What is recorded as the caller under `--require-auth=false`, where the OAuth subject is a person's email? | The OAuth session's own subject, the same value the audit row already holds, sealed wherever payload encryption is on. | 5 |
| 6 | One signal `Idempotency-Key` sent twice with different callers. | A repeat is absorbed as today unless both the first and the repeat carry a verified on-behalf-of subject and the two differ, in which case it is refused with 409 that does not name the first subject. | 3 |
| 7 | Should the audit row carry the request's id so it joins to the event? | Yes: S1's two handlers call `auth.NoteAuditMetadata` with the update row's `request_id` or the signal delivery's id, and the history event stays the durable copy. | 3 |
| 8 | Old histories, a rolling deploy, and rolling back. | Ship S0, a read side that verifies a `caller` key it never writes, one release before S1, so neither a mid-deploy older worker nor a rollback of S1 or S3 meets a key it cannot verify. | 3, 8 |
| 9 | How is on-behalf-of authorised, and where does the scope live? | A deny-by-default `act_on_behalf` grant (proposed) on a tenant API key, held in new columns on `tenant_api_keys`, set at mint by `POST /api/keys`, loaded by `resolveKey`, and checked in the update and signal handlers. | 4 |
| 10 | Which header and which token type? | The app forwards the end user's ID token, whose `aud` is the app's own client id, in one header (proposed `X-Cleat-Subject-Token`). | 4 |
| 11 | Which audience must the token carry, and where is it configured? | Per key: the grant names the audience, so a key cannot present a token issued to another app of the same tenant. | 4 |
| 12 | Which issuer is trusted, and by what code is the token verified? | The grant also names the issuer (a tenant that only wants on-behalf-of must not have to invent a login client), verified by a new function beside `validateIDToken` that reuses its JWKS cache and egress guard, with a bounded refetch (unknown `kid` only, rate-limited per issuer), reached from the handlers through an interface registered at worker setup. | 4 |
| 13 | What does a failure do, including a missing header and authentication off? | An invalid or expired token is 401, a key with no grant or `--require-auth=false` is 403, a store or verifier that cannot do it is 501, and a grant-holding key that sends no header proceeds as today with no end user recorded, which a workflow's check must treat as a refusal. | 4, 6 |
| 14 | A captured or replayed token. | v1 relies on expiry plus a maximum `iat` age stored on the grant, with no replay cache, and names a request-bound token (an RFC 8693 exchange) as the later option. | 4 |
| 15 | Which verified claims are recorded? | `iss` and `sub` only in v1, with any further claim behind a per-tenant allowlist later. | 5 |
| 16 | Where does caller data live, is it sealed, how long is it kept, how is one person erased? | The new columns join the sealed set and `cleatctl reseal-payloads`, a verified claim stays off the audit row until #4550 is settled, retention is the run's, and erasure is a run purge. | 5 |
| 17 | How does a workflow read the caller? | As a `caller` key on the `cleat_poll_update` envelope, additive to `ABI.md` section 2.26a, taken from the history event and never re-read, through a hand-written accessor per SDK (Go `h.UpdateCaller()`, Python `h.update_caller()`), with no signal accessor in v1. | 6 |
| 18 | **SHARED** with `tenant-policy-audit-and-retention.md`: what does `actor` on a `record_event` row mean, and what of #4550's plaintext `details`? | `actor` stays the workflow id unless the plugin function declares a field carrying the composite update key, which the engine resolves against this run's own history, for an update still in flight, before the call to set a proposed `CallContext.Caller`, never accepting a guest-typed actor; it attests that this subject sent an update the run is serving and the workflow linked the event to it. | 7 |
| 19 | Slicing. | S0 (read side), S1 (column, interface, event, compaction, audit join), S2 (envelope, `ABI.md`, Go and Python), S3 (grant, verifier, claims), S4 (the other four SDKs), with S0 and S1 able to ship alone. | 8 |

Written 2026-12-03, code read on `develop` at `702cd32f`. The code tasks this feeds (section 8) do not start before this document has merged and a maintainer has answered section 1. Pull request #4732 was open when this was written and is unrelated (it does not touch caller attribution or on-behalf-of identity). The other design this one shares row 18 with, `tenant-policy-audit-and-retention.md`, is #4734, which defers row 18 to this document and carries an agreeing row 8; compare the two when either merges, and re-run `gh pr list --state open --limit 200` before merging.

## 2. What happens today

**The labelling rule.** Every claim is marked **READ** (a place: file and function or line, at `702cd32f`), **DERIVED** (worked out from READ facts, not run), **INFERRED** (reasoned from documentation or from how something is built, not run) or **UNMEASURED** (not settled, with what would settle it in section 9). Nothing here was run: no container, database, build or benchmark was started to write this document, and a claim that could not be labelled is not made.

### 2.1 The event is written at poll time, not in the request

| fact | label, where |
|---|---|
| A signal or update POST stores a row; the history event is recorded later, when the guest polls. The update poll records `update_received` before the handler runs, with this comment: "Record BEFORE the guest runs the handler" | READ, `engine/updater.go` `pollUpdateStep.Fresh` |
| `update_received` carries `UpdateHandlerName`, `UpdatePayload`, `UpdateRequestID` and `UpdateInterruptsWait` only; no caller | READ, `engine/updater.go` (the `c.Record(EventRecord{...})` call) and `engine/types.go` `EventRecord` |
| `signal_received` from an await is recorded with `SignalName` and `SignalPayload` only | READ, `engine/signaller.go`, the `deliverIfWaiting` closure |
| the same event type is also the **send** side of a run-to-run signal, recorded with `Op: SignalOpSend` | READ, `engine/signaller.go` (the `Op: SignalOpSend` record near its end); a caller must say which of the two records it means |
| the guest is handed the signal's name and payload only, by `awaitDelivery(c, name, d.Payload)`; no id | READ, `engine/signaller.go` |
| the documented attribution today: the `signal_received` and `update_received` events "carry no caller"; the request row for `POST /api/workflows/<id>/signal` or `.../update/<name>` carries the caller's `user_id` and the run id in `path` | READ, `docs/reference/audit-log.md` section "Attribution: who the log says made a request". This design does not contradict it; S1 changes that section in the same slice as the behaviour |

### 2.2 What the edge knows, and where it can be read

| fact | label, where |
|---|---|
| a tenant-key request gets the subject `key:<key id>`, the key's own row id, never the secret | READ, `auth/middleware.go` (`KeySubjectPrefix`, the middleware after `resolveKey`) |
| `resolveKey` returns `(tenantID, keyID, err)`; a `TenantResolver` that is not a `KeyResolver` returns `uuid.Nil` as key id | READ, `auth/middleware.go` |
| every `ResolveAPIKey` implementer is a place the grant must load. On 2026-12-03 the command returns five non-test definitions: `auth.TenantStore` (`auth/tenant_store.go:270`), `engine.MSSQLStore` (`engine/mssql_deployment.go:218`), `engine.MySQLStore` (`engine/mysql_store.go:945`), `engine.ShardedStore` (`engine/sharded_store.go:2270`) and `engine.PostgresStore` (`engine/store_deployment.go:134`). `ShardedStore` reaches `PostgresStore` on a Postgres shard, and a host that wires an engine store directly uses it too | READ, `git grep -n 'ResolveAPIKey(' -- '*.go' ':!*_test.go' | grep 'func '` (5 lines) |
| `admin.tenant_api_keys` has key_id, tenant_id, key_hash, description, created_at, disabled_at, expires_at, oauth_identity, updated_at: **no scope column** | READ, `migrations/postgres/001_schema.sql` (MySQL and SQL Server `001_schema.sql` likewise) |
| scopes exist only on operator keys, deny by default | READ, `auth/operator_scope.go` |
| a tenant key is minted by `POST /api/keys`; the body is `{description, expires_at}`; `cleatctl` has `revoke-api-key` and no mint command | READ, `cmd/cleat-worker/api_keys.go` (`mintKeyRequest`, `tenantKeyManager`), `cmd/cleatctl/main.go` |
| the audit `user_id` per authentication: `key:<id>`, `operator:<id>`, and under `--require-auth=false` (PostgreSQL only) **the signed-in user's email** | READ, `docs/reference/audit-log.md` attribution table |
| `--require-auth=false` installs no authentication chain, so no `key:<id>` is resolved | READ, `docs/reference/audit-log.md`; DERIVED that a forwarded token has no key to be authorised against there |
| `auth` cannot be imported by `engine` (auth's own tests import engine); the tenant key moved to `internal/tenantctx` for that reason, and the subject key stayed in `auth` | READ, `auth/middleware.go` header comment |
| a store learns its tenant from a field on itself (`s.tenantID`), not from `ctx` | READ, `engine/store_promises.go` `CreateUpdateRequest`, `engine/store_signals.go` `DeliverSignalReceipt` |
| `CreateUpdateRequest(ctx, workflowID, updateName, payload, promiseID)` takes no request id; the store makes it | READ, `engine/store_promises.go` |
| updates do not deduplicate: `handleWorkflowUpdate` creates one row per POST | READ, `cmd/cleat-worker/server.go` `handleWorkflowUpdate` |
| `handleSignal` reads `Idempotency-Key`, and a repeat is answered `already`; the optional interfaces are asserted at the handler | READ, `cmd/cleat-worker/server.go` `handleSignal`, `engine/signal_idempotency.go` `SignalIdempotencyStore`, `engine/signal_forward.go` `SignalReceiptStore` |
| the signal key's row is `idempotency_keys(key_hash, tenant_id, workflow_id, expires_at)`, and `key_hash = sha256("signal\x00" + key)`: **the identity is the key and the tenant, not the target and not the sender** | READ, `engine/signal_idempotency.go` `signalIdempotencyHash`, `engine/store_signals.go` `DeliverSignalReceipt` |
| the key insert comes first and a conflict returns `Replay: true` without delivering | READ, `engine/store_signals.go` `DeliverSignalReceipt` |
| the stated reason the operation is in the hash rather than a column: a column "means ALTER TABLE plus a backfill plus a primary-key change on three dialects". A column compared on a hit and refused when it differs is the precedent for `def_name` (cleat#1047) and `input_digest` (cleat#1170) | READ, `engine/signal_idempotency.go` comment on `signalIdempotencyHash` |

### 2.3 What a history field costs

| fact | label, where |
|---|---|
| the update id the guest holds is a composite (`"u3:" + len(name) + ":" + name + len(request_id) + ":" + request_id + promise_id`), not the row's `request_id`; the event stores the same composite as `UpdateRequestID` | READ, `engine/updater.go` `updateRequestKey` and the record call |
| a persisted event field is written into the checksummed payload in `eventRecordToPayload` (`update_interrupts_wait` only when true, `engine/store_events.go` near line 379), read back in the matching decode (near line 904), and mirrored in compaction in three places (`engine/compaction.go` struct field near 271, expand and collapse near 743 and 965) | READ |
| the precedent says what rolling back costs: "A worker that does not know the key reads the row without it and recomputes a different checksum, so it fails verification before any guest code runs (cleat#4511, "Rolling back")" | READ, `engine/types.go` comment on `UpdateInterruptsWait` |
| the precedent test is `TestTheMarkerIsInTheChecksumOnlyWhenSetAndSurvivesTheStoreAndCompaction`; it covers `update_received` only | READ, `engine/an_update_that_arrives_in_a_wait_is_delivered_test.go` |
| the maintainers said an older worker meeting a new history is not a concern for now | READ, the task's instruction for this document; the cost later is in section 3 |

### 2.4 What a plugin, and `record_event`, can see

| fact | label, where |
|---|---|
| `plugin.CallContext` holds `TenantID`, `WorkflowID`, `RunID`, `Step` and `TraceID`; no caller. (This row listed a `DB` field until 2026-12-29; `9e775bc2b`, cleat#4879 / #4989, removed it from the struct.) | READ, `plugin/host_helpers.go` (`type CallContext`) |
| `pluginCallContext(ctx, step)` is built from the step alone; the plugin receives the input JSON unread by the engine, except for fields a function declares in `FuncOptions.SecretOnlyFields`, which `checkSecretOnlyFields` reads before dispatch | READ, `engine/plugin_call_context.go`, `engine/plugins.go`, `plugin/plugin.go` |
| `record_event` sets the audit row's `user_id` to the workflow id | READ, `docs/reference/audit-log.md` attribution table; `plugins/auditlog/host_functions.go` |
| `execSession` holds the run's decoded `history []EventRecord`, and `recordEvent` appends to it unconditionally, so a fresh `update_received` is in `s.history` before any plugin call the handler makes | READ, `engine/types.go`, `engine/lifecycle.go` `recordEvent`; DERIVED for the ordering, from the record-before-handler comment in 2.1 |
| the audit row has no request id; the queue can give an event up as lost | READ, `plugins/auditlog/queue.go` (`newQueuedEvent`, `lose`) |
| `auth.NoteAuditMetadata` stores one JSON document per request and the first one noted wins; it has two non-test callers, `cmd/cleat-worker/api_admin_recovery_key.go` and `cmd/cleat-worker/changes_route.go` | READ, `auth/audit_target.go`; `grep -rn "NoteAuditMetadata(" --include='*.go' . \| grep -v _test` |
| `record_event`'s `details` are stored in the clear under payload encryption (#4550) | READ, issue #4550 |

### 2.5 What a guest reads, per SDK

`ABI.md` section 2.26a documents the `cleat_poll_update` buffer as the JSON object `{"name","payload","request_id"}` and says `request_id` is opaque and returned unchanged to `cleat_complete_update` (READ, `ABI.md`).

| SDK | where the envelope is decoded | what an added key does | label |
|---|---|---|---|
| Go | `cleat/runtime_updates.go`, `json.Unmarshal` into a three-field struct | an unknown key is ignored (the standard decoder; no `DisallowUnknownFields` appears in that file) | READ; the generated adapter's `"PollUpdate"` entry in `wasm/adapter_metadata.go` passes the string through |
| Python | `python-sdk/cleat_sdk/host_calls.py`, `json.loads` then `d.get(...)` | ignored | READ |
| TypeScript | `crates/cleat-js-plugin/src/groups/updates.rs`, `serde_json::from_str::<Value>` handed to JavaScript whole | passed through to the guest | READ |
| Rust | `crates/cleat-sdk/src/updates.rs`, `parse_delivery` with a hand-written `json_string_field` | **found by searching the text for `"<key>":`, not by parsing**: a `caller` object that contained a `"name":` or `"request_id":` text could be read as those fields if it came first | READ; DERIVED for the hazard. The fix is to put `caller` last and to give it no key that equals an envelope key; UNMEASURED, a unit test per section 9 |
| Java | `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `JsonHelper.parseObject` then `d.get(...)` | ignored | READ |
| C# | `packages/cleat-csharp/src/Runtime/UpdateDispatch.cs`, `TryGetProperty` | ignored | READ |

### 2.6 Where personal data lands today

| fact | label, where |
|---|---|
| payload encryption is **PostgreSQL only**: 11 `event_history` columns, `workflow_signals.payload`/`caller`, `workflow_update_requests.payload`/`result`/`error_msg`/`caller`, `idempotency_keys.error_msg`, `workflow_payloads.compaction_state`, and others; `cleatctl reseal-payloads` walks that list. The two `.caller` columns are cleat#4514's (this task's PostgreSQL store; the MySQL and SQL Server stores add their own) | READ, `docs/explanation/security-model.md` |
| the whole event payload JSON is sealed as one value | READ, `engine/event_storage_encoding.go` `encodePayloadForStorageWith` |
| the oauthprovider plugin answers 501 off PostgreSQL | READ, `plugins/oauthprovider/plugin.go` (a `StatusNotImplemented` write); UNMEASURED, the exact condition, section 9 |
| `validateIDToken` verifies signature, issuer, `exp` (required) and audience (the login client's id), refetches the JWKS once on a failure and retries, and checks a nonce when one is passed; it sets no leeway option | READ, `plugins/oauthprovider/oidc.go` `validateIDToken` |
| `oauth_config` is keyed `(tenant_id, provider)`, its `client_id` and `client_secret` are `NOT NULL`, and the `oidc` row's `issuer` was added later | READ, `plugins/oauthprovider/migrations.go` |
| a run's `workflow_signals` and `workflow_update_requests` rows cascade-delete with `workflow_instances` on PostgreSQL; `event_history` and `idempotency_keys` have no foreign key and are deleted explicitly in the same transaction | READ, `migrations/postgres/001_schema.sql`, `engine/db.go` (the dead-letter and completed sweeps) |
| SQL Server deletes both request tables, and `idempotency_keys`, by an explicit list in the tenant-scoped sweep | READ, `engine/mssql_schedules.go` |
| consuming a signal **deletes its `workflow_signals` row** | READ, `engine/store_signals.go` (`DELETE FROM workflow_signals WHERE id = $1 AND workflow_id = $2`, in the consume path) |
| MySQL's deletion of the two request tables on a run's removal | UNMEASURED, section 9 |

## 3. Decision 1: where the caller is recorded, what is recorded, and how it reaches the event (rows 1 to 8)

### Where (row 1)

- **(A) An event field, plus an admission-time column on the request rows.** Cost: a forward migration in each of `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/`, a store interface, compaction both ways, a sealed-set entry, and the rollback cost in row 8.
- **(B) The audit row only, joined by the request id.** This is not "no migration": the audit row has no request id (2.4), so a join needs row 7's change or a new audit column on three dialects, which is #4543's territory. The queue can still drop the row, and a workflow still cannot read it.
- **(C) An event field with the caller folded into the payload JSON.** It changes the caller's own bytes, which a workflow may hash or compare, and mixes an attestation with data the app chose.

**Recommend (A).** The point of the issue is that a workflow can rely on the caller, and only a history field is replayed, checksummed and readable.

### How the event gets it (row 2)

The poll cannot read the HTTP request, so the handler must store the caller where the poll finds it: a nullable JSON column on `workflow_update_requests` and `workflow_signals`, carried by `UpdateRequestInfo` and `SignalDelivery` to the poll, and copied into the event at the record sites in 2.1. A signal's row is deleted when consumed (2.6); the copy in the event is then the only one, which is the reason the event is the durable record.

### How the column reaches the store (row 3)

- **(i) Change `CreateUpdateRequest` and the signal entry points.** This breaks the exported `engine.WorkflowStore` for `ShardedStore`, five test doubles in `engine/unit_test.go` and any outside implementer (DERIVED, from the implementers list).
- **(ii) An optional interface**, asserted at the handler on the `SignalIdempotencyStore` and `SignalReceiptStore` precedent, and forwarded by `ShardedStore`. Its argument is an engine-defined proposed `engine.Caller` that the handler builds from `auth.SubjectFromContext`; `engine` imports nothing from `auth`. The handler knows whether the store can record: a plain request on a store without it behaves as today, and an on-behalf-of request gets 501, because accepting a verified identity and dropping it is the false attestation this design exists to prevent.
- **(iii) A value on `ctx`.** No `WorkflowStore` implementation reads anything from `ctx` today (2.2; the plugin-facing `pluginSecrets.tenant` and `pluginPayloads.tenant` do read `tenantctx.From(ctx)`, `engine/plugin_secrets.go:121-129`), the subject key would have to move to a neutral package like `internal/tenantctx`, and a store that ignores it records nothing silently. That is the "mechanism that exists and is wired to nothing" shape. Rejected.

**Recommend (ii).** The cost of an optional interface is that a store which forgets it silently loses the feature; the precedent answers that with `TestEveryRealStoreCanAbsorbADuplicateSignal`, and a proposed equivalent here is in the tests.

### What is recorded, and for which routes (row 4)

The subject string the edge already resolves: `key:<id>` for a tenant key, `operator:<id>` where an operator key reaches these routes (UNMEASURED which does; section 9), and the OAuth session's subject. A run-to-run signal's caller is a proposed `workflow:<id>` of the sending run, because only `key:` is defined on the tenant-key path. The tenant is recorded implicitly: the row is already tenant-scoped, and the document would repeat it. The `caller` value is JSON, `{"sub": "...", "obo": {"iss": "...", "sub": "..."}}` (proposed shape), so step 2 adds `obo` inside the same value.

On a signal, the caller goes on the **delivery's** `signal_received` (2.1), never the sender's own `Op: send` record. v1 covers updates and signals. Start and cancel write their own events through other paths and are a later slice (UNMEASURED: which events and handlers; section 9).

### The same signal key sent twice (row 6)

Under the signal key's identity (2.2) two callers can send one `Idempotency-Key`, and today the second is told `already` while the history names the first.

- **(a) Absorb as today.** The history then attributes a delivery to a caller who did not make the request that took effect, which is false attribution only when the two are different people.
- **(b) Put the caller into the key's identity.** Two users could then each deliver one business signal, which the app's key was meant to prevent.
- **(c) Refuse when callers differ.** The first draft compared every caller, and that is wrong under step 1: the recorded caller is a key id, and an app that rotates its key between a timed-out send and the retry, or runs replicas holding different keys of one tenant, sends the same header with a different `key:<id>`. A refusal there defeats what the header is for ("A sender retrying after a timeout cannot tell a lost signal from a slow one", `handleSignal`).

**Recommend (c) narrowed.** Compare only a verified on-behalf-of subject. If either side has none, absorb as today and keep the first caller. If both have one and they differ, answer 409, and do not put the first subject in the body (it would tell one end user another's identity). The first caller must be stored where the repeat can compare it. The delivery row is not available: `idempotency_keys` records `workflow_id`, not a delivery row. So the choice is a nullable caller column on `idempotency_keys`, compared on a hit like `def_name` and `input_digest`, at the price of another forward migration per dialect and a row in the sealed set (`idempotency_keys.error_msg` is already there). The comment on `signalIdempotencyHash` explains why the operation went into the hash instead of a column; a nullable non-key column costs less than the primary-key change it was avoiding. A key whose row predates S1 has no caller and is absorbed. Until step 2 ships there is no on-behalf-of subject, so row 6's refusal is dormant in S1 and needs only the column.

### The audit join (row 7)

`NoteAuditMetadata` takes one JSON document and the first one noted wins (2.4). S1's two handlers each add one call, with the request id (an update row's `request_id`, a signal's delivery id), so the audit row can be joined to the event. The alternative is a new audit column on three dialects, which belongs to the audit split in #4543. Both leave the audit queue able to lose a row.

### Old histories and rolling back (row 8)

The maintainers said an older worker meeting a new history is not a concern for now. Say plainly what that waives: a rolling deploy of S1 is the same mechanism on every upgrade, and a worker that does not know `caller` recomputes a different checksum and fails the run before guest code (2.3). The cost later is a release in which no worker writes the key but all verify it. **S0** is that release: it verifies a `caller` it never writes, so S1 can be rolled back. S3 adds claims inside the same `caller` value. If S1 reads that value as opaque JSON (a raw message, never re-marshalled from a struct), an S1 worker verifies S3's events and S3 needs no second read-side release; if S1 parses it into a struct, it does not.

**Recommend S0 first.** It is the only slice whose absence makes a later rollback unsafe.

### Tests that would show it right or wrong (all proposed)

- A checksum-and-compaction test modelled on the precedent, **for both event types**. Mutant: drop the key from compaction's expand, red on verification; mutant: leave it out of the checksum payload, so a tampered caller verifies, red.
- A store round trip per dialect through the optional interface, with a skip-ledger note. Mutant: an implementation that drops the caller, red. A companion that asserts every real store implements the interface, mirroring `TestEveryRealStoreCanAbsorbADuplicateSignal`.
- An on-behalf-of request against a store without the interface returns 501. Mutant: fall back to the plain path, red.
- Row 6: one key, two different verified subjects, the second is 409; **one key, two different key ids and no on-behalf-of subject, the second is `already`** (the rotation case). Mutant: compare the key ids, the rotation case turns red.
- S0: a worker with the read side verifies a history written with a caller. Known positive: today's worker fails it.
- Opaque `caller`: a reader verifies an event whose `caller` carries an extra key. Mutant: re-marshal from a struct, red.

## 4. Decision 2: the on-behalf-of trust model (rows 9 to 14)

Cleat verifies a token the app forwards. It does not authenticate end users and has no login or session model for them.

### Where the grant lives (row 9)

- **(a) New columns on `tenant_api_keys`:** the grant, its issuer, its audience and a maximum `iat` age. One forward migration per dialect. A key with no grant is unchanged (DERIVED: nullable additive columns; an older worker ignores them).
- **(b) A separate grants table keyed by `key_id`:** one table per dialect, and a grant can change without touching the key row.

**Recommend (a) for v1.** The grant is part of what the key is.

**How it is set.** A tenant key is minted by `POST /api/keys` (2.2). `cleatctl` has no mint command, so a grant that only `cleatctl` could set would be settable by hand-written SQL alone. S3 therefore extends `mintKeyRequest`, `handleMintKey`, `GET /api/keys` (`tenantKeyJSON`) and `auth.TenantKey` with the `MintKey` signature (one dialect-aware implementation, `auth.TenantStore.MintKey` at `auth/tenant_keys.go:121`, wired as `keys` in `cmd/cleat-worker/main.go`), and the grant is set at mint and returned by the listing. Changing a grant on an existing key is mint-a-new-key-and-revoke-the-old in v1, which keeps a grant from being edited under a live key. A grant command in `cleatctl` is optional and not proposed.

**Where the check runs.** `resolveKey` returns the tenant and key id only, so S3 extends it, and every `ResolveAPIKey` implementer (2.2, five on 2026-12-03, including `engine.PostgresStore`), to load the grant. Because the grant arrives through a new optional method rather than a changed signature, no compiler finds a store that was missed, so a proposed test asserts that every real store loads a grant, mirroring `TestEveryRealStoreCanAbsorbADuplicateSignal`; mutant: a store that returns no grant, red. The middleware puts the grant on `ctx`, and the update and signal handlers check it.

### Token type and header (row 10)

- **(a) The end user's ID token**, issued to the app. The app forwards what it already holds.
- **(b) An access token issued to cleat.** Stronger binding, but the app must obtain one.

**Recommend (a)** in the proposed header `X-Cleat-Subject-Token`.

### Audience (row 11)

- **(a) Reuse `oauth_config.client_id`:** that is cleat's login client; app-issued tokens carry the app's.
- **(b) Per tenant:** one app's token is then accepted from another app's key.
- **(c) Per key, on the grant.**
- **(d) A token issued to cleat (RFC 8693 exchange):** the strongest, and the app must do an exchange.

**Recommend (c).** The replay paragraph below assumes it.

### Issuer and verifier (row 12)

- **(a) Trust the `oidc` row's issuer in `oauth_config`.** That table's `client_id` and `client_secret` are `NOT NULL` (2.6), so a tenant that wants on-behalf-of and does not use cleat's OIDC login would have to create a login configuration with a client secret for a client it may not have.
- **(b) Put the issuer on the grant**, beside the audience. It is one more column in the migration already in (a) of row 9.

**Recommend (b)**, accepting that a tenant can then name an issuer different from its login issuer, which is a decision that tenant makes explicitly for this key. No issuer on the grant means the token is refused, never accepted.

The verifier is a new function beside `validateIDToken` that takes the grant's issuer and audience and a maximum age, requires `exp`, rejects a token whose `iat` is older than the maximum age, and has a small fixed skew, because `validateIDToken` sets none (2.6). It reuses the plugin's JWKS cache and the egress guard, but **not** `validateIDToken`'s refetch policy: that refetches the key set, bypassing the TTL, after any parse error, expired token and wrong audience included (`plugins/oauthprovider/oidc.go:371-380`), which is cheap once per login and unbounded on a per-request route (an app forwarding a stale token, or a key holder sending bad ones, would cause one outbound fetch per request). The new verifier refetches only when the token's `kid` is absent from the cached set, and at most once per minimum interval per issuer (proposed, a fixed value on the grant's issuer); any other failure is answered from the cache. Those live on the plugin instance, and the check runs in worker handlers, so the handlers reach it through an interface registered at worker setup (proposed). If the oauthprovider plugin is not loaded, or answers 501 off PostgreSQL, the request is refused with 501, consistent with row 13. UNMEASURED: whether the plugin loads at all on MySQL and SQL Server (section 9).

### What a failure does (row 13)

| case | answer |
|---|---|
| token invalid, expired, wrong issuer, wrong audience, or older than the grant's maximum age | 401 |
| the key has no grant, or `--require-auth=false` (no key was resolved) | 403 |
| the store has no `CallerRecordingStore`, or the verifier is unavailable | 501 |
| a grant-holding key sends **no** header | today's path: the request proceeds, the history records the key as caller and **no end user**; this is not a refusal |
| no header on a key with no grant | today, unchanged |

The request never proceeds as the service key when a header is present and bad. The missing-header case is deliberate: the grant says the key *may* act on behalf, not that every request does, because an app also makes its own calls. A per-grant "header required" flag is the alternative; it would turn every service call into a 401 and is not proposed for v1. **The consequence falls on the workflow:** an authorisation check must fail closed on an absent end user (the example in section 6 shows the refusal).

### Captured or replayed tokens (row 14)

Assuming a per-key audience, a token captured from a request and replayed by a third party cannot be used with another key; it can be replayed by any holder of this key until `exp` or the grant's maximum `iat` age. v1 relies on expiry and that age, with no replay cache and no nonce, because the app, not cleat, issued the token and cleat cannot ask the identity provider for a nonce. What remains is reuse within the age, **by the app that holds the key**, and a workflow cannot tell a replay from a second action by the same user. The later option is a request-bound token (RFC 8693, option (d) above), at the cost of the app doing an exchange.

### Tests that would show it right or wrong (all proposed)

Each is a known positive that must refuse: a forged signature; a wrong `iss`; no issuer on the grant; a wrong `aud` (another app of the tenant); an expired token; an `iat` older than the maximum; a key with no grant; the header under `--require-auth=false`. Positive cases: a rotated JWKS whose new key must verify, and no header leaving behaviour unchanged. Mutant: skip the audience check, the wrong-`aud` case turns red. Refetch bound: N requests carrying an expired token cause no JWKS fetch beyond the cached one, and N carrying an unknown `kid` cause at most one per interval; mutant: refetch on any error, the expired-token case turns red.

## 5. Decision 3: personal data (rows 5, 15 and 16)

### What is personal, by step

- **Step 1.** `key:<id>` and `operator:<id>` are identifiers of a key, not of a person, except that under `--require-auth=true` an OAuth login mints a tenant key per login (`docs/reference/audit-log.md:503-509`), so that `key:<id>` is a pseudonymous identifier of one person. It also means an app whose users sign in through cleat already gets per-person attribution from step 1. The OAuth session subject under `--require-auth=false` is the signed-in user's **email** (2.2), PostgreSQL only.
- **Step 2.** The verified `sub` and any claim.

### The email under `--require-auth=false` (row 5)

- **(a) Record the session's subject, as the audit row does.** A pseudonym cannot be authorised against.
- **(b) Record a non-personal form,** the OAuth session's key id. It names a login rather than a user (`audit-log.md`, "the id names a login, not a stable user").
- **(c) Record no caller** in that mode.

**Recommend (a):** the audit row already holds the same value, and a workflow check needs an identity that means the same thing on the next request. It is sealed only when payload encryption is on, which is PostgreSQL only, which is the only place this mode applies.

### Which claims (row 15)

- **(a) The full claim set,** everywhere.
- **(b) `iss` and `sub`** in the history, nothing extra on the audit row.
- **(c) A hash of `sub`.**

**Recommend (b).** An allowlist per tenant is the later extension. A verified claim is never copied into `record_event`'s `details` (#4550).

### Where it lands, and for how long (row 16)

Five places, at most, each sealed or not by dialect:

1. the admission-time column on each request table (sealed if added to the sealed set; **PostgreSQL only**, so plaintext on MySQL and SQL Server like every other payload there);
2. the event payload, sealed whole under PostgreSQL encryption (2.6);
3. `workflow_payloads.compaction_state`, sealed;
4. the audit row, plaintext (the #4550 class), which is why a verified claim stays off it;
5. the `idempotency_keys` caller column of row 6, if that option is taken.

**Retention** is the run's: on PostgreSQL the request rows cascade with the instance and `event_history` and `idempotency_keys` go in the same transaction (2.6), so nothing outlives the run, with one difference: a signal's row is gone at consumption, earlier than the run. `idempotency_keys` also has its own expiry from the configured time-to-live. MySQL is UNMEASURED. **Erasure** of one person is a run purge: a checksummed event cannot be edited without breaking verification, and there is no other mechanism. State that to the operator rather than imply one.

The cost of sealing is two edits: the sealed set in `docs/explanation/security-model.md` and the table list in `cleatctl reseal-payloads`.

### Tests (proposed)

With encryption on, read the raw column and the raw event and find no plaintext subject or email; mutant: leave the column out of the sealed set, red. `reseal-payloads` rotates the column; mutant: drop it from the list, red.

## 6. Decision 4: how a workflow reads the caller (row 17)

- **(a) An envelope key on the update delivery.** Additive in `ABI.md` section 2.26a. `scripts/check-doc-consistency.sh` compares the host-call set, ABI version and buffer capacity (READ, the script), not envelope keys, so only review catches a missing `ABI.md` edit.
- **(b) A new host call.** Two host-ABI implementations (`engine/imports.go` for wazero, `engine/wasmtime_hostfuncs*.go` for wasmtime), the generated adapter, and the guards listed in section 5.5 of `wait-for-event-update-delivery-spike.md`.

**Recommend (a).** Every decoder in 2.5 ignores or passes an unknown key, with the Rust hazard named there.

| SDK | where the envelope is decoded | by hand or generated | what the accessor needs |
|---|---|---|---|
| Go | `cleat/runtime_updates.go` | by hand; the generated adapter hands the string through | one field and `h.UpdateCaller()` |
| Python | `python-sdk/cleat_sdk/host_calls.py` | by hand | one field and `h.update_caller()` |
| TypeScript | `crates/cleat-js-plugin/src/groups/updates.rs` | by hand; passes the object whole | the accessor in the JS wrapper |
| Rust | `crates/cleat-sdk/src/updates.rs` | by hand, with the search hazard | one field, parsed with care |
| Java | `crates/cleat-java/src/main/java/cleat/HostCalls.java` | by hand | one field and an accessor |
| C# | `packages/cleat-csharp/src/Runtime/UpdateDispatch.cs` | by hand | one field and an accessor |

Nothing is inherited from a generated adapter except the Go adapter's pass-through. The four non-Go, non-Python halves are one field and one accessor each, in the file named; this document does not design them.

**Determinism.** On replay the value comes from the history event, which carries it (row 1), and the guest never reads the request row. The envelope is built from the event when replaying.

**Signals.** v1 has no signal accessor: the guest is handed name and payload only (2.1). A workflow whose authorisation fact arrives as a signal can see who sent it in the history and the audit log but cannot read it. An update is the route for a decision that must be attributed.

**An authorisation check.** A reviewer decides an approval by update. The handler for `decide` reads the caller from the envelope. If there is no verified end user, it refuses: "approval needs a verified reviewer". If the caller's `sub` is not the `sub` recorded by the earlier `claim` update, it refuses. Only if both hold does it apply the decision. The refusal on an absent caller is the case that matters; it is what keeps a key that sends no header from approving. An app that forwards no token changes nothing: the history records the key as caller and no end user.

**Test (proposed).** Replay a history with a caller and the guest sees the same value without a store read. Mutant: read the value from the request row on replay, with a test that edits the row after the event, red.

## 7. Decision 5: the audit split and `record_event`'s `actor` (row 18, SHARED)

This is the question both this document and `tenant-policy-audit-and-retention.md` decide. **A maintainer answers it once.**

- **(a) The auditlog plugin reads the run's history through `cc.DB`.** The plugin must parse engine history on three dialects, and under encryption the payload and the new column are ciphertext (DERIVED, 2.6), so it would need the tenant cipher or a public plugin lookup guarded by `plugin/environment_doc_drift_test.go`.
- **(b) A guest-supplied actor string,** labelled unattested. Rejected: it is the false attestation again.
- **(c) The workflow id as today, with the caller found by a join** on a key the guest puts in `details`. No change, no attestation in the row.
- **(d) The engine sets `CallContext.Caller` from the update in flight.** The engine cannot know which update a handler is serving when handlers interleave (INFERRED, unmeasured: section 9), so it can attest wrongly. If handlers cannot interleave, (d) is the cheaper mechanism and the recommendation should be revisited.
- **(e) A declared field.** The function declares, in its registration, a field that carries the composite update key (proposed `FuncOptions.UpdateKeyField`, on the `SecretOnlyFields` precedent). Before building `CallContext` the engine reads that field from the input JSON, matches it against `EventRecord.UpdateRequestID` in `s.history` (2.4) **for an update still in flight**, that is an `update_received` with no `update_completed` for the same key yet in `s.history`, and sets a proposed `CallContext.Caller` from the matching event. A key absent from this run's history, or whose update has completed, is refused. Without the in-flight rule workflow code could pass a reviewer's key from hours ago and name that reviewer as `actor` of an unrelated event, which is the guest-picks-the-actor defect of (b) again. What (e) attests, exactly: *this subject sent an update that this run is still serving, and the workflow linked this event to it*. It does not attest that the action was the subject's.

**Recommend (e), else (c), and reject (b).** The plan-time version of this answer assumed the engine sees the guest's key when it builds `CallContext`; it does not (2.4), which is why the declaration is needed. Costs of (e): one exported field on `plugin.CallContext` (a public plugin-API addition, with `json:"-"` if it is function-valued, and whatever drift guard covers `plugin/`), a change to `FuncOptions` and `RegisterWithPolicy`, and an argument on `record_event`, which also trips `scripts/check-generated-plugin-clients.sh` and `scripts/sdk-host-call-coverage.py`. It does no database read, no decryption and no dialect work, and is deterministic on replay because the history is the source. It covers updates only: signals expose no id to the guest.

**#4550.** The plaintext `details` is the other document's decision. This document needs only that a verified claim is never copied into `details`.

**Tests (proposed).** A composite key from another run, or absent from this run's history, is refused; mutant: skip the history match, red. The key of a **completed** update is refused; mutant: accept a completed update's key, red. Under encryption `actor` is the plaintext subject while the event stays sealed, which shows (e) did not decrypt through `cc.DB`. `plugins/auditlog/` is untouched until this row is answered, and its slice then waits for #4543.

## 8. Slicing into pull requests

None of these starts before this document has merged and a maintainer has answered section 1. Smallest first, each reversible. Open pull requests on 2026-12-03: #4732 (unrelated) and #4734 (the shared sibling document); #4539 (wait and update delivery) is open as an issue with no pull request, and its files are named in the spike document, sections 4.3 and 7.

| slice | files (READ that each exists) | guards it trips | depends on | serial conflicts |
|---|---|---|---|---|
| **S0** read side | `engine/types.go` (`EventRecord`), `engine/store_events.go` (payload write and the two decodes), `engine/compaction.go` (expand and collapse) | the proposed checksum test; skip ledger if per-dialect | none | #4539 on `store_events.go` and `compaction.go` if it adds a persisted field |
| **S1** step 1 | `engine/store_interface.go` (`SignalDelivery`, the interface), `engine/store_types.go` (`UpdateRequestInfo`), `engine/types.go`, `engine/store_events.go`, `engine/compaction.go`, `engine/updater.go` and `engine/signaller.go` (delivery to event), the store files (`store_promises.go`, `store_signals.go`, `mysql_*`, `mssql_*`, `sharded_store.go`), three forward migrations, `cmd/cleat-worker/server.go`, `docs/explanation/security-model.md`, `docs/explanation/postgresql-schema.md` (it carries `CREATE TABLE` text for both request tables and goes stale), `cmd/cleatctl/` (reseal), `docs/reference/audit-log.md` | skip ledger (per-dialect store tests), the migration-citation guard, `check-doc-consistency.sh` | S0 | #4539 on `updater.go`, `signaller.go`, `store_events.go`, `compaction.go`; the audit split (#4543) on `NoteAuditMetadata` use |
| **S2** read API | `ABI.md` section 2.26a, `engine/updater.go` (`updateDelivery`), `cleat/runtime_updates.go` (its envelope comment, line 19), `python-sdk/cleat_sdk/host_calls.py`, the test harnesses that build their own envelopes, `cleat/cleattest/cleattest.go` (`pollUpdateImpl`, ~1576) and `python-sdk/cleat_sdk/local_host.py` (`poll_update`, ~1224), each gaining an option on the update call to send an update with a caller (without it the section 6 example's approve path cannot be reached in a unit test), and the stale envelope prose in `python-sdk/wit/cleat.wit` (~359) and `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_handlers.py` (~31); build and test the `cleat/` module as well as the root (`go build ./...` and `go vet ./...` cover one module) | `check-doc-consistency.sh`; the generated adapter (expected unchanged); fixtures that decode the envelope | S1 | #4539 on `updater.go` |
| **S3** step 2 | three forward migrations (`tenant_api_keys`), `auth/middleware.go` (`resolveKey`), every `ResolveAPIKey` implementer (five: `auth/tenant_store.go`, `engine/mssql_deployment.go`, `engine/mysql_store.go`, `engine/sharded_store.go`, `engine/store_deployment.go`), `auth/tenant_keys.go` (`TenantKey`, `MintKey`, one dialect-aware implementation), `cmd/cleat-worker/api_keys.go`, `plugins/oauthprovider/oidc.go` (new verifier), `cmd/cleat-worker/server.go` | skip ledger, migration-citation guard, `auth` tests | S1, S2 | none open on these files on 2026-12-03 |
| **S4** other SDKs | the four decoder files in 2.5 (TypeScript, Rust, Java, C#), and each SDK's own test harness (Java: `crates/cleat-java/src/main/java/cleat/TestHostCalls.java`; the TypeScript, Rust and C# harnesses are UNMEASURED, to be located in S4) | as S2, per SDK; per-guard detail cut here and marked UNMEASURED | S2 | none |

**Rollback.** S0 is reversible. S1 is reversible once S0 has shipped (row 8). S3's columns are additive, and its claims sit inside S1's opaque `caller`, so rolling S3 back to S1 verifies. S2 and S4 change only what a guest reads. The sealed-set and `reseal-payloads` edits ship in S1. Slice S2 is the first to change behaviour a workflow can see; S1 alone records the caller for the audit reader and an operator reading history.

**Row 18's slice** (`CallContext.Caller`, `FuncOptions`, `record_event`) is not in this table: it waits for the shared answer and for #4543.

## 9. Not measured, and what would measure it

| item | what would measure it |
|---|---|
| each SDK's tolerance of an extra envelope key, above all Rust's text search (2.5) | a unit test per SDK that decodes an envelope with an added `caller` object containing `"name":` and `"request_id":` text |
| whether `operator:<id>` ever reaches the signal and update routes (row 4) | `grep -rn "SubjectFromContext" --include='*.go' cmd/cleat-worker auth` and a request test with an operator key |
| which events and handlers start and cancel use (row 4's later slice) | read `cmd/cleat-worker/server.go` for the start and cancel handlers and `engine/` for their event types |
| the size cost of a caller per event, and per compaction state | `len()` of an encoded event with and without `caller` over a fixture history |
| JWKS rotation under load | a test that rotates a fake issuer's key during concurrent verifications |
| whether the oauthprovider plugin loads on MySQL and SQL Server, and what `oauth_config` does there | `go test ./plugins/oauthprovider/ -count=1` with each dialect's DSN only set, reading the skip names |
| MySQL's deletion of the two request tables with a run | read `engine/mysql_lifecycle.go`, `engine/mysql_ops.go`; a test that removes a run and counts rows |
| a fresh `update_received` in `execSession.history` before the handler's plugin call (2.4, DERIVED) | a test that records an update, makes a plugin call in the handler, and inspects `history` in that call |
| whether update handlers can interleave within one run's `execSession` (the sole argument against option (d), row 18, INFERRED) | read the step dispatch in `engine/` and write a test that records two updates in one run and inspects `CallContext` in a handler's plugin call; if they cannot interleave, (d) is cheaper than (e) |
| the `tenant-policy-audit-and-retention.md` answer to row 18 (#4734, which defers to this document) | read it when either merges; agree or name the disagreement |
| `scripts/check-doc-consistency.sh` and the other doc guards on this file | run them before pushing; the PR body lists each with its result line |
| **Cut for time:** S4's per-guard detail; start and cancel recording; a per-grant "header required" flag; the exact `FuncOptions` field name | each is marked above as proposed or UNMEASURED |
