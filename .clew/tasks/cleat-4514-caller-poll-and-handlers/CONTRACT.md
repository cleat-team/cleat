# Contract: cleat-4514-caller-poll-and-handlers: the poll sites copy the row's caller onto the event, the two handlers record the caller and note the audit join; the companion guard, `audit-log.md`, and the changelog (items 6, 7, the rest of 8, and the companion of 4)

**Parent:** cleat-4514-s0-s1-record-the-caller

Read `docs/design/attested-actor.md` in full: section 1, rows 1 to 8 and 16. This child makes the feature visible end to end, and it lands last. Estimate: about 150 minutes (planner's judgement, UNMEASURED), which is why it carries a cut order.

## Consumes

- From `cleat-4514-caller-event-key`: `EventRecord.Caller` (opaque, in the checksum only when set, mirrored in compaction).
- From `cleat-4514-caller-store-interface`: `engine.Caller` and `Document()`, `engine.CallerRecordingStore`, `UpdateRequestInfo.Caller`, `SignalDelivery.Caller`, `SignalReceipt.SignalID`, and ShardedStore forwarding.
- From `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: each real store implements the interface and its readers return `.Caller`.

## What this child delivers

1. **Companion guard (item 4).** `TestEveryRealStoreCanRecordACaller` in a new `engine/caller_every_store_test.go`, mirroring `TestEveryRealStoreCanAbsorbADuplicateSignal` (`engine/signal_idempotency_test.go` about :223). It fails on an empty `registeredBackends` and fails for any real store that does not implement `CallerRecordingStore`. Mutant: remove the interface from one store, by renaming one of its methods in the working tree (not a compile error) → red. Ledger it per dialect.
2. **Poll sites (item 6).** `engine/updater.go` about :181: the `update_received` `Record` gains `Caller: upd.Caller` (before the handler runs). `engine/signaller.go` about :112 in `deliverIfWaiting`: the `signal_received` `Record` gains `Caller: d.Caller` (before `consumeDelivered`, because the event is the only durable copy once the row is consumed). Re-run `grep -n 'EventTypeSignalReceived\|EventTypeUpdateReceived' engine/*.go` at your head and cover every DELIVERY record site. `signaller.go` about :676 (`Op: SignalOpSend`) is the send side and gets no caller. A site left out is a finding in the PR. On replay the caller comes from the event, never from the row.
3. **Run-to-run `workflow:<sending run id>` (item 6 sub-item, CUT FIRST).** READ `signaller.go` about :590 (`s.engine.signalStore.DeliverSignal(...)`). If `signalStore` can be type-asserted to `CallerRecordingStore`, and `DeliverSignalReceiptWithCaller(ctx, target, name, payload, "", Caller{Subject: "workflow:" + <sender run id>}.Document())` has the same delivery semantics as `DeliverSignal` (READ both, including forwarding and the error a missing target gives), use it with the plain call as fallback, and test it. Otherwise put it in "Not done" with what it would cost.
4. **Handlers (item 7)**, in `cmd/cleat-worker/server.go`, only `handleSignal` (about :1688), its helper `deliverSignalWithReceipt` (about :1807), and `handleWorkflowUpdate` (about :2795).
   - Build the caller from `auth.SubjectFromContext(r.Context())`. No subject means no caller, as today. Under `--require-auth=false` it is the OAuth session's own subject (design row 5); READ that `SubjectFromContext` already returns it.
   - If the store asserts `engine.CallerRecordingStore`, use the `WithCaller` method. This covers both the `Idempotency-Key` path and the keyless path, because the interface takes the key. Otherwise keep today's call. There is no 501 case: on-behalf-of is not in this release (say so).
   - Call `auth.NoteAuditMetadata(r.Context(), doc)` once per request with the id: for an update, `{"update_request_id":"<id>"}`; for a signal, `{"signal_id":<id>,"delivered_to":"<run>"}` (omit `signal_id` when 0, for example on a replay). READ (planner, 307cec13): the only non-test callers are `cmd/cleat-worker/api_admin_recovery_key.go:203` and `cmd/cleat-worker/changes_route.go:138`, both on other routes. Confirm at your head that nothing notes earlier on these two routes, because the first note wins. Do not edit `auth/` or `plugins/auditlog/`.
   - The same `Idempotency-Key` sent twice with two different subjects is answered `already`, as today (design row 6, rotation case). Nothing compares callers.
5. **Docs and changelog (item 8).** `docs/reference/audit-log.md`, section "Attribution: who the log says made a request": replace "carry no caller" with what is now true, giving each claim's status. Add one fragment, `changelog.d/4514-record-the-caller.md` (READ `changelog.d/README.md`). If a dialect child cut its docs into "Not done", pick them up here.

## Tests (each falsified; never cut except where marked)

- An HTTP-origin update and an HTTP-origin signal, on a real worker (`cmd/cleat-worker`, PostgreSQL), each produce an event whose `caller` is `{"sub":"<the request's subject>"}`. A handler-side read of `s.history` shows it. Mutant: drop `Caller:` at the poll site → red.
- Replay reads the event, not the row: after the event is recorded, edit the row's `caller` by raw SQL, and the replay is unchanged. Mutant: read the row on replay → red.
- The rotation case: the same signal `Idempotency-Key`, two different key ids, the second answered `already`. Mutant: refuse when the caller differs → red.
- Cross-tenant known-positive: tenant B reads no caller of tenant A's row, seeding the row the policy must EXCLUDE (CLAUDE.md, the known-positive rule).
- The audit metadata carries the request id. Mutant: note before the store call (`""` id) or not at all → red.
- No subject means a NULL caller and an event with no `caller` key (byte-identical to today).
- The run-to-run `workflow:<id>` test, only if item 3 is built.

Database-backed tests run on PostgreSQL locally. Any that iterate `registeredBackends` are UNMEASURED LOCALLY for MySQL and SQL Server and measured by CI; ledger each.

## Files

`engine/updater.go`, `engine/signaller.go`, `cmd/cleat-worker/server.go` (the two handlers and `deliverSignalWithReceipt` only), `docs/reference/audit-log.md`, `changelog.d/4514-record-the-caller.md`, new test files (`engine/caller_every_store_test.go`, `engine/caller_poll_test.go`, `cmd/cleat-worker/caller_*_test.go`), skip-ledger fragments, and any doc a dialect child put in its "Not done".

## Coupling

- `cleat-4514-caller-event-key`: MEDIUM, edge (consumed).
- `cleat-4514-caller-store-interface`: TIGHT, edge (consumed).
- `cleat-4514-caller-postgres-store`, `cleat-4514-caller-mysql-store`, `cleat-4514-caller-mssql-store`: TIGHT, edges (consumed).

## Cut order (if the 180-minute limit nears)

Item 3 (run-to-run, to "Not done"), then the docs of item 5 except the changelog fragment (name them in "Not done"). Never cut the companion guard, the poll-site tests, the replay test, the rotation test or the cross-tenant test.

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
