cleat#4518 S4: the `eventstore` host functions — `read`, then `append` with a dedup token inside `appendOnce`'s own transaction, and a sweep for the token rows

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/eventstore/migrations.go` (a new plugin migration Version 5, three dialects), `plugins/eventstore/host_functions.go` (new: `read`, `append`, the tenant helper and the token), `plugins/eventstore/routes.go` (`appendOnce` and `isRetryableAppendError` only), `plugins/eventstore/queries.go` (the token statements, the quota read, the sweep statement), `plugins/eventstore/background.go` (one sweep statement in the existing Run), new tests in `plugins/eventstore/`, `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (two lines), `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4518 S2 (the tenant helper and the kvstore reads) AND cleat#4518 S3 (the kvstore dedup table and writes) has merged: if that is not on your base, stop and say so: the task was started too early.** **This slice copies S2's helper and S3's dedup shape; if either is absent from your base, that is the same stop condition.**

**No CORE migration is taken by this task.** The dedup table is a PLUGIN migration (`plugin.Migration{Version: N}` in `plugins/eventstore/migrations.go`; Versions 1–4 exist, so take **5**) and the plugin's versions are its own; `migrations/postgres|mysql|mssql/` are NOT touched. READ the file at your head and take the next free Version.

## The design and the owner's answers (binding)

**`docs/design/workflow-callable-storage.md` (merged, cleat#4762; READ section 4 for the read/write shapes, section 5 IN FULL — especially 5.2, 5.4, 5.5, 5.6, 5.7 and 5.8's item 6 — plus rows 3, 4, 5, 5a, 5b, 5c, 6, 7, 7a, 7c, 8a, 11, 12, 13, 14, 14a, and section 11's S4 row).** **The owner answered the table on 2026-12-04:** row 5 the encoded cap is **32 KiB** (a `read` RESPONSE and an `append` REQUEST are both measured after marshalling); 5a an over-cap single event returns `too_large: true` with its `size`, never a truncated body; 5b a page is at most **100 items** AND an encoded byte budget below the cap, whichever comes first, with a `next` cursor; 5c stream ids at most **255 UTF-8 bytes**, refused before any statement on every dialect; 6 `read` is `Idempotent: true, SameValueOnReplay: false`; 7/7a/7c the token rules below; 8a token rows kept **30 days**, swept by eventstore's EXISTING background Run (it already sweeps `RetentionDays` across tenants — you add a statement, not a job); 11 the per-tenant quota **100,000 and 256 MiB** checked on `append` (state in the plan what "keys" counts for a stream store — events, or streams — and why); 12 `eventstore` keeps its global `RetentionDays` sweep unchanged; 13 the write rate **50/s per tenant**, with its residual written down if cut; 14 no separate audit row; 14a stored events are plaintext while history seals.

## What exists today (READ at your head; say in the PR what differs)

- `plugins/eventstore/routes.go`: **`appendOnce` OWNS ITS TRANSACTION** — `Begin` at :260, the head upsert/select at :270-284, the insert, a bounded ONE-attempt resync on a PK conflict (:306-330, inside a SAVEPOINT at :289), `Commit` at :341. `isPKConflict` (:26) matches on the error TEXT; `isRetryableAppendError` (:73) returns true for **any** PK conflict; `handleAppend` retries up to `maxAppendAttempts = 32` (:167). **This is design §5.6 and it is the hard part of this slice: a host function cannot add to a transaction it never sees, and a token collision that reached `isPKConflict` would be answered by writing a SECOND event at MAX+1.**
- `plugins/eventstore/queries.go`: the read query (`SELECT sequence, event, created_at FROM event_stream ... ORDER BY sequence ASC`, :151) with its per-dialect `LIMIT`/`TOP` form (:142-154); the head statements (:116-127); the retention delete (:131-135).
- `plugins/eventstore/migrations.go`: `event_stream (tenant_id, stream_id, sequence, event JSONB, created_at)` and `event_stream_head`, Versions 1–4.
- `plugins/eventstore/background.go`: `cleanupInterval` as a `var`, `Run(ctx)` with `AcrossAllTenants` marked INSIDE the sweep (the cleat#2340 lesson) — your token sweep goes here.
- The S3 shape to copy: `plugins/kvstore/host_functions.go` (merged in cleat#4518 S3, PR #4791) — token first with a NULL result, the write, the stored answer, one transaction, the dialect duplicate classifier including SQL Server `2601`, and the empty-`RunID` pin.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** **Estimate the total in the plan.** Build `read` before `append`; the `appendOnce` change is the slice's risk and gets its own commit.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (commit and PUSH after each item):**
1. **The dedup table as plugin Version 5 (three dialects).** `(tenant_id, token)` PRIMARY KEY, `result` JSON NULL, `created_at`; mirror Version 1's type and collation choices; it carries `tenant_id`, so satisfy `engine/every_tenant_id_plugin_table_declares_its_scope_test.go`, `engine/every_registered_plugin_table_matches_the_live_schema_test.go` and `plugin/no_two_plugins_declare_the_same_table_test.go` in the same commit.
2. **The token.** A private function: a namespaced hash of `(tenant, function name, WorkflowID, RunID, guestStepAt(Step))` with its OWN namespace string, as S3's does and as `recordEventStepID` does. **Empty `RunID` means NO dedup** (row 7a): the append proceeds unguarded, documented in the doc comment, pinned by a test.
3. **`read`.** `RegisterTyped` `FuncOptions{Name: "read"}`, `Idempotent: true, SameValueOnReplay: false`. Inputs: `stream_id`, `from_sequence`, `limit`. Refuse a stream id over 255 UTF-8 bytes before any statement (5c). Return events in sequence order with sequence, created_at and the event body; **the page stops at 100 items or when the next encoded entry would cross the byte budget below 32 KiB, whichever comes first, and returns `next`** (5b); an event whose OWN encoded size exceeds the budget comes back as an entry with `too_large: true` and `size`, never a truncated body (5a). Never a value read from another tenant (row 10).
4. **The `appendOnce` change — the slice's core (design §5.6). Those are the ONLY two allowed shapes:** (a) `appendOnce` takes a dedup step to run INSIDE its transaction, or (b) an append-with-token variant sharing the head-lock and insert code. **Requirements, each a test:**
   (i) **The token insert comes BEFORE the head upsert**, in the SAME transaction as the event insert, with the token row first carrying a NULL result and updated with the assigned `sequence` after the insert.
   (ii) **Its error is wrapped in a SENTINEL and checked with `errors.Is` before ANY text match** — so a duplicate token can never reach `isPKConflict` and be answered by writing a second event at MAX+1. A test must reach that path: a token collision returns the STORED sequence, writes NO second event, and leaves `event_stream_head` where it was. Mutant: let the collision reach `isPKConflict`; the test goes red with two events.
   (iii) **`isRetryableAppendError` must return false for the sentinel** (it currently returns true for every PK conflict, and `handleAppend` retries up to `maxAppendAttempts = 32`) — a test drives the predicate directly with the sentinel; the host-function path never enters that loop, and returns the stored result instead.
   (iv) **The head-lock ordering is preserved**: the token insert happens before the head upsert so a duplicate never locks the head row; the existing one-resync-per-attempt behaviour is unchanged for every non-token error.
   (v) A duplicate **rolls the whole transaction back** (its own insert included), then reads the stored result in a FRESH statement and returns it unchanged.
5. **The quota (row 11), checked on `append` before the write**, in ONE statement per dialect (never by reading every row into Go): 100,000 of whatever "keys" means for this store (state it and why) and 256 MiB of stored events per tenant. Over quota is an ERROR, writes nothing and stores no token. The HTTP path is unchanged and NOT quota-checked — say so in "Not done".
6. **The token sweep (row 8a): ONE statement added to the EXISTING `Run` in `background.go`**, deleting token rows older than **30 days**, with `AcrossAllTenants` still marked inside the sweep. Test: a 31-day-old token row is gone, a 29-day-old one kept; two ticks racing are safe.
7. **The write rate (row 13), 50 writes/s per tenant**, on `append` only; state the mechanism and its honest scope (per worker process unless shared state is built) and mark the other UNMEASURED.
8. **Tests and mutants (design 5.8's item 6 is the mandatory one; each mutant `-run` naming only its test, short `-timeout`, reverted and restore-verified):**
   (i) token collision → stored sequence, no second event, head unmoved (mutant: let it reach `isPKConflict` → red with two events);
   (ii) re-execution after commit returns the stored sequence with one event;
   (iii) empty `RunID`: no dedup (mutant: dedup on empty `RunID`, two harness appends collapse into one);
   (iv) concurrent duplicates of one step over several rounds — one event, N identical sequences (mutants: plain-failure on duplicate; drop `2601` from the classifier);
   (v) a `read` page stops on the ENCODED size (mutant: item count only) and an over-cap single event returns `too_large` + `size`;
   (vi) a refused oversize request writes nothing and stores no token (row 7c's append half).
   **How a fault is placed between the plugin's commit and the engine's history record is UNMEASURED (design section 12):** say what you did and what remains unmeasured; do not claim the crash window is closed.
9. **Dialects and isolation (rows 9, 10).** PostgreSQL locally (ONE container, ephemeral port, `docker rm -f -v`, the PR says what you created and that it is gone); MySQL and SQL Server through the PR's CI (DSN-gated). **One cross-tenant known-positive per dialect for `read` AND for `append`.** **Before pushing any dialect-gated test run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit**; run `scripts/check-skips.sh` and the pinned lint before the first push.
10. **THE CENSUS COUPLING:** registering `read` and `append` makes two unbaselined pairs: **add `eventstore/read` and `eventstore/append` to `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` in the same commit** (S5 deletes them when the wrappers land) and quote the census test going green.
11. **A changelog fragment**; the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green.

**What this slice does NOT add:** `kvstore` (S3, merged), SDK wrappers (S5), the docs slice (S6), any core migration, the HTTP routes and SSE, sealing, a `kvstore` TTL. Say so under "Not done".

**Time, and what may be cut.** The implementation phase has a hard limit of 180 minutes; if at ~170 minutes the plan is not through item 8, stop at plan review and cut in THIS order: (7) the write rate — row 13 licenses "no limit in v1" only with its residual written down; then (6)'s concurrent-tick test; then (5) the quota (UNMEASURED, named); then (8)(ii). **Never cut:** the token-before-head ordering, the sentinel + `errors.Is`, the no-second-event test, `isRetryableAppendError` excluding the sentinel, the empty-`RunID` pin, the cross-tenant append known-positive, or the census baseline lines.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
