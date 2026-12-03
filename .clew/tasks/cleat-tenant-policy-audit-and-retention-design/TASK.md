cleat #4543, #3707: design document: a tenant's policy over audit read logging and workflow retention, and the audit log's split into a domain stream and an access log (cleat#4543 and cleat#3707, designed together)

A design document for the maintainers to read and decide on. It changes no behaviour and adds one file under `docs/design/`. The questions a maintainer must answer, each with a recommended answer, are the first lines of the document.

## For this task

**Serial hold, first line: this task adds ONE new file under `docs/design/` and changes nothing else, so it conflicts with no code task and may run beside any. If you find another open pull request that adds a design document for the audit log or for retention, stop and say so in your result. The code tasks this document feeds (the audit stream split, a per-tenant retention setting, the change feed's sweeper) do not start before it has merged and a maintainer has answered its questions: say so in the document.**

**Deliverable: one PR to `develop` that adds `docs/design/tenant-policy-audit-and-retention.md`** (`Refs #4543` and `Refs #3707` on lines of their own, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4543" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a DESIGN: it changes no behaviour.**

**Why one document for two issues.** The maintainers' design comment on #4543 (2026-11-28 17:36, "Design direction for 0.7.0") says the per-tenant read-logging policy "is the same floor/ceiling question #3707 raises for retention. Design the two together." Read both issues and EVERY comment on both before anything else. The comment on #4543 states the direction already agreed: **(1)** separate the domain event log (`record_event` rows from workflows) from the HTTP access log, **each with its own chain**; **(2)** read logging in the access log is a **per-tenant setting bounded by an operator floor** (a tenant may log more than the minimum, never less), not a worker-wide switch; **(3)** make access logging cheaper only if a measurement shows it costs reads something (batching several appends under one head lock is the candidate). **Do not re-open what is agreed; design it.** What is NOT agreed, and is yours to recommend, is below.

**Read first (READ, and confirm each at your head; the paths are where to start, not a list to trust):**
- The two issues and all their comments, and the merged slice of #4543: PR #4724 (`GET /audit/events` takes `run_id` and `user_id` and pages by `seq`) and its changelog fragment and docs.
- `plugins/auditlog/` (`middleware.go` what is recorded and what is skipped; `chain_store.go` and `chain.go` the chain, the head-row lock `lockHeadSQL` and the append path; `queue.go` and `background.go` the asynchronous writer and its buffer, `buffer_full`; `chain_retention.go` the audit log's own retention and its recorded floor (`floor_seq`, `floor_hash`); `routes.go`, `export.go`, `export_routes.go` the read routes; `host_functions.go` `record_event`; `migrations.go` which dialects have which tables), `docs/reference/audit-log.md` (including its "What is not recorded" section, added by #3715).
- Tenant settings: `engine/tenant_settings.go` (`TenantSettings`, `ClampToCeiling` and its comment that retention needs the opposite comparison), `engine/store_tenant_settings_write.go` (how a setting is written and revised), `cmd/cleat-worker/api_admin.go` (the retention preview and the sweep route).
- Retention today: `cmd/cleat-worker/setup.go` (`retentionLoop`, `runRetentionSweepAt`, `retentionOfOtherTenants`), the three worker flags (`--retention-days`, `--completed-workflow-retention-days`, `--dead-letter-retention-days`), `docs/reference/worker-config.md` and PR #3712's description (the sweep covers every tenant a worker serves; **when workers run different flags, the shortest wins for every tenant**), `engine/retention_preview.go`.
- Who may set what: `auth/` (operator and tenant scopes), `docs/reference/multi-tenancy.md`, `docs/explanation/security-model.md`.

**The decisions to take (each a section with options, a recommendation and tests; every one is a row in the questions table):**
1. **The audit split (agreed in direction): how.** The domain stream and the access log each with its own chain: one table with a stream column and two head rows, or two tables; what `/audit/verify`, `/audit/export` and `/audit/events` address (a `stream` parameter? two routes?); what happens to the rows already written (the `workflow:record_event` rows in the access chain: stay, move, or read as a union); the `actor` and `run_id` columns on a domain event (the run id in its own column: #4543's proposal 3; the actor arrives with the attested-actor design, so say what this document leaves for it); the MySQL and SQL Server tables (READ which dialects have the plugin's tables); the migration's rollback; the cost on the hot path. **The other design document, `docs/design/attested-actor.md` (written by a parallel task), decides the same column (what `actor` on a `record_event` row means, and #4550's plaintext `details` under encryption): state your recommended answer to that shared question and mark it SHARED in the questions table, so a maintainer answers it once.**
2. **Per-tenant read logging bounded by an operator floor: the shape.** What a "read logging level" is (all reads, none, a list of route classes, a sampling?), where it is stored (a tenant setting column, a per-tenant plugin row), how the operator's floor is expressed (a worker flag, a database setting), how the floor and the tenant value combine (the tenant may only log MORE), and **what happens on a worker serving several tenants** (the issue says a worker-wide flag is wrong there) and **when workers run different floors** (the shortest-wins problem of retention again: say whether the same rule is acceptable here).
3. **Retention per tenant (#3707): direction.** Floor, ceiling or both; the issue says the setting is per tenant, **the maintainers' planning for 0.7.0 says per definition: READ both (the milestone's description and the issues) and recommend, with the consequence for the sweep, which today deletes by run age across a tenant**; where it lives; who may set it (the operator, the tenant's key, both within bounds); whether the operator's flags become defaults rather than rules (and what "shortest wins across workers" becomes); what the admin retention preview reports.
4. **Does a sweep leave a record (the question #3707's comment puts to whoever designs this: decision D73)?** The three options on the issue (nothing; a summary event on the tenant's chain, which needs a cross-tenant append path through the audit plugin that does not exist; a floor recorded with the deletion, as the audit chain does for its own retention) with the facts READ about each, and a recommendation.
5. **Cost and measurement.** What is measured about the audit writer today (`buffer_full`, the 1,000-slot queue, the 1 s enqueue wait, one head-row lock per tenant): READ it; **what measurement would justify batching appends, with the threshold**, written as UNMEASURED with the command; and the read-after-write question (#4543 item 4: documented behaviour or a flush/"wait for" option).
6. **Slicing:** the audit stream split, the read-logging policy, the per-tenant retention setting and the change feed's sweeper (design `docs/design/change-feed.md` section 6, slice 3) share the retention loop in `cmd/cleat-worker/setup.go` and the audit plugin: **state which slices must be serial and which can run in parallel, with the files**.

**The document's shape (the model is `docs/design/change-feed.md`, PR #4681: read it first, and follow its form).**
1. **First lines:** the title, `**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.`, the date and the commit the code was read at, and then, BEFORE anything else, **"Questions a maintainer must answer"**: a numbered table, one row per question, each with **the recommended answer in one sentence** and a pointer to the section that argues it. A maintainer who reads only this table must be able to decide. **Every open question in the document is in that table, with a recommendation; a question with no recommendation is a defect.**
2. **"What happens today":** facts, each labelled **READ** (a place: file and line, or the issue and its comment, or a measurement already on an issue, with the commit), **DERIVED** (worked out from READ facts, not run), **INFERRED** (reasoned from documentation or from how something is built, not run) or **UNMEASURED** (not settled, with the command or test that would settle it). **Every claim carries one of the four labels, and a claim you could not label is not made.** Do not state a mechanism you did not read.
3. **One section per decision:** the options (at least two, with what each costs in files, guards, migrations and rollback), the recommendation and why, and **the test that would show each choice right or wrong**, each with the mutant or known-positive that would turn it red.
4. **Slicing into pull requests, smallest first, each reversible:** for each slice, the files it touches (READ them), the guards it trips (READ which guards exist for those files: the repository has tree-scanning guards, a skip ledger, an ABI document and generated adapters; name the ones that apply), its dependency on the other slices, **and its serial conflicts with the other open work in the same files** (say which open pull requests or issues touch them).
5. **"Not measured, and what would measure it"** as the last section: every INFERRED and UNMEASURED item, each with a command or test.
**No code, no migration, no test, no change to any file but the one new document** (and, only if `docs/` has an index that lists the other design documents, one line there: READ whether it does; the change-feed document's PR added no index line). **No container, no build, no benchmark:** a measurement you would want is written down as UNMEASURED with the command, not run. **Do not make the decision: recommend it, with the reasoning, and leave it to the maintainers.**

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading the issues and the code, estimate the total in the plan and CUT to fit 120 minutes** in this order: the questions table and the "what happens today" facts first, then the decisions in the order the issue lists them, then slicing, then "not measured"; say what you cut and mark it UNMEASURED in the document. **Commit and PUSH the document after each section**, so a stopped phase loses at most one. **Before the first push run `scripts/check-doc-consistency.sh`, the repository's markdown and link checks and the whole-tree guards that scan `docs/`** (READ `CLAUDE.md` and the CI workflow for which exist), and say what they printed.

**What the PR body must say:** the questions table (copied, so a reviewer reads the decisions without opening the file); what you read and at which commit; every UNMEASURED item and the command that would settle it; **which code tasks this document feeds, and that none of them starts before a maintainer has answered the questions**.

**Not in this task (each named in the PR body as not done):** any code, migration or test; the attested actor (#4514: its own design, which this one must not pre-empt: say what this document needs from it); #4550 (`record_event` details stored in the clear under payload encryption: READ it and say whether the split's design must account for it); the change feed's sweeper itself (cleat#4553); batching appends (only if measured).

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

