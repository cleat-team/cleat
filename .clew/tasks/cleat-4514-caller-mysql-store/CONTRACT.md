# Contract: cleat-4514-caller-mysql-store: the `caller` column on MySQL, written at admission and read by the pollers (the MySQL half of items 4 and 5 of the parent)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` section 1, rows 2 and 3. **This child cannot run its database locally.** The machine allows one PostgreSQL container and no MySQL one, so every MySQL test is UNMEASURED LOCALLY and measured by the PR's CI job for MySQL. Do not report done until that job has run on your head and you have read its result. Estimate: about 75 minutes (planner's judgement, UNMEASURED).

## Consumes (from `cleat-4514-caller-store-interface`)

`engine.CallerRecordingStore` (both methods, exact signatures there), `UpdateRequestInfo.Caller`, `SignalDelivery.Caller`, `SignalReceipt.SignalID`, and the test helper `assertCallerRoundTrip`.

## What this child delivers

1. **Migration** `migrations/mysql/<next>_requests_record_their_caller.sql`, where `<next>` is the next free number at YOUR head (016 at 307cec13). It adds a nullable `caller` column, `longtext NULL` (the payload column's type, READ in `001_schema.sql`), to `workflow_update_requests` and `workflow_signals`, with no backfill. Read it against `migrations/mysql/014_query_state_carries_a_version.sql` and the static guards, and say so in the PR: it cannot be applied locally. Renumber if another migration lands first. MySQL binds `?` by APPEARANCE: write the placeholders in text order (CLAUDE.md). MySQL has no `ADD COLUMN IF NOT EXISTS` in every supported version: READ how 014 guards re-application.
2. **The MySQL store implements `CallerRecordingStore`** in `engine/mysql_ops.go` (`CreateUpdateRequest` :182, `GetPendingUpdateRequests`) and `engine/mysql_store.go` (`DeliverSignalReceipt` :595, `deliverForwardedTx` about :662, `PollSignal`). The plain methods share the code path with a nil caller and stay byte-identical to today: the same SQL effect and a NULL column. `CreateUpdateRequestWithCaller` returns the request id the store made. `SignalID` is the inserted row's id via `LastInsertId()` (READ how the insert is issued), 0 on a replay. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor. No sealing: payload encryption is PostgreSQL only (READ `docs/explanation/security-model.md` about :252), and the PR says so.
3. **Readers.** `GetPendingUpdateRequests` and `PollSignal` select the column and set `.Caller` (nil for NULL; the bytes as stored, never re-marshalled).

## Tests (each falsified, the falsification measured by CI; never cut)

- A MySQL round trip through the interface, calling `assertCallerRoundTrip` on a real MySQL store (gated on its DSN, ledgered). Mutant: the implementation drops the caller → red. **Obtain the store's interface by a RUN-TIME assertion** (`s, ok := store.(callerRoundTripStore)`, with `t.Fatalf` naming the type when !ok), never by a static conversion or a `var _ CallerRecordingStore = ...` line. The companion guard's mutant in `cleat-4514-caller-poll-and-handlers` (rename one method) must then be a test failure, not a compile error. This mutant cannot be run locally. Push it on a throwaway commit to the PR branch, read the CI job's red and the reason, then push the restore and read the green. The PR body links both runs. If CI cannot be made to run the mutant, state the mutation as UNMEASURED and say so as a finding.
- The plain path writes NULL: assert `caller IS NULL` by SQL after a plain write.
- A row with NULL `caller` reads as nil `Caller`.

## Files

`engine/mysql_ops.go`, `engine/mysql_store.go`, `migrations/mysql/<next>_*.sql`, a new `engine/caller_mysql_test.go`, and skip-ledger fragments named for this child.

## Coupling

- `cleat-4514-caller-store-interface`: TIGHT, edge (consumed).
- `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mssql-store`: MEDIUM. They implement the same interface in disjoint store files and migration directories, so they run side by side.
- `cleat-4514-caller-event-key`: LOOSE, disjoint files.
- `cleat-4514-caller-poll-and-handlers`: TIGHT, edge (it consumes this store, and its companion test asserts it implements the interface).

## Cut order

Nothing is cuttable. If CI cannot run the mutant, see the first test.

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
