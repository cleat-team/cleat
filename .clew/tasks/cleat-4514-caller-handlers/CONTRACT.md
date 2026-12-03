# Contract: cleat-4514-caller-handlers: the two handlers record the caller and note the audit join; `audit-log.md` and the changelog fragment (item 7, and the rest of item 8)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` in full: section 1, rows 1 to 8 and 16, and the section "The caller's representation" below. This child makes the feature visible end to end, and it lands last. Estimate: about 100 minutes (planner's judgement, UNMEASURED).

## Consumes

- From `cleat-4514-caller-store-interface`: `engine.Caller` and `Document()`, `engine.CallerRecordingStore`, `SignalReceipt.SignalID`.
- From `cleat-4514-caller-postgres-store`: `PostgresStore` implementing `CallerRecordingStore`; the HTTP tests run on it.
- From `cleat-4514-caller-poll-sites`: the poll sites copy the row's caller onto the event, which the end-to-end HTTP test asserts.

## What this child delivers

1. **Handlers (item 7)**, in `cmd/cleat-worker/server.go`, only `handleSignal` (about :1688), its helper `deliverSignalWithReceipt` (about :1807), and `handleWorkflowUpdate` (about :2795).
   - Build the caller from `auth.SubjectFromContext(r.Context())` (`auth/middleware.go` about :78): `engine.Caller{Subject: sub}.Document()`. No subject means no caller, as today. Under `--require-auth=false` it is the OAuth session's own subject (design row 5); READ that `SubjectFromContext` already returns it, and say so.
   - If the store (the one `callerOwnsTarget` returns, as `handleSignal` already does for `engine.SignalIdempotencyStore` at about :1751) asserts `engine.CallerRecordingStore`, use the `WithCaller` method. This covers both the `Idempotency-Key` path and the keyless path, because the interface takes the key. Otherwise keep today's call. There is no 501 case: on-behalf-of is not in this release (say so).
   - **The audit join (design row 7).** Call `auth.NoteAuditMetadata(r.Context(), doc)` (`auth/audit_target.go` about :80, `doc string`) at most once per request, after the store call returned, with only the fields that are known:
     - update: `{"update_request_id":"<id>"}`. When the store does not implement `CallerRecordingStore`, there is no id, and nothing is noted.
     - signal: `{"signal_id":<id>,"delivered_to":"<run>"}`. `signal_id` is omitted when `SignalReceipt.SignalID` is 0, and `delivered_to` when `SignalReceipt.DeliveredTo` is empty. On a replay (an `Idempotency-Key` that already delivered) both are empty (`engine/signal_forward.go` about :26: `DeliveredTo` "is empty for a Replay"), so nothing is noted; the same when the store lacks the interface and the receipt has no id and no run.
     - Never note on an error path.
     READ (planner, 307cec13): the only non-test callers are `cmd/cleat-worker/api_admin_recovery_key.go:203` and `cmd/cleat-worker/changes_route.go:138`, both on other routes. Confirm at your head that nothing notes earlier on these two routes, because the first note wins. Do not edit `auth/` or `plugins/auditlog/`.
   - The same `Idempotency-Key` sent twice with two different subjects is answered `already`, as today (design row 6, the rotation case). Nothing compares callers.
   - READ every other caller of `DeliverSignal*`/`CreateUpdateRequest` in `cmd/cleat-worker/` and list them in the PR: they record no caller in this release (start and cancel are out of scope; any other route is a finding to name, not to build).
2. **Docs and changelog (item 8).** `docs/reference/audit-log.md`, section "Attribution: who the log says made a request": replace "carry no caller" with what is now true, giving each claim's status, including that a recorded caller appears as a string-valued `caller` key in `GET /api/workflows/{id}/history`. State there that the audit row's `actor` / `record_event` is unchanged (design row 18) and that the idempotency-key caller column of design row 6 is not built, and why. Add one fragment, `changelog.d/4514-record-the-caller.md` (READ `changelog.d/README.md`), covering the whole DAG's user-visible change: the caller on the two events, the history API key, the two new columns on all three dialects, and the two new sealed columns.

## Tests (each falsified; never cut)

All run on a real worker (`cmd/cleat-worker`, PostgreSQL); READ an existing worker HTTP test that drives an authenticated request and reuse its harness.
- **End to end.** An HTTP-origin update and an HTTP-origin signal, each under an API key, each produce an event whose `Caller` is `{"sub":"key:<id>"}`. Mutant: pass `""` instead of the document at the handler → red.
- **No subject.** A request with no subject (READ how a test reaches one, for example a route under `--require-auth=false` with no session) writes a NULL caller and an event with no `caller` key.
- **The rotation case.** The same signal `Idempotency-Key`, two different key ids, the second answered `already`. Mutant: refuse when the caller differs → red.
- **Cross-tenant known-positive.** Tenant B reads no caller of tenant A's row, seeding the row the policy must EXCLUDE (CLAUDE.md, the known-positive rule): a tenant-A row with a caller, read by tenant B's poll and history.
- **The audit metadata.** An update notes `{"update_request_id":"<the id the row has>"}` and a signal notes the row's `signal_id` and `delivered_to`; a replayed `Idempotency-Key` notes nothing. Mutants, each red: note before the store call (an empty id); do not note at all.

Ledger every database-backed test.

## Files

`cmd/cleat-worker/server.go` (the two handlers and `deliverSignalWithReceipt` only), `docs/reference/audit-log.md`, `changelog.d/4514-record-the-caller.md`, new test files `cmd/cleat-worker/caller_*_test.go`, and skip-ledger fragments named for this child.

## Coupling

- `cleat-4514-caller-store-interface`: TIGHT, edge (consumed).
- `cleat-4514-caller-postgres-store`: TIGHT, edge (consumed).
- `cleat-4514-caller-poll-sites`: TIGHT, edge (consumed). Disjoint files.
- `cleat-4514-caller-event-key`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: LOOSE. Disjoint files; ordered before this child through `cleat-4514-caller-poll-sites`.

## Cut order (if the 180-minute limit nears)

Nothing but the prose of `docs/reference/audit-log.md` beyond its one corrected paragraph (name what was left in "Not done"). The changelog fragment and every test above are not cuttable.

## The caller's representation (settled in decomposition review round 1; binding on every child)

The caller is a JSON document, `{"sub":"<subject>"}` in 0.7.0. **Everywhere in this DAG it is a Go `string` holding the document's TEXT**: `engine.Caller.Document() string`, the `CallerRecordingStore` parameter `caller string`, `UpdateRequestInfo.Caller string`, `SignalDelivery.Caller string`, `EventRecord.Caller string`, `CompactedEvent.Caller string`. `""` means "no caller". Nothing in the engine decodes it (design row 8: a later `obo` or claim inside the same value must verify without a second read-side release). **Inside any JSON container it is a JSON STRING, never a nested object**: the event payload key is `"caller":"{\"sub\":\"x\"}"`, and the compacted event's key is the same shape. Never `json.RawMessage`, never `map[string]any`, never a struct.

Why (READ at `develop` 307cec13, decomposition review round 1): on PostgreSQL `event_history.payload` and `compaction_state` are `jsonb` (`migrations/postgres/001_schema.sql`, about :528 for the second). Verification recomputes each checksum from the DECODED record (`computeEventChecksum`, `engine/store_promises.go` about :607, which hashes `eventRecordToPayload(rec)`), and `sortedJSONMarshal` sorts top-level keys only (its own comment, `engine/store_events.go` about :690). jsonb does not keep object key order (PostgreSQL's documented behaviour; UNMEASURED until `cleat-4514-caller-event-key` measures it), so a nested `{"sub":"x","obo":"y"}` would read back as `{"obo": "y", "sub": "x"}` and fail verification whenever encryption is off. A jsonb STRING keeps its characters; only its escaping may differ, and that cannot move the checksum, because the checksum is recomputed over the decoded Go string.

On the two request tables the `caller` column is a TEXT type in every dialect: PostgreSQL `text`, MySQL `longtext`, SQL Server `nvarchar(max)`. **Never `jsonb`**: the bytes written are then the bytes read (so `assertCallerRoundTrip` compares strings byte for byte on every dialect), and the poll copies them onto the event unchanged. PostgreSQL seals it as a TEXT column (`encryptTextColumnForStorage` / `decryptTextColumnFromStorage`, `engine/sensitive_column_encryption.go`), which `reseal-payloads` handles by the value's shape, not the SQL type (header of `cmd/cleatctl/resealpayloads_sensitive_tables.go`).

## Rules every child of this DAG inherits (from the parent's CONTRACT.md, binding)

- **Base and target:** current `develop`; ONE PR to `develop`, created READY, with `Refs #4514` on a line of its own and the words "Closes nothing." in the body. Never write a negated closing reference. Use `Closes #N` / `Refs #N`, never `cleat#N`. The branch is `feature/<this child's id>` and nothing else.
- **Every claim about behaviour**, in the PR body, a doc or a code comment, carries READ (read at a named place), MEASURED (command and output in the PR body) or UNMEASURED (say what would measure it). Never upgrade a status that the design (`docs/design/attested-actor.md`) or another PR gave a claim.
- **Every new test is falsified:** apply the stated mutant, run only that test with `-run` and `-timeout 2m`, see it go red FOR THE STATED REASON (not a compile error), restore, verify the restore by content (`git diff` against the commit), re-run green. The PR body lists each mutant, the red test name, why that test went red, and the green re-run. A mutation that no test turns red is reported as a finding.
- **Dialect rule:** every test over `registeredBackends` or one dialect is run once with ONLY the PostgreSQL DSN set, and its skip NAMES are read. Each test that can skip gets a `scripts/skip-ledger.d/` fragment in the same commit (READ that directory's README and one existing fragment for the shape). MySQL and SQL Server halves are UNMEASURED LOCALLY and measured by the PR's CI jobs: say so per test, and do not report done until those jobs have run on your head and you have read the result.
- **Test identifiers are prefixed per child**, because several children add tests to `package engine` at the same time and two unexported helpers with one name are no git conflict but a compile error at the second merge. Every NEW test function, unexported helper, type and constant in a test file carries this child's prefix: `cleat-4514-caller-event-key` `EventCaller`/`eventCaller`; `cleat-4514-caller-store-interface` `CallerStore`/`callerStore` (plus the two names its contract fixes: `callerRoundTripStore`, `assertCallerRoundTrip`); `cleat-4514-caller-postgres-store` `PGCaller`/`pgCaller`; `cleat-4514-caller-mysql-store` `MySQLCaller`/`mysqlCaller`; `cleat-4514-caller-mssql-store` `MSSQLCaller`/`mssqlCaller`; `cleat-4514-caller-poll-sites` `PollCaller`/`pollCaller` (plus the companion name its contract fixes, `TestEveryRealStoreCanRecordACaller`); `cleat-4514-caller-handlers` `HandlerCaller`/`handlerCaller`. Existing helpers may be used freely. Test FILE names are fixed by each contract's `## Files`.
- **Two parent invariants every child keeps:** `engine` never imports `auth` (READ the header comment of `auth/middleware.go`; the handler converts the subject into an `engine.Caller`), and the caller never touches the request's payload bytes (design row 2): it is a separate column and a separate event key, and no payload column, payload key or payload value changes.
- **Containers:** at most ONE PostgreSQL container, named `cleat-<this child's id>-<random>`, on an ephemeral host port (`-p 127.0.0.1::5432`), removed with `docker rm -f -v` on every exit path. Do not start it if `docker ps` already shows more than one other database container (wait and say so), if `/Users/Shared/localssd/rcownie/DISK-LOW` exists, or if `df -k /System/Volumes/Data` shows under 55 GiB free. If it falls under 50 GiB, remove the container and stop. No MySQL or SQL Server container. The PR body names every container created and confirms each is gone.
- **Shared machine:** never `go clean -cache/-modcache`, never prune, never touch a container you did not create (`ws-cleat-*`, `ws1-*`, `wt*`, `clew-*`). Kill only processes you started, by PID. Run `make wasmtime-archive` once in your worktree before any `go` command. Quote globs (`--include='*.go'`). zsh is interactive and scripts run under bash.
- **Guards before the first push** (a guard not run is UNMEASURED in the body): `gofmt -l`, `go vet` on every package touched, `scripts/check-skips.sh`, the doc-comment guard (`scripts/check-doc-comment-reattachment.py`), `scripts/check-doc-consistency.sh`, and the whole-package tests (no DSN) of every package touched. Check package-level fail events too, as CLAUDE.md "Is this result real?" describes. Migration children also run `scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh` and `scripts/check-postgres-migration-citations.py`.
- **Changelog:** only `cleat-4514-caller-handlers` adds the `changelog.d/` fragment. Every other child puts `no-changelog: part of #4514; the user-visible change and its fragment land with the handlers PR` on a line of its own in its PR body. Never edit `CHANGELOG.md`.
- **Public wording** (CLAUDE.md rule 4); commit trailers as CLAUDE.md names them, contiguous and last. Quote peak memory of any `go test`/build (`/usr/bin/time -l`) or say "not measured".
- **The PR body carries:** the mutant list, every command with its Go version and result line, the per-claim statuses, a "Deviations" section (or "none"), a "Not done" section, and the containers statement.
- **Serial hold:** before starting, run `gh pr list --state open` and check that no PR outside this DAG changes a file in your `## Files`. If one does, stop and say so in your result. Siblings in this DAG own disjoint files (see `## Coupling`). The parent's TASK.md and CONTRACT.md name `cmd/cleatctl/resealpayloads.go` for the reseal table list; the list is in `cmd/cleatctl/resealpayloads_sensitive_tables.go` (`sensitiveTableSpecs`, about :142), so the parent's held list misses that file: the PostgreSQL child holds it instead.
- **Not for any child:** `ABI.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml`, any SDK, the envelope or accessors (S2), any `obo`/token/key-scope change, `plugins/` (including `plugins/auditlog/` and `record_event`'s `actor`), the caller on start or cancel, the idempotency-key caller column (design row 6: not built in this release, because its refusal needs a verified on-behalf-of subject that does not exist yet; the handlers PR says so), `auth/` (read only), `.github/workflows/`, `go.mod`/`go.sum`, `engine/store_change_feed*.go`, `cmd/cleat-worker/changes_route.go`, and the in-memory test stores beyond what a compile error forces.
- **Review phases** read and think: they start no container and run nothing (parent CONTRACT.md, "Review phases").
- **Time:** the implementation phase has a hard limit of 180 minutes. Use this child's own cut order, and never cut a test this contract does not mark cuttable.
