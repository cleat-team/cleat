cleat#4543: audit-log slice 1: GET /audit/events takes run_id and user_id filters and a seq cursor

`GET /audit/events` cannot return one workflow run's audit trail: there is no `run_id` filter, a `user_id` filter is silently ignored, and there is no way to page. This task adds those three, in the chain's own order, as the first and independent slice of the audit-log redesign that a maintainer agreed on the issue. It is a change to one handler, its tests and its reference page.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4543`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4543" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **`GET /audit/events` gets a `run_id` filter (a run's audit trail), a `user_id` filter that is applied and no longer silently ignored, and a cursor in the chain's own order, so that a client can read a run's events completely and page through them.** This is the first, independently shippable slice of #4543.

**Read first:** the issue #4543 and **the design comment** https://github.com/cleat-team/cleat/issues/4543#issuecomment-7243141932 (agreed by a maintainer on 2026-11-28; this text does not repeat the argument), then `plugins/auditlog/routes.go` (`handleQueryEvents`), `plugins/auditlog/export_routes.go` and `export.go` (the export's cursor is the precedent), `plugins/auditlog/host_functions.go` (how `record_event` writes a row), `plugins/auditlog/chain_store.go`, and `docs/reference/audit-log.md` (the sections on field reuse, chain order, the export and the consequence for anything that selects by time).

**What the endpoint does today (READ at `develop` 96eefcf5; confirm each line at your head and say in the PR what differs):**
- `handleQueryEvents` builds one query over `audit_events` for the caller's tenant (`WHERE tenant_id = $1`), with the optional filters `method`, `path`, `status`, `from`, `to`, and `limit` (default 100, at most 1,000), ordered `ORDER BY timestamp DESC`, and answers a bare JSON array.
- **A query parameter it does not know is ignored.** **`user_id` is one of them: `GET /audit/events?user_id=X` answers every event of the tenant** (the issue measured it). A malformed `status`, `from` or `to` is also ignored, and `docs/reference/audit-log.md` says so for `from` and `to`.
- A workflow's `record_event` row has `method` = `workflow:record_event`, `path` = the event type, `user_id` = the workflow's run id and `metadata` = its details (`host_functions.go`; the reference says the marker cannot be forged over HTTP). **There is no `run_id` column**, and a run's events are today read as `method=workflow:record_event&user_id=<run id>`, which the reference does not give as the way to read a run's trail.
- **Chain order is not timestamp order** (the reference says so, in "Chain order is not timestamp order"): the chain is ordered by `seq`, and a row retried after its request finished has an earlier timestamp and a later `seq`. The export's cursor is by `seq`. **So a cursor on this endpoint must be on `seq`, not on the timestamp.**

**What to build** (READ each place first):
1. **`run_id=<id>`:** returns exactly the `workflow:record_event` rows whose `user_id` is that run id, for the caller's tenant. It combines with the other filters. **Read how `host_functions.go` stores the run id, and say in the PR whether the `user_id` column is always the run id for those rows.** A `run_id` that matches nothing answers an empty array, not an error. Do not add a column or a migration.
2. **`user_id=<id>`:** an exact-match filter on the `user_id` column, applied. **Say in the docs what `user_id` holds on each kind of row** (a request row: who authenticated the request, `key:<key id>` and so on; a workflow row: the run id). Do **not** change how an unknown parameter, or a malformed `status`, `from` or `to`, is treated: that stays as the reference documents it. **List those three in the PR body as the same class of silently ignored input, for a maintainer to decide; do not fix them here.**
3. **The cursor, in chain order.** Add `seq` to each returned event, and a cursor so that a client can page. **Read the export's cursor** (`export.go`, `export_routes.go`: its format, how it is made and checked, what a bad one does) **and reuse its form unless you find a reason it does not fit: say which you did and why.** The order of the answer becomes **`seq` descending** (the chain's order, newest first, as today's default reads), where it is `timestamp` descending now. **That changes the order of rows whose timestamp and `seq` disagree (a retried event): say so in the PR body, in the docs and in the changelog fragment.** A cursor that does not decode or does not belong to the tenant is a `400`. **Keep the response a bare JSON array unless you find a reason it cannot carry a cursor**: the next cursor goes in a response header (the author reads the repository's conventions for a header name and follows them; say which). **Do not break a client that sends none of the new parameters: its answer keeps its shape, and gains `seq` as a field.**
4. **Every dialect.** The handler uses `p.dialect` and `plugin.LimitClause` and is tested on PostgreSQL, MySQL and SQL Server (READ the neighbouring tests: `audit_rows_are_scoped_to_their_tenant_test.go`, `..._mssql_test.go`, the MySQL tests). **Write the new queries dialect-neutral** (no `OFFSET` pagination, no dialect-only syntax: keyset on `seq`), and say which constructs you checked. **Run the new tests once with only the PostgreSQL DSN set and read the skip names; MySQL and SQL Server run in the pull request's CI jobs (`Test MySQL`, `Test SQL Server`): quote each job's line and its skip names in the PR body, and do not call a dialect passing before its job has run.**
5. **Docs:** `docs/reference/audit-log.md`: the new parameters, "a run's audit trail" (`run_id`), what `user_id` holds on each row, the cursor and the `seq` order, and the one-sentence consequence for the order change. One changelog fragment, `section: changed`, as `changelog.d/README.md` says.

**The tests (write each, then falsify each: remove the change or apply the stated mutant, watch it go red, read why).** They run against a real store, as the neighbouring tests do (use `registeredBackends`); **tenant isolation is part of every one of them: a second tenant with the same run id and events must never appear.**
- **`run_id`:** two runs, three events each, plus ordinary request rows: `run_id=A` returns exactly A's three events, no request rows, none of B's; combined with `path=<event type>` it narrows. **Known-positive for the old behaviour: run the same request without your change and show it returns everything.** Mutant: drop the `run_id` clause.
- **`user_id`:** a request row with a known `user_id` and workflow rows: `user_id=X` returns only X's rows. Mutant: drop the `user_id` clause (this is the issue's measured defect).
- **Cross-tenant known-positive:** tenant B asking for tenant A's run id gets an empty array, and tenant A asking gets its rows (so the refusal is not a broken fixture).
- **The cursor:** 250 events, `limit=100`: three pages, every event exactly once, in `seq` descending order, the last page short, no cursor after the last. **Include rows with the same timestamp and rows whose `seq` order disagrees with their timestamp order** (insert them so), and show that a cursor on the timestamp would repeat or skip one (the mutant: page by `timestamp`; this test must go red for that reason). A cursor combined with `run_id`/`method` keeps the filter. A bad cursor and another tenant's cursor are `400`. A request with no new parameter keeps today's `limit` rules (default 100, at most 1,000).
- **Order:** the answer of a request with no new parameter is in `seq` descending order; **a test pins it, named as the change.**

**Before the first push:** the whole-package runs of `plugins/auditlog` (and what imports it) with no DSN set, then once with only the PostgreSQL DSN and the skip names read; add the 4-line `scripts/skip-ledger.d/` fragment for each new dialect-bound test in the same commit; `scripts/check-skips.sh` and the tree-scanning guards; the pinned lint; `scripts/check-plan-references.py` if the docs name plan sections.

**What the PR body must say:** the READ items above with `file:line`; the order change; the three ignored inputs that stay as they are; per dialect what ran (PostgreSQL by you, MySQL and SQL Server by CI, each with its line); and **what is not in this slice.**

**NOT in this slice (each a later change, named in the PR body as not done):**
- **separating the domain event log from the HTTP access log into two chains** (the main fix of the design comment; it needs its own design pass);
- **read logging as a per-tenant setting with an operator floor** (and the shared floor and ceiling question with the retention issue #3707);
- **an attested actor for `record_event`, and an `actor` field (#4514);**
- **read-after-write for the asynchronous writer** (a flush option, or documenting it beyond what the reference already says);
- **batching appends**, and any measurement of the access log's cost to reads;
- any new column, migration or index (if the new filters need an index to be usable, say so with a query plan and leave the index to a follow-up, unless a plan on a 100,000-row tenant shows the filter unusable: then add the smallest index as its own migration and say why);
- the handling of an unknown parameter or a malformed `status`, `from` or `to`.

**Which files:** `plugins/auditlog/routes.go` (and a helper file if the cursor needs one), the tests, `docs/reference/audit-log.md`, one changelog fragment, and `scripts/skip-ledger.d/` fragments.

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

