# Contract: cleat-4514-caller-store-interface: `engine.Caller`, the optional `CallerRecordingStore` interface, the delivery fields, and ShardedStore forwarding (foundation for item 4 of the parent)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` in full first: section 1, rows 2, 3, 4 and 7. Read the section "The caller's representation" below: the caller is a `string` holding JSON text, everywhere. This child is the small shared foundation the three dialect children fan out from. It defines types and an interface and implements them on no real store. Estimate: about 50 minutes (planner's judgement, UNMEASURED).

## What this child delivers (exact surface; the siblings code against it)

In a NEW file `engine/caller.go`:

```go
// Caller is the authenticated subject the edge resolved for a request (design row 4): key:<id>, operator:<id>, the OAuth session's subject, or workflow:<run id> for a run-to-run delivery.
type Caller struct {
    Subject string
}

// Document returns the TEXT of the JSON document recorded on the request row and copied, unchanged, onto the history event: {"sub":"<subject>"}.
// It returns "" when Subject is empty, which every store writes as a NULL column and every reader returns as "". It also returns "" for a subject containing a NUL
// byte, which neither a PostgreSQL text column nor a jsonb string can hold (no caller is recorded, rather than the request failing).
func (c Caller) Document() string

// CallerRecordingStore is implemented by a store that records the caller of an update or a signal at admission (design rows 2 and 3).
// It is asserted at the handler, as SignalIdempotencyStore is. A store without it behaves as today and records no caller.
// caller is an opaque JSON document's text (Caller.Document()); "" records no caller, and the row is then the same as the plain method's (a NULL column).
type CallerRecordingStore interface {
    // CreateUpdateRequestWithCaller is CreateUpdateRequest plus the caller, and it returns the request id the store made (for the audit join, design row 7).
    CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (requestID string, err error)
    // DeliverSignalReceiptWithCaller is DeliverSignalReceipt plus the caller. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor.
    DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error)
}
```

`Document()` marshals the subject with `encoding/json`, so a subject containing `"` or `\` is escaped. The output is compact and has exactly one key.

Field additions:
- `UpdateRequestInfo.Caller string` with tag `json:"-"` (`engine/store_types.go` about :749): `""` when the row has none.
- `SignalDelivery.Caller string` with tag `json:"-"` (`engine/store_interface.go` about :18): `""` when the row has none.
- `SignalReceipt.SignalID int64` (`engine/signal_forward.go` about :24; the struct has no JSON tags at 307cec13): the `workflow_signals` surrogate key of the row the delivery inserted, which identifies the delivery for the audit join. It is 0 on a `Replay` and from any store or path that does not fill it. Its doc comment says which paths fill it (the `WithCaller` path of each real store, filled by the dialect children).

Neither delivery field may change any existing JSON: READ where `UpdateRequestInfo` and `SignalDelivery` are marshalled, including toward the guest, and say so in the PR. Exposing the caller to a guest is S2's job, not this DAG's.

`engine/sharded_store.go`: `ShardedStore` implements `CallerRecordingStore` by routing exactly as its plain twins do. `CreateUpdateRequestWithCaller` follows `CreateUpdateRequest`'s routing (about :1792). `DeliverSignalReceiptWithCaller` follows `DeliverSignalReceipt`'s `onHolder` (about :823). On the chosen shard:
- When the shard's store implements `CallerRecordingStore`, it forwards.
- When it does not, the fallback is **exactly `DeliverSignalReceipt`'s own three arms**, in its order: `SignalReceiptStore` (which keeps `DeliveredTo`/`Forwarded`), then `SignalIdempotencyStore` for a keyed delivery, then `DeliverSignal`. Factor the per-shard body of `DeliverSignalReceipt` into one unexported function both methods call, so the two cannot drift. No caller is recorded on the fallback. For an update, the fallback is the plain `CreateUpdateRequest`, and the returned request id is `""`; its doc comment says so.

A test-only helper for the dialect children, in a new `engine/caller_recording_helpers_test.go`:

```go
// callerRoundTripStore is the slice of a store the shared round trip needs.
type callerRoundTripStore interface {
    CallerRecordingStore
    GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error)
    PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error)
}

// assertCallerRoundTrip writes one update and one signal WITH a caller, and one of each WITHOUT, on workflowID (a running workflow the caller created in ctx's tenant). It asserts:
// the request id it returned is the one GetPendingUpdateRequests reports; the caller read back equals the string written, compared byte for byte (the column is a text type on every
// dialect); the plain writes read back ""; and SignalID is non-zero on the WithCaller delivery. The caller it writes is a document whose keys jsonb would reorder, {"sub":"x","obo":"y"},
// so a dialect child that chose jsonb by mistake goes red here.
func assertCallerRoundTrip(t *testing.T, ctx context.Context, store callerRoundTripStore, workflowID string)
```

Use the method signatures as they are at your head, and adjust the helper if they differ (a Deviation). The helper gets a known-positive in this child: a test over a small in-file fake implementing `callerRoundTripStore`. A correct fake passes; a fake that drops the caller makes `assertCallerRoundTrip` fail; a fake that re-encodes the document (decode into a map and marshal again) makes it fail too. Verify each by running the helper against the fake through a sub-`testing.T` or an equivalent, and assert that it reported failure. This keeps the helper used (no `unused` lint finding) and proves it can disagree.

Tests in this child (each falsified):
- `Document()`: `{"sub":"key:abc"}` exactly. An empty subject gives `""`. A subject with `"` round-trips through `json.Unmarshal`. A subject with a NUL byte gives `""`. Mutant: build the document with `fmt.Sprintf` without escaping → red.
- ShardedStore forwarding, over fake shard stores: one implementing `CallerRecordingStore`, which receives the caller; one implementing `SignalReceiptStore` but not `CallerRecordingStore`, whose receipt keeps `DeliveredTo`/`Forwarded` from its own `DeliverSignalReceipt` and carries no `SignalID`; one implementing neither, which gets `DeliverSignal`. Mutants, each red: forward to the plain method always (the caller is lost); fall back straight to `DeliverSignal` (the second fake's `Forwarded` is lost).
- The helper's known-positives above.

No real store implements the interface in this child. Do NOT add a compile-time `var _ CallerRecordingStore = (*XStore)(nil)` assertion anywhere: it would turn the companion guard's mutant into a compile error. Do NOT add the "every real store implements it" companion: it belongs to `cleat-4514-caller-poll-sites`, which runs after every dialect child.

## Files

New `engine/caller.go`, `engine/store_types.go` (the one field), `engine/store_interface.go` (the one field), `engine/signal_forward.go` (the one field), `engine/sharded_store.go` (the two forwarding methods and the factored per-shard body), new `engine/caller_recording_helpers_test.go`, and new `engine/caller_test.go` / `engine/sharded_caller_test.go`. `engine/signal_forward.go` and the new files are beyond the parent's file list. That is a Deviation: `SignalReceipt` lives there, and new files collide with nothing.

## Coupling

- `cleat-4514-caller-event-key`: LOOSE. Disjoint files. The pair runs side by side because nothing either makes is used by the other until `cleat-4514-caller-poll-sites`.
- `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: TIGHT. They implement this interface, fill these fields and call this helper. The edge serialises them.
- `cleat-4514-caller-poll-sites`: TIGHT, edge. It reads the delivery fields at the poll sites and asserts the interface in the companion guard.
- `cleat-4514-caller-handlers`: TIGHT, edge. It asserts the interface at the handlers and builds `engine.Caller`.

## Cut order

Nothing here is cuttable: every sibling depends on it.

## The caller's representation (settled in decomposition review round 1; binding on every child)

The caller is a JSON document, `{"sub":"<subject>"}` in 0.7.0. **Everywhere in this DAG it is a Go `string` holding the document's TEXT**: `engine.Caller.Document() string`, the `CallerRecordingStore` parameter `caller string`, `UpdateRequestInfo.Caller string`, `SignalDelivery.Caller string`, `EventRecord.Caller string`, `CompactedEvent.Caller string`. `""` means "no caller". Nothing in the engine decodes it (design row 8: a later `obo` or claim inside the same value must verify without a second read-side release). **Inside any JSON container it is a JSON STRING, never a nested object**: the event payload key is `"caller":"{\"sub\":\"x\"}"`, and the compacted event's key is the same shape. Never `json.RawMessage`, never `map[string]any`, never a struct.

Why (READ at `develop` 307cec13, decomposition review round 1): on PostgreSQL `event_history.payload` and `compaction_state` are `jsonb` (`migrations/postgres/001_schema.sql`, about :528 for the second). Verification recomputes each checksum from the DECODED record (`computeEventChecksum`, `engine/store_promises.go` about :607, which hashes `eventRecordToPayload(rec)`), and `sortedJSONMarshal` sorts top-level keys only (its own comment, `engine/store_events.go` about :690). jsonb does not keep object key order (PostgreSQL's documented behaviour; UNMEASURED until `cleat-4514-caller-event-key` measures it), so a nested `{"sub":"x","obo":"y"}` would read back as `{"obo": "y", "sub": "x"}` and fail verification whenever encryption is off. A jsonb STRING keeps its characters; only its escaping may differ, and that cannot move the checksum, because the checksum is recomputed over the decoded Go string. **MySQL has the same hazard in one of the two places** (added in decomposition review round 2): `workflow_instances.compaction_state` is a MySQL `json` column (`migrations/mysql/001_schema.sql` about :354), and MySQL's JSON type also normalises object key order (MySQL's documented behaviour; UNMEASURED here), while MySQL's `event_history.payload` is `longtext` and keeps bytes; SQL Server keeps both as `nvarchar(max)`. The string form covers every case. So a MySQL CI red under a mutant that makes `CompactedEvent.Caller` a nested object is EXPECTED, not a surprise.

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
