cleat#4553 (PostgreSQL only): slice 1b: the PostgreSQL producer (triggers, coalescing, digest writers, reseal list)

The second of five PostgreSQL-only tasks that build the change feed. It makes the database write the feed, with the switch off by default.

## The issue: #4553, A durable, resumable change feed of published query state per definition

**Problem.** When cleat's list API can't serve a read (joins with app data, full-text search, reporting, an ordering the API lacks), the app builds its own projection. Today nothing tells it reliably what changed. The prior-auth app's first pass:
- updated its projection from each update's own result, guarded by a sequence number;
- started a repair thread for each failed write (bounded to 16), and ran a full reconcile at startup.

The fault suite still found a hole: a dead API leaves the projection behind until something repairs it. The second pass narrowed the projection to the review queue (oldest first, not-in filter, which cleat can't serve: #4541). It still needs a reconcile and has a ghost-row residual.

**Checked:** event-triggers (`/api/events/publish`, `/api/events/subscriptions`) routes published events *to start workflows*. `/events/{stream_id}/stream` is token streaming. Neither is a feed of state changes.

**Proposal.** `GET /api/workflows/changes?def_name=<d>&after=<cursor>&limit=<n>`:
- returns `[{run_id, state_version, status, created_at, state}]` in commit order, plus a `next` cursor;
- offers long-poll (`wait=30s`) or SSE;
- **semantics:** at least once, ordered per run, resumable from any retained cursor. A consumer keeps `(run_id, state_version)` and ignores older versions, so a projection is idempotent by construction. The feed's retention is a setting, and if a cursor is too old the consumer gets a `410` and resyncs from the list.
- **sealed payloads:** the feed returns decrypted state to an authorized key, the same as `/query`.

**Why it matters.** It turns "cleat can't serve this read" from a second store the app must keep consistent into a derived store that's correct by construction. It's also what a search index, an analytics sink or a cache would want. Depends on `state_version` (#4552).

**Removes from the prior-auth app:** the repair threads, `reconcile`, and the ghost-row handling. The queue table would be fed by the feed.


## For this task

**This is a PostgreSQL-only build, decided by a maintainer on 2026-12-01: "build PostgreSQL first, working and tested."** SQL Server (the design's slice 0 and every SQL Server half) and MySQL (the counter) are **not** in this build; whether to add them in 0.7.0 is decided later. So: **no file under `migrations/mssql/`, `migrations/mysql/`, or any dialect-specific store file other than PostgreSQL's**, and **nothing in this task may need a MySQL or SQL Server container**. Where the design describes the other dialects, read it for context and implement only the PostgreSQL half; where a repository guard would require a change in another dialect, **that is a finding: stop and say so in the PR body under "Not done"** (a draft PR); do not add a file in another dialect to satisfy it.

**The design is the specification: `docs/design/change-feed.md` on `develop`** (it merged as cleat#4681; if it is not on your base, stop: the task was started too early). It is a proposal that says nothing in it was measured: **you are the first to run any of it. Every behaviour you rely on that the design marks INFERRED or "not measured" is UNMEASURED until your PR shows the command and its output.** Read the whole document first, then the parts named below. Where this task and the design disagree, **this task wins and the PR says where**. Where the code at your head disagrees with a READ in the design (the design was written at `12b949a5`), the code wins: say what differs.

**The working decisions for this build (the design's own recommended answers to its Questions):** the feed row carries both the run's creation time and a separate `changed_at` (Q1); triggers, not explicit inserts (Q2); every status change emits except `ready`<->`running`, and the two are not collapsed (Q4); the sealed-state digest, not a redundant row per sealed segment (Q5); the consumer rule is on `change_seq`, and a deletion is applied unconditionally (Q6); the PostgreSQL timeline is kept in the epoch and the restore runbook documents `reset-epoch` (Q8); the retention default is 7 days **as a proposal, not derived from a measurement** (Q9); one per-database switch, off at first (Q10); no read-only key scope in v1 (Q11); audit metadata on the route (Q12); a sharded worker is refused in v1 (Q13); a tenant drop emits tombstones and deletes the feed tables after `workflow_instances`, with no suppression flag (Q15); the `tiers.yaml` tier is tier 2 until slice 4 is measured (Q16). **If you believe one of these is wrong, say so in the PR body with the evidence and build the recommended answer anyway.**

**Rules specific to this feature:**
- **Never print or log a sealed state, a plaintext state, a key or a digest key.** A test asserts what a response or log contains, not what it should hide, by checking for the sentinel it planted.
- **The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created** (managed PostgreSQL is a supported target). The test for that (`engine/the_migration_set_applies_without_a_superuser_test.go`) passes **vacuously** on a shared cluster where an earlier test created the role: run it on a cluster you started yourself, one that you proved role-less first (`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'cleat!_%' ESCAPE '!'` prints 0), and say what it printed. A new migration that grants to or alters ownership for that role must guard it as `001_schema.sql` does for the function-ownership block (it catches `insufficient_privilege OR undefined_object`).
- **A migration is forward-only and applied databases record each file's checksum.** Take the next free PostgreSQL migration number at your head, run the repository's migration-number and migration-version guards, and **never edit an applied migration file**.
- **Row-level security on every new table, as the design's section 8 says, and a cross-tenant known-positive test:** a principal of tenant B reads nothing of tenant A's feed, and the same test as tenant A shows the data (so the refusal is not a broken fixture).
- **The skip ledger.** Every test written for one dialect is run once with only that dialect's DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit. **Mutation:** each guard you add is mutated once (drop one trigger; remove one clause) and the named test goes red for that reason, shown in the PR body.
- **Containers.** One PostgreSQL container at a time, as the rules below say. A test that needs a second connection to the same database uses the same container. Tests that measure a stall or a race (a long transaction holding the cursor back) need the real database and take time: say how long each took, and do not shorten a sleep to make a test pass.

**Deliverable: one PR to `develop`** (`Refs #4553`; milestone 0.7.0): **the second half of the design's slice 1, PostgreSQL only: the producer.** The triggers that write a feed row, the coalescing, the digest in every sealed-state writer, the reseal list, and the tests that show every path emits exactly what it should. It starts only after `cleat-4553-s1a-schema` has merged: **the feed tables, the switch (off), the epoch, the enable and disable functions and the digest column are on your base; if they are not, stop.**

**What to build** (the design's sections 4, 5 and 10 are the specification; read them first):
1. **A migration for the triggers** (next free number; the schema is the previous task's, so this one adds only trigger functions and triggers, and **a second migration for a table or column only if you find the schema is missing something: say what and why in the PR body**). The triggers are schema-qualified in their bodies (section 5: `admin.drop_tenant` is `SECURITY DEFINER` with `search_path = pg_catalog`, so an unqualified name fails there): `AFTER INSERT ON workflow_payloads` (create), `AFTER UPDATE OF status ON workflow_leases` and `AFTER UPDATE OF query_state ON workflow_payloads` (change), `AFTER DELETE ON workflow_payloads` (tombstone). **Read the table definitions and the writers at your head** (`engine/store_lifecycle.go`, `engine/store_admin.go`, the finalize and publish paths) and confirm where each trigger belongs; if the design's placement does not hold at your head (a column moved, a writer bypasses the table), that is a finding: say what, and fix the placement. **An emitting trigger reads `enabled` under the transaction-scoped shared advisory lock, after the transition test; claims and heartbeats take no lock and emit nothing** (section 10). **Coalesce**: one row per transaction that changes a run (section 5, option (a)): read the design's rule and how the head row records the last emitting transaction (`pg_current_xact_id()`).
2. **The digest, and the Go side of it.** The sealed `query_state` writers on the PostgreSQL store (`PublishQueryState`, finalize, `writeErrorPayload`, and **every other writer you find: search, do not trust the list**) write `query_state_digest`; the per-tenant HMAC key derivation lives with the sealing code (section 5). A writer that omits it costs a redundant row only. **Key rotation:** `cleatctl reseal-payloads` enumerates its tables explicitly: **add the feed's copy of sealed state to it**, with a test. Read `cmd/cleatctl/` and the test around `resealpayloads_sensitive_tables.go` first.
3. **Tests**, all on PostgreSQL, red-then-green by the mutation rule:
   - **every producer path emits exactly one row per transaction that changes a run:** admin force-fail and force-complete, parent-close terminate, finalize, publish, create, retention delete (find each writer by reading the code, and say how you found it: the design's census command is `git grep -n -i -E 'truncate|session_replication_role' -- engine cmd migrations | grep -v _test`, which the design says was never run: run it and say what it printed); the finalize row is `(done, new state)`;
   - **claims and heartbeats emit nothing**; an **unchanged** state emits none (plaintext, and sealed with a digest);
   - **known-positive for the digest:** a raw statement that writes a changed sealed state **without** the digest still emits a row, and so does one that writes a **stale digest** bound to the previous ciphertext;
   - **the retention-delete tombstone has `def_name`**, through the cascade (the design says this test settles an INFERRED point about the order PostgreSQL fires the cascades: say what you saw);
   - **concurrent publish, finalize, force-fail and retention delete on one run over many rounds:** no deadlock and `change_seq` strictly increasing (state the number of rounds);
   - **a writer that read "off" holds its transaction, the enable is issued, the enable waits for it, and the epoch changes** (section 10), now with the real triggers;
   - **cross-tenant known-positive** for the rows the triggers write;
   - **whether `AFTER UPDATE OF status` fires when `status` is absent from the `SET` list on the PostgreSQL version the tests run** (the design lists this as INFERRED from the documentation): measure and say what you saw;
   - **the reseal test** above, and **the tenant drop with triggers installed** (the previous task's test, rerun as it stands: a drop of a tenant with runs and feed rows still succeeds and leaves nothing);
   - **the migration set still applies as a non-superuser on a role-less cluster** (the rule above).
4. **No behaviour change with the switch off, MEASURED:** the existing engine tests that touch the changed tables pass whole (`go test ./engine/ -count=1`), and what the triggers cost on a non-emitting update: **a number with the command**, or UNMEASURED with the reason (the design's section 9 lists this as unmeasured; a rough before and after of 10 000 claims on one container is enough, and say plainly that it is rough).

5. **Fix the two switch functions the schema task left open: a NEW migration** (the next free number at your head; **never edit migration 014 or any applied migration**: the migration set is forward-only and applied databases record each file's checksum). It redeclares the feed's two switch functions that migration 014 created (the enable and the disable function: read 014 for their exact names), with `CREATE OR REPLACE`, so that **a zero-row `UPDATE ... RETURNING epoch INTO v_epoch` raises (`IF NOT FOUND THEN RAISE EXCEPTION ...`) instead of returning NULL with the epoch unchanged.** (READ in 014 at your head, and confirm: in both functions the epoch is read back with `EXECUTE 'UPDATE ... RETURNING epoch' INTO v_epoch` and the function then truncates the feed tables and returns `v_epoch`. An `UPDATE` that matches no row is not an error in PL/pgSQL, so if the one-row meta table has been emptied, a call truncates the feed, commits, and returns NULL with the epoch unchanged, and every consumer's cursor then stays valid against a feed that has lost its rows. Nothing in the schema task creates that state, so this is defense in depth; both review readers raised it.) **If your trigger migration already redeclares these functions, fold the change into it; otherwise a separate small migration file.** The new migration's header comment says plainly that migration 014's comment about what a later trigger needs (the one in `grant_core_tables_to_tenant_role`) stated a consequence about code that did not exist yet and was not labelled, and says here what the label is (INFERRED, or MEASURED by a named test of this task if your trigger tests settle it). **State in the migration comment and the PR body that 014 is on `develop` only and that no release contains it** (READ it: at your head, `git tag --contains` and `git branch -r --contains` on the commit that added 014 name no tag and no release branch; say what they printed).
   - **Test (PostgreSQL):** put a sentinel row in each feed table, delete the meta row, call **both** functions, and assert that **each raises** (the SQLSTATE and message you chose) **and that the feed tables still hold their sentinel rows** (the call must not have truncated them). Then restore the meta row and show that both functions still work and change the epoch.
   - **Mutant:** drop the `IF NOT FOUND` check from one function at a time, run the test, show it red, and read **why** it is red (the call returned NULL and the sentinel rows are gone, not an unrelated failure); restore it and show the unmutated run green after the mutant run.

**If you run out of room, say so rather than loop:** a test you did not get to goes under "Not done" in the PR body, named, with what you would do for it. A PR that lists three honest "Not done" tests is a result; a fourth review round on an unmarked claim is not.

**Out of scope:** the read method and route (slice 2), the sweeper and `410` (slice 3), `wait` (slice 4), SSE, every other dialect. The switch stays **off**: nothing in this PR turns it on except the previous task's enable function, called by tests.

**Which files:** the trigger migration, the small migration of item 5, the PostgreSQL store files that write sealed state, `cmd/cleatctl/` (the reseal list), the tests, `scripts/skip-ledger.d/` fragments, `docs/` only where the design says a statement must change, and one `changelog.d/cleat-4553-s1b-triggers.md` fragment.

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

