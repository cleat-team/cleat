# Contract: cleat-4514-rem-mssql-store: the `caller` column on SQL Server, written at admission and read by the pollers (the SQL Server half of items 4 and 5)

**Parent:** cleat-4514-caller-remaining

Base is current `develop`. Read `docs/design/attested-actor.md` section 1 (rows 2 and 3) and "The caller's representation" in `CONTRACT-cleat-4514-rem-pg-store.md` (binding). **Ready-made input: this child replaces the stranded task `cleat-4514-caller-mssql-store`. READ `/Users/Shared/localssd/rcownie/clew-cleat-agent/work/cleat/task_state/cleat-4514-caller-mssql-store/artifacts/plan.md` and `review-plan-round1-*.md` there (three SHOULD_FIX findings, folded in below); re-read every place at YOUR head.** **This child cannot run its database locally: no SQL Server container on this machine. Every SQL Server test and mutant is UNMEASURED LOCALLY and measured by the PR's CI jobs; do not report done until `multi-db/mssql` AND the required `Tier 1 Gate` job's SQL Server arm have run on your head and you have read their result.** Estimate: about 90 minutes plus CI rounds (planner's judgement, UNMEASURED).

## Consumes (already on `develop`, merged as #4763/#4764 — do not recreate or rename)

`engine.Caller`, `engine.CallerRecordingStore` (both methods, `caller string`), `UpdateRequestInfo.Caller string`, `SignalDelivery.Caller string`, `SignalReceipt.SignalID`, and the test helper `assertCallerRoundTrip`.

## What this child delivers

1. **Migration** `migrations/mssql/<next>_requests_record_their_caller.sql` — `<next>` at YOUR head (023 at `2a5693f1`; re-derive, renumber if taken). Adds a nullable `caller NVARCHAR(MAX) NULL` (a text type; READ the payload column's type in `001_schema.sql` and say whether it matches) to `workflow_update_requests` and `workflow_signals`, no backfill. Guard each table's `ALTER TABLE ... ADD` with `IF COL_LENGTH(N'dbo.<table>', N'caller') IS NULL` as `022_query_state_carries_a_version.sql` does (:11-12), never a bare `ADD`. Use `@pN` placeholders in number order (CLAUDE.md). It cannot be applied locally: read it against 022 and the static guards, and say so.
2. **The SQL Server store implements `CallerRecordingStore`** in `engine/mssql_signals_promises.go` (`DeliverSignalReceipt` :32, `deliverForwardedTx` about :122, `CreateUpdateRequest` :822, `GetPendingUpdateRequests`, `PollSignal` — the INSERTs are each in exactly one place, READ at `a9fd98b3` by the stranded plan's review). Plain methods share the code path with a `""` caller: same SQL effect, NULL column; `""` is SQL NULL, never `N''`. `CreateUpdateRequestWithCaller` returns the request id the store made. `SignalID` is the inserted row's id via `OUTPUT INSERTED.id` (no trigger on either request table, so a bare OUTPUT is sound; READ the precedents `mssql_defer_phase.go:102`, `mssql_lifecycle.go:355`), 0 on a replay. `ErrNoRows` maps the zero-row case as today. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor. No sealing (PostgreSQL only; say so). No `var _ CallerRecordingStore` line and no static conversion anywhere (see tests). Use the existing `nullStr` helper (`engine/store_events.go:191`) for the NULL binding.
3. **Readers** `GetPendingUpdateRequests` and `PollSignal` select the column and set `.Caller` (`""` for NULL; the string as stored, never decoded or re-marshalled).

## Tests (each falsified, the falsification measured by CI; new file `engine/caller_mssql_test.go`, prefix `MSSQLCaller`/`mssqlCaller`; never cut)

- **Round trip through the interface**, `assertCallerRoundTrip` on a real SQL Server store (DSN-gated, ledgered). Mutant: the implementation drops the caller → red. **Every caller-taking call in every test goes through the run-time `callerRoundTripStore` assertion** (review finding: a concrete conversion in ANY test makes the poll-sites child's rename mutant a compile error instead of a test failure). The mutant runs on CI via a throwaway commit (push, read the red and its reason, push the restore, read the green, link both) or is stated UNMEASURED as a finding.
- **The plain path writes NULL** by SQL after a plain write, and **a NULL row reads as `""`** — with the row demonstrably present (the same denominator discipline as the MySQL child: `PollSignal` returns `ok == true`, the update is found by name; the raw inserts supply what the NOT NULL columns require). Mutant covering **BOTH readers** (review finding: the stranded plan mutated only `PollSignal`): select `N''` for the caller in `GetPendingUpdateRequests` too, and show the `update caller:` arm red, or fold both readers into one mutant.
- Name the pre-migration test what it measures (review NIT): an INSERT omitting the column after the migration is the same NULL, so the test is the **NULL-row case**, not "a row written before the migration".

**Review findings folded in (from the stranded task's plan review):**
- **`check-skip-budget.sh` must be fed a WHOLE-package report, never a `-run 'TestMSSQLCaller'`-filtered one**: the script checks every ledger line for the job against the run's skip names, so a filtered report makes ~600 other declarations report "expects N, got 0" and exits 1 for reasons unrelated to the new fragment. Run the whole engine package with ONLY the PostgreSQL DSN set and feed that, or state the local budget check UNMEASURED (CI measures it). No `test-go/engine-tier1` ledger line is needed (that job's SQL Server arm runs the tests against a zero budget).
- The `RowsAffected()==0` / `deliverSignalTx` prose sweep (comment justifications, per CLAUDE.md's stale-prose rule) also hits `deliver_signal_purge_race_test.go`, `mssql_store_test.go` and the PostgreSQL store: name which files the sweep may edit, and do not edit files outside your `## Files` for prose (report the out-of-scope hits in the PR body instead).
- Container preconditions carry the parent's bounds (no start beside more than one other DB container, none under 55 GiB free, remove and stop under 50 GiB), and the PR body carries an operator-steps line (the migration applies during a normal deploy).

## Files

`engine/mssql_signals_promises.go`, `migrations/mssql/<next>_*.sql`, new `engine/caller_mssql_test.go`, skip-ledger fragments named for this child. NOT `engine/mysql_*` (the mysql child), NOT `engine/store_promises.go`/`store_signals.go` (the pg child), NOT `engine/updater.go`/`engine/signaller.go` (the poll-sites child), NOT any doc (the pg child owns the sealed-set docs; the handlers child owns `audit-log.md` and the changelog — name them in "Not done").

## Coupling

- `cleat-4514-rem-pg-store`, `cleat-4514-rem-mysql-store`: MEDIUM. Same interface in disjoint store files and migration directories; they run side by side (no shared file, per-dialect migration numbers, per-child test prefixes).
- `cleat-4514-rem-poll-sites`: TIGHT, edge (its companion guard asserts this store implements the interface, and its row→event tests read this store's readers).
- `cleat-4514-rem-handlers`: LOOSE. Disjoint files; ordered after this child through `cleat-4514-rem-poll-sites`; its HTTP tests run on PostgreSQL.

## Cut order

Nothing is cuttable. If CI cannot run a mutant, see the tests section.

## Rules this child inherits

Same binding rules as `CONTRACT-cleat-4514-rem-pg-store.md`'s "Rules this child inherits" section, with: branch `feature/cleat-4514-rem-mssql-store`; `no-changelog: part of #4514; the user-visible change and its fragment land with the handlers child` on its own line; NO SQL Server or MySQL container locally (a PostgreSQL container only if a mixed-dialect test needs a DSN to not skip — otherwise run no container and say so); migration guards apply; the migration applies as a non-superuser (read against 022 and CI, UNMEASURED locally); hard limit 180 minutes.
