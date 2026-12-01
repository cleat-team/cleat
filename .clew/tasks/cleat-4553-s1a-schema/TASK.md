cleat#4553 (PostgreSQL only): slice 1a: the PostgreSQL schema (tables, switch, epoch, enable/disable, tenant drop)

The first of five PostgreSQL-only tasks that build the change feed. It adds the schema and nothing that writes to it.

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

**Deliverable: one PR to `develop`** (`Refs #4553`; milestone 0.7.0): **the first half of the design's slice 1, PostgreSQL only: the schema.** One new migration, the functions that switch the feed on and off, the tenant drop, and the tests that show the schema is safe. **No trigger is created and nothing writes a feed row in this PR** (the triggers and the digest writers are the next task, `cleat-4553-s1b-triggers`, which builds on this schema): with this PR merged the feed tables exist, are empty, and nothing changes for any run.

**What to build** (the design's sections 4, 5, 6, 8 and 10 are the specification; read them first):
1. **One new PostgreSQL migration** (next free number at your head) that creates: the outbox table `workflow_changes` with the row the design's section 5 defines (per-run `change_seq`, `state_version` from the column cleat#4552 added, `status`, `run_created_at` and `changed_at`, the position `xid xid8` and `seq bigint identity`, `kind`, `state` as a copy); the per-database **switch** (off) with its `enabled` value and the **epoch** (section 4: what it contains on PostgreSQL and how it is generated); the **per-tenant low-water mark table** and the **head table** that sections 5 and 6 name (read what each is for; if the design names more tables than these, create them all and say which); **the digest column the sealed-state writers will fill** (`query_state_digest` on the table the design names: the next task writes it, this migration only adds it, nullable, and an existing row stays valid with it NULL: **show that on a database that already holds sealed runs**); **row-level security on each new table**; and **no foreign key to the run** (a feed row outlives its run).
2. **The enable and disable functions** (section 10): enabling takes the exclusive advisory-lock form, **waits for every in-flight writer, flips `enabled` and generates a new epoch**; disabling also bumps the epoch. Name them as the design does; if the design names an admin function for it, use that name. **Say how a database administrator calls them and what privilege that takes** (READ and MEASURED as the application role and as a superuser).
3. **A new `CREATE OR REPLACE FUNCTION admin.drop_tenant`** that **starts from migration 005's body** (not 001's: the design's section 5 says why; read both and confirm), and deletes the tenant's rows in all the feed tables after `workflow_instances`, emitting no tombstones for a drop (Q15). **Test:** drop a tenant that has runs and feed rows (insert feed rows by SQL: no trigger exists yet); the drop succeeds and leaves zero rows in every feed table for that tenant, and **another tenant's rows are untouched**.
4. **Tests**, all on PostgreSQL, red-then-green by the mutation rule:
   - **the migration set still applies as a non-superuser on a role-less cluster** (the rule above), on a cluster you started and proved role-less; say what it printed;
   - **forward-only:** the migration applies on a database that already holds runs and sealed state; the new tables are empty, the switch is off, and the existing engine tests touching the changed tables pass whole (`go test ./engine/ -count=1`);
   - **row-level security on every new table, cross-tenant known-positive:** a principal of tenant B reads nothing of tenant A's rows in each table, and the same read as tenant A shows them;
   - **enable and disable:** the epoch changes on each; two enables in a row; the switch reads off after disable; **enable waits for an in-flight writer** (hold a transaction that holds the shared advisory lock, issue the enable, show it blocks until the writer commits, then that the epoch changed: this is the design's "mixed configuration" case, here built with an explicit lock holder since no trigger exists yet);
   - **the drop test** above.
5. **Docs:** a short section where the design says documentation changes (read section 10), and one `changelog.d` fragment saying what an operator sees (new empty tables, nothing else).

**Out of scope:** triggers, the digest writers, the reseal list, any producer test (next task); the read method and route (slice 2); the sweeper (slice 3); `wait` (slice 4); every other dialect.

**Which files:** the new PostgreSQL migration, the tests, `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4553-s1a-schema.md` fragment.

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

