# Contract: cleat-4514-caller-postgres-store: the `caller` column on PostgreSQL, sealed, written at admission and read by the pollers; `reseal-payloads` and the two schema docs (items 4, 5 and the PostgreSQL half of 8)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` section 1, rows 2, 3 and 16. Estimate: about 120 minutes (planner's judgement, UNMEASURED).

## Consumes (from `cleat-4514-caller-store-interface`)

`engine.Caller`, `engine.CallerRecordingStore` (both methods, exact signatures there), `UpdateRequestInfo.Caller`, `SignalDelivery.Caller`, `SignalReceipt.SignalID`, and the test helper `assertCallerRoundTrip`.

## What this child delivers

1. **Migration** `migrations/postgres/<next>_requests_record_their_caller.sql`, where `<next>` is the next free number at YOUR head (018 at 307cec13). It contains `ALTER TABLE workflow_update_requests ADD COLUMN IF NOT EXISTS caller jsonb NULL;` and the same for `workflow_signals`. Match the payload column's type: READ `001_schema.sql` and how a sealed payload fits the `jsonb` column, and choose the type that holds a sealed value. It writes no UPDATE and no backfill, and it applies as a non-superuser on a cluster where the role `cleat_dispatcher` was never created. READ `013_query_state_carries_a_version.sql` for the shape and whether its FORCE-RLS handling is needed for an ADD COLUMN. If another migration takes the number first, renumber. Run the three migration guards.
2. **`PostgresStore` implements `CallerRecordingStore`.** `CreateUpdateRequestWithCaller` and `DeliverSignalReceiptWithCaller` share the existing code paths. Refactor `CreateUpdateRequest` (`engine/store_promises.go` :321) and `deliverForwardedTx` (`engine/store_signals.go` about :314) so the plain methods pass a nil caller, which keeps them byte-identical to today: the same SQL effect and a NULL column. The request id returned is the one the store made (`newUpdateRequestID`). `SignalID` is the inserted row's id (`RETURNING id`), 0 on a replay.
3. **Sealed like the payload beside it** (design row 16). The caller value is written through `encryptJSONColumnForStorage`, exactly as the payload is in these two writes, and decrypted on read. A nil caller is written as SQL NULL and never sealed.
4. **Readers.** `GetPendingUpdateRequests` (:414) and `PollSignal` (`store_signals.go` :515) select the column and set `.Caller` (nil for NULL). A row written before the migration reads as "no caller". The raw bytes are returned as stored after unsealing: never re-marshalled.
5. **`cmd/cleatctl/resealpayloads.go`** adds the two `caller` columns to its table list, and `cmd/cleatctl/reseal_sensitive_tables_test.go`'s shape is extended to cover them.
6. **Docs:** `docs/explanation/security-model.md` (about :252, the sealed-column list gains the two columns) and `docs/explanation/postgresql-schema.md` (the two `CREATE TABLE` texts gain `caller`). Every sentence added carries READ/MEASURED/UNMEASURED.

## Tests (each falsified; never cut)

- A PostgreSQL round trip through the interface, calling `assertCallerRoundTrip` on a real `PostgresStore`. Mutant: the implementation drops the caller (writes NULL) → red. **Obtain the store's interface by a RUN-TIME assertion** (`s, ok := store.(callerRoundTripStore)`, with `t.Fatalf` naming the type when !ok), never by a static conversion or a `var _ CallerRecordingStore = ...` line. The companion guard's mutant in `cleat-4514-caller-poll-and-handlers` (rename one method) must then be a test failure, not a compile error.
- The plain path is byte-identical: a row written by `CreateUpdateRequest`/`DeliverSignalReceipt` has `caller IS NULL`, and its other columns equal those of a row written before this change. Assert NULL directly with SQL.
- Sealed: with payload encryption on, a raw `SELECT caller::text` shows no plaintext subject, and the store's reader returns the plaintext. Mutant: write it unsealed → red.
- `reseal-payloads` rotates the column. Mutant: drop it from the list → red.
- A pre-migration row (insert with the column NULL by raw SQL, standing in for an old writer) reads as nil `Caller`.
- Forwarded signal: a signal addressed to a run that had continued is inserted on the successor with the caller on the successor's row. READ `deliverForwardedTx` first, and make it a test if it is under 15 minutes; else UNMEASURED.

Each is a PostgreSQL-only test and is ledgered (`scripts/skip-ledger.d/`).

## Files

`migrations/postgres/<next>_*.sql`, `engine/store_promises.go`, `engine/store_signals.go`, `cmd/cleatctl/resealpayloads.go`, `cmd/cleatctl/reseal_sensitive_tables_test.go`, `docs/explanation/security-model.md`, `docs/explanation/postgresql-schema.md`, new `engine/caller_postgres_test.go`, and skip-ledger fragments named for this child.

## Coupling

- `cleat-4514-caller-store-interface`: TIGHT, edge (consumed).
- `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: MEDIUM. They implement the same interface against the same helper, in disjoint store files and migration directories. They run side by side because no file is shared, and the migration numbers are per dialect.
- `cleat-4514-caller-event-key`: LOOSE. Disjoint files. Both may need a PostgreSQL container (the container rule applies).
- `cleat-4514-caller-poll-and-handlers`: TIGHT, edge (it consumes this store).

## Cut order

The forwarded-signal test (mark UNMEASURED), then nothing else. The docs in item 6 are cuttable only as a last resort; name them in "Not done", and the poll-and-handlers child picks them up.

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
