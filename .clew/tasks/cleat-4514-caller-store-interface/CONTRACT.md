# Contract: cleat-4514-caller-store-interface: `engine.Caller`, the optional `CallerRecordingStore` interface, the delivery fields, and ShardedStore forwarding (foundation for item 4 of the parent)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` in full first: section 1, rows 2, 3, 4 and 7. This child is the small shared foundation the three dialect children fan out from. It defines types and an interface and implements them on no real store. Estimate: about 45 minutes (planner's judgement, UNMEASURED).

## What this child delivers (exact surface; the siblings code against it)

In a NEW file `engine/caller.go`:

```go
// Caller is the authenticated subject the edge resolved for a request (design row 4): key:<id>, operator:<id>, the OAuth session's subject, or workflow:<run id> for a run-to-run delivery.
type Caller struct {
    Subject string
}

// Document returns the JSON document recorded on the request row and copied, unchanged, onto the history event: {"sub":"<subject>"}.
// It returns nil when Subject is empty, which every store reads as "no caller" (a NULL column).
func (c Caller) Document() json.RawMessage

// CallerRecordingStore is implemented by a store that records the caller of an update or a signal at admission (design rows 2 and 3).
// It is asserted at the handler, as SignalIdempotencyStore is. A store without it behaves as today and records no caller.
// caller is an opaque JSON document (Caller.Document()); nil or empty records no caller, and the row is then byte-identical to the plain method's.
type CallerRecordingStore interface {
    // CreateUpdateRequestWithCaller is CreateUpdateRequest plus the caller, and it returns the request id the store made (for the audit join, design row 7).
    CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID string, caller json.RawMessage) (requestID string, err error)
    // DeliverSignalReceiptWithCaller is DeliverSignalReceipt plus the caller. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor.
    DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey string, caller json.RawMessage) (SignalReceipt, error)
}
```

`Document()` marshals the subject with `encoding/json`, so a subject containing `"` or `\` is escaped. The output is compact and has exactly one key.

Field additions, both tagged `json:"-"`. Neither may change any existing JSON: READ where `UpdateRequestInfo` and `SignalDelivery` are marshalled, including toward the guest, and say so in the PR. Exposing the caller to a guest is S2's job, not this DAG's.
- `UpdateRequestInfo.Caller json.RawMessage` (`engine/store_types.go` about :749): nil when the row has none.
- `SignalDelivery.Caller json.RawMessage` (`engine/store_interface.go` about :18): nil when the row has none.
- `SignalReceipt.SignalID int64` (`engine/signal_forward.go` :24): the `workflow_signals` surrogate key of the row the delivery inserted, which identifies the delivery for the audit join. It is 0 on a `Replay` and from any store or path that does not fill it. Its doc comment says which paths fill it (the `WithCaller` path of each real store, filled by the dialect children).

`engine/sharded_store.go`: `ShardedStore` implements `CallerRecordingStore` by routing exactly as its plain twins do. `CreateUpdateRequestWithCaller` follows `CreateUpdateRequest`'s routing (about :1792), and `DeliverSignalReceiptWithCaller` follows `DeliverSignalReceipt`'s `onHolder` (about :823). When the shard's store implements the interface it forwards. When it does not, it falls back to the plain method and records no caller ("behaves as today"). The fallback's request id is `""`, and its doc comment says so.

A test-only helper for the dialect children, in a new `engine/caller_recording_helpers_test.go`:

```go
// callerRoundTripStore is the slice of a store the shared round trip needs.
type callerRoundTripStore interface {
    CallerRecordingStore
    GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error)
    PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error)
}

// assertCallerRoundTrip writes one update and one signal WITH a caller, and one of each WITHOUT, on workflowID (a running workflow the caller created in ctx's tenant). It asserts:
// the request id it returned is the one GetPendingUpdateRequests reports; the caller bytes read back equal the bytes written, compared byte for byte; the plain writes read back nil;
// and SignalID is non-zero on the WithCaller delivery.
func assertCallerRoundTrip(t *testing.T, ctx context.Context, store callerRoundTripStore, workflowID string)
```

Use the method signatures as they are at your head, and adjust the helper if they differ (a Deviation). The helper gets a known-positive in this child: a test over a small in-file fake implementing `callerRoundTripStore`. A correct fake passes, and a fake that drops the caller makes `assertCallerRoundTrip` fail. Verify this by running the helper against the dropping fake through a sub-`testing.T` or an equivalent, and assert that it reported failure. This keeps the helper used (no `unused` lint finding) and proves it can disagree.

Tests in this child (each falsified):
- `Document()`: `{"sub":"key:abc"}` exactly. An empty subject gives nil. A subject with `"` round-trips through `json.Unmarshal`. Mutant: build the document with `fmt.Sprintf` without escaping → red.
- ShardedStore forwarding: over fake shard stores, one implementing the interface and one not. The first receives the caller. The second gets the plain call and returns `""`/a receipt with no `SignalID`. Mutant: forward to the plain method always → red.
- The helper's known-positive above.

No real store implements the interface in this child. Do NOT add a compile-time `var _ CallerRecordingStore = (*XStore)(nil)` assertion anywhere: it would turn the companion guard's mutant into a compile error. Do NOT add the "every real store implements it" companion: it belongs to `cleat-4514-caller-poll-and-handlers`, which runs after every dialect child.

## Files

New `engine/caller.go`, `engine/store_types.go` (the one field), `engine/store_interface.go` (the one field), `engine/signal_forward.go` (the one field), `engine/sharded_store.go` (the two forwarding methods), new `engine/caller_recording_helpers_test.go`, and new `engine/caller_test.go` / `engine/sharded_caller_test.go`. `engine/signal_forward.go` and the two test files are beyond the parent's file list. That is a Deviation: SignalReceipt lives there, and new files collide with nothing.

## Coupling

- `cleat-4514-caller-event-key`: LOOSE. Disjoint files. The pair runs side by side because nothing either makes is used by the other until `cleat-4514-caller-poll-and-handlers`.
- `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: TIGHT. They implement this interface, fill these fields and call this helper. The edge serialises them.
- `cleat-4514-caller-poll-and-handlers`: TIGHT. It asserts the interface at the handlers and reads the fields at the poll sites (transitively serialised through the dialect children, and directly by an edge).

## Cut order

Nothing here is cuttable: every sibling depends on it.

## Rules every child of this DAG inherits (from the parent's CONTRACT.md, binding)

- **Base and target:** current `develop`; ONE PR to `develop`, created READY, with `Refs #4514` on a line of its own and the words "Closes nothing." in the body. Never write a negated closing reference. Use `Closes #N` / `Refs #N`, never `cleat#N`. The branch is `feature/<this child's id>` and nothing else.
- **Every claim about behaviour**, in the PR body, a doc or a code comment, carries READ (read at a named place), MEASURED (command and output in the PR body) or UNMEASURED (say what would measure it). Never upgrade a status that the design (`docs/design/attested-actor.md`) or another PR gave a claim.
- **Every new test is falsified:** apply the stated mutant, run only that test with `-run` and `-timeout 2m`, see it go red FOR THE STATED REASON (not a compile error), restore, verify the restore by content (`git diff` against the commit), re-run green. The PR body lists each mutant, the red test name, why that test went red, and the green re-run. A mutant that no test turns red is reported as a finding.
- **Dialect rule:** every test over `registeredBackends` or one dialect is run once with ONLY the PostgreSQL DSN set, and its skip NAMES are read. Each test that can skip gets a `scripts/skip-ledger.d/` fragment in the same commit (READ that directory's README and one existing fragment for the shape). MySQL and SQL Server halves are UNMEASURED LOCALLY and measured by the PR's CI jobs: say so per test, and do not report done until those jobs have run on your head and you have read the result.
- **Containers:** at most ONE PostgreSQL container, named `cleat-<this child's id>-<random>`, on an ephemeral host port (`-p 127.0.0.1::5432`), removed with `docker rm -f -v` on every exit path. Do not start it if `docker ps` already shows more than one other database container (wait and say so), if `/Users/Shared/localssd/rcownie/DISK-LOW` exists, or if `df -k /System/Volumes/Data` shows under 55 GiB free. If it falls under 50 GiB, remove the container and stop. No MySQL or SQL Server container. The PR body names every container created and confirms each is gone.
- **Shared machine:** never `go clean -cache/-modcache`, never prune, never touch a container you did not create (`ws-cleat-*`, `ws1-*`, `wt*`, `clew-*`). Kill only processes you started, by PID. Run `make wasmtime-archive` once in your worktree before any `go` command. Quote globs (`--include='*.go'`). zsh is interactive and scripts run under bash.
- **Guards before the first push** (a guard not run is UNMEASURED in the body): `gofmt -l`, `go vet` on every package touched, `scripts/check-skips.sh`, the doc-comment guard (`scripts/check-doc-comment-reattachment.py`), `scripts/check-doc-consistency.sh`, and the whole-package tests (no DSN) of every package touched. Check package-level fail events too, as CLAUDE.md "Is this result real?" describes. Migration children also run `scripts/check_migration_numbers.py`, `scripts/check-migration-versions.sh` and `scripts/check-postgres-migration-citations.py`.
- **Changelog:** only `cleat-4514-caller-poll-and-handlers` adds the `changelog.d/` fragment. Every other child puts `no-changelog: part of #4514; the user-visible change and its fragment land with the poll-and-handlers PR` on a line of its own in its PR body. Never edit `CHANGELOG.md`.
- **Public wording** (CLAUDE.md rule 4); commit trailers as CLAUDE.md names them, contiguous and last. Quote peak memory of any `go test`/build (`/usr/bin/time -l`) or say "not measured".
- **The PR body carries:** the mutant list, every command with its Go version and result line, the per-claim statuses, a "Deviations" section (or "none"), a "Not done" section, and the containers statement.
- **Serial hold:** before starting, run `gh pr list --state open` and check that no PR outside this DAG changes a file in your `## Files`. If one does, stop and say so in your result. Siblings in this DAG own disjoint files (see `## Coupling`).
- **Not for any child:** `ABI.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml`, any SDK, the envelope or accessors (S2), any `obo`/token/key-scope change, `plugins/` (including `plugins/auditlog/` and `record_event`'s `actor`), the caller on start or cancel, the idempotency-key caller column (design row 6), `auth/` (read only), `.github/workflows/`, `go.mod`/`go.sum`, `engine/store_change_feed*.go`, `cmd/cleat-worker/changes_route.go`, and the in-memory test stores beyond what a compile error forces.
- **Review phases** read and think: they start no container and run nothing (parent CONTRACT.md, "Review phases").
- **Time:** the implementation phase has a hard limit of 180 minutes. Use this child's own cut order, and never cut a test this contract does not mark cuttable.
