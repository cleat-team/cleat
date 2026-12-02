cleat#4547: GET /webhooks finds one owner's webhooks: a name_prefix filter and keyset pagination

An app with many subscribers per business owner cannot find one owner's webhooks: names are unique per tenant and the only filter is an exact name, with no paging. This task adds a name-prefix filter and keyset paging to `GET /webhooks`, as a maintainer decided on the issue. It is a change to one handler, its tests and its reference page.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4547`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4547" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **`GET /webhooks` gets an optional `name_prefix` filter and keyset pagination (`limit` and a cursor in a response header), and keeps answering a bare JSON array.** A maintainer decided the shape on the issue: a name prefix filter, not labels; pagination in this same change; **no minimum prefix length**. Read the issue first, and the maintainer's decision comment on it.

**Read first:** `plugins/notifications/routes.go` (`handleListWebhooks`, `webhookNamePattern`, `validWebhookName`, the create and update handlers where a name is validated), `plugins/notifications/migrations.go` (version 8: the unique index on `(tenant_id, name)` for live rows on PostgreSQL; on MySQL the generated column `name_live`; the SQL Server form: read each), the notifications tests that list webhooks and the ones that run on every dialect, and the issue.

**What the endpoint does today (READ at `develop` 7812f17e; confirm each at your head and say in the PR what differs):**
- One filter, an exact `?name=`: a name that could never exist is a `400` (`validWebhookName`), so a typo reads as a typo; the answer is a bare JSON array (empty array when nothing matches); rows are live ones only (`deleted_at IS NULL`); order `created_at DESC`; no limit.
- A webhook's name is `^[a-z0-9][a-z0-9._-]{0,127}$`: lowercase ASCII, digits, `.`, `_`, `-`, so no name that can be written differs only by case (the migration comment explains why: MySQL and SQL Server compare case-insensitively by default and PostgreSQL does not).
- The app that asked names each subscription `<owner>.<12 hex>` and today lists the whole tenant and filters the prefix itself.

**What to build** (READ each place first):
1. **`?name_prefix=<p>`:** returns the live webhooks of the caller's tenant whose name starts with `<p>`; combinable with `limit` and the cursor. **The prefix goes through the same charset check as a name's characters** (a prefix that could contain a character no name can contain is a `400` with a message in the same style as `webhookNameRule`: it may be shorter than a name, and it may end in `.`, `_` or `-`; it must not exceed 128 characters). **The `_` is the only SQL `LIKE` wildcard inside that charset, on all three dialects: a prefix is matched literally.** Do it with an escape character that is outside the charset (`LIKE ... ESCAPE '!'`, escaping `_` and `!` in the prefix; `%` and `[` cannot occur in a checked prefix) **or** a wildcard-free comparison such as `SUBSTRING(name, 1, n) = prefix` or a range): **choose one, say which dialect constructs you checked, and show with a test that a prefix containing `_` does not match a name that differs at that position** (for example prefix `a_b` must not match `axb.1`; known-positive: it matches `a_b.1`). Case: the names are lowercase, and a prefix with an uppercase letter is refused by the charset check, so no collation question arises: **say in the PR body that this is why.**
2. **An EMPTY `name_prefix` (`?name_prefix=`) and the minimum length.** The maintainer set no minimum length. **READ how `?name=` treats an empty value** (`q.Has("name")` then the name check refuses the empty string with a `400`) **and follow it, unless you find a reason not to:** an empty prefix is a `400` (it is a value that is not a prefix of any name, not a short prefix), a one-character prefix is allowed. **State this as a decision in the PR body, with the line you read.** If you choose differently, say why.
3. **`name_prefix` together with `name`:** **READ both and decide, then test it:** the straightforward rule is that both conditions apply (a name that equals `name` and starts with `name_prefix`), and an invalid one of the two is a `400`. If you choose a `400` for the pair, say why. State the decision in the PR body.
4. **Pagination: keyset, not offset; `limit` and a cursor in a RESPONSE HEADER; the body stays a bare JSON array.** `limit`: a positive integer, with a default and a maximum chosen after you read how the repository's other list endpoints do it (`handleWorkflowsList` and the audit-log events endpoint use a default of 100 and a maximum of 1,000: **read them and keep the same numbers unless you find a reason; a non-positive or non-numeric `limit` follows what the neighbouring endpoints do**). The order stays `created_at DESC`, **and `created_at` is not unique, so the sort key is `(created_at, id)`** (a keyset on `created_at` alone repeats or skips rows with an equal timestamp: **write the test that shows it**). The cursor is opaque to the client and bound to the tenant (another tenant's cursor, or one that does not decode, is a `400`). **A request that sends neither `limit` nor a cursor keeps today's answer: every live webhook, in the same order** (decide with the maintainers' decision in mind that "paging in the same PR" does not break an existing caller: say in the PR body whether a default limit would cut the list a client reads today, and **keep the no-parameter answer complete unless you find that the repository's other list endpoints apply a default limit with no parameter**, in which case say which and follow them). **The header name and the cursor format:** one convention across the repository's plugins. **If the pull request for cleat#4543 (the audit-log events cursor) is open or merged, READ its header name and cursor form and follow them; if it is not open, read the existing pagination headers in the repository (`X-Total-Count` on the list endpoints) and the audit-log export's cursor, choose, and say which and why in the PR body so that the other change can follow.** The last page carries no cursor header.
5. **Every dialect.** The handler uses `p.dialect`; the notifications plugin is tested on PostgreSQL, MySQL and SQL Server (READ the neighbouring tests). **Write the new query dialect-neutral** and say which constructs you checked. **Run the new tests once with only the PostgreSQL DSN set and read the skip names; MySQL and SQL Server run in the pull request's CI jobs: quote each job's line and its skip names in the PR body, and do not call a dialect passing before its job has run.**
6. **The index, measured:** the filter is tenant-scoped, so its cost is bounded by that tenant's webhooks (READ `idx_webhook_config_tenant`). **On PostgreSQL, create 1,000 and then 10,000 live webhooks for ONE tenant (and some for another tenant) and show `EXPLAIN (ANALYZE, BUFFERS)` of the prefix query and of the paged query, with the plans and times in the PR body.** Add an index **only if the plan shows it is needed**, as its own migration with a new version (never an edit to an earlier one) and a form for each of the three dialects, **and only then**: PostgreSQL's btree on a text column with a non-C collation cannot serve `LIKE 'p%'` (it needs `text_pattern_ops` or a C collation); MySQL can range-scan `(tenant_id, name_live)` only if the query filters `name_live`, not `name`; SQL Server can seek the filtered index only if the plan matches its predicate with a parameter (UNMEASURED here: say so, do not claim it). **If the plan is a tenant-scoped scan that is fast enough at 10,000, say so and add nothing.**
7. **Docs:** the notifications reference page (find it under `docs/`): `name_prefix`, the empty-prefix rule, `limit` and the cursor header, with an example that lists one owner's webhooks. One changelog fragment, `section: added` (or the section `changelog.d/README.md` gives), that says the response order and shape are unchanged for a request with no new parameter.

**The tests (write each, then falsify each: remove the change or apply the stated mutant, watch it go red, read why).** They run against a real store, as the neighbouring tests do (use `registeredBackends`):
- **Prefix:** webhooks `acme.1`, `acme.2`, `acmex.1`, `beta.1`: `name_prefix=acme.` returns exactly the first two; `name_prefix=acme` returns three. Mutant: drop the clause (red: returns all).
- **Wildcard:** `a_b.1`, `axb.1`: `name_prefix=a_b` returns only `a_b.1`. Mutant: use an unescaped `LIKE`.
- **Refusals:** an empty prefix, an uppercase prefix, a prefix with a character outside the charset, a prefix over 128 characters: each a `400` with the message.
- **With `name`:** the decision of item 3, both cases.
- **Soft-deleted rows never appear:** delete one matching webhook; it is not returned, with the pre-delete known-positive in the same test.
- **Tenant isolation:** tenant B with the same prefix gets none of tenant A's; **known-positive:** tenant A gets its own. Another tenant's cursor is a `400`.
- **Paging:** 250 webhooks, `limit=100`: three pages, every webhook exactly once, in `created_at DESC, id` order, the last page short with no cursor header; **including rows with equal `created_at`** (insert them so; the mutant that pages by `created_at` alone must go red for that reason); with `name_prefix` the filter holds across pages.
- **No parameter:** the answer of a request with no new parameter equals today's, row for row (a test with more webhooks than the default limit if you added a default).

**Before the first push:** the whole-package runs of `plugins/notifications` (and what imports it) with no DSN set, then once with only the PostgreSQL DSN and the skip names read; add the 4-line `scripts/skip-ledger.d/` fragment for each new dialect-bound test in the same commit; `scripts/check-skips.sh` and the tree-scanning guards; the pinned lint; `scripts/check-plan-references.py` if the docs name plan sections.

**What the PR body must say:** the READ items with `file:line`; the decisions of items 2, 3 and 4 with the line each follows; per dialect what ran; the plans of item 6; and **what is not in this change.**

**NOT in this change (each named in the PR body as not done):** labels on a webhook (decided against); any change to what a name may be; pagination of any other endpoint; an index unless item 6 showed one is needed; a total count header.

**Which files:** `plugins/notifications/routes.go` (and a helper file if the cursor needs one), a migration only if item 6 requires it, the tests, the notifications reference page, one changelog fragment, `scripts/skip-ledger.d/` fragments.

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

