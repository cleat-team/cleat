cleat #4514: design document: who sent each signal and update, and a verified on-behalf-of end-user identity (cleat#4514)

A design document for the maintainers to read and decide on. It changes no behaviour and adds one file under `docs/design/`. The questions a maintainer must answer, each with a recommended answer, are the first lines of the document.

## For this task

**Serial hold, first line: this task adds ONE new file under `docs/design/` and changes nothing else, so it conflicts with no code task and may run beside any. If you find another open pull request that adds a design document for caller attribution or on-behalf-of identity, stop and say so in your result. The code tasks this document feeds do not start before it has merged and a maintainer has answered its questions: say so in the document.**

**Deliverable: one PR to `develop` that adds `docs/design/attested-actor.md`** (`Refs #4514`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4514" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a DESIGN: it changes no behaviour.**

**The problem (issue #4514, read it and every comment first).** Cleat can prove an audit record was not altered, but when a person acts through an application it cannot say WHO acted: the history events `update_received` and `signal_received` carry no caller identity; API-request rows carry the application's service key, the same for every end user; `record_event` rows carry the workflow id as `user_id`. A workflow that enforces "only the reviewer who claimed this request may decide it" checks a field in the payload that the app filled in. The issue proposes two steps: **(1)** record the authenticated caller (an API key id, or an OAuth subject) on every `signal_received` and `update_received` history event, next to the existing request row in the audit log; **(2)** an on-behalf-of identity: an API key can carry an `act_on_behalf` scope, the app forwards the end user's identity-provider token, the worker verifies it against the tenant's configured OIDC issuer (cleat already verifies OIDC per tenant), the verified subject and selected claims are recorded in the history event and the audit row, and the workflow can read them (`h.update_caller()` / `h.UpdateCaller()`).

**Read first (READ, and confirm each at your head; the paths are where to start):**
- The issue; `docs/reference/audit-log.md` and the attribution section PR #4590 added (what is and is not attested TODAY: the document must not contradict it); #4543's design comment (the audit split and `actor` on `record_event`), PR #4724, and issue #4550 (`record_event` details stored in the clear under encryption).
- **How an update or a signal reaches the engine and becomes a history event:** `cmd/cleat-worker/server.go` (the routes for `/update/:name` and signals), `engine/updater.go`, `engine/signaller.go`, `engine/store_events.go` (the event record, its payload column, the per-row checksum chain and how a field is covered by it), `engine/compaction.go` (a history field is mirrored there in both directions), `engine/types.go` (`UpdateRequestInfo`, `SignalDelivery`, `EventRecord`), and the precedent for adding a persisted field to an event: the `UpdateInterruptsWait` marker and its test (`TheMarkerIsInTheChecksumOnlyWhenSetAndSurvivesTheStoreAndCompaction`).
- **What identity cleat knows at the edge:** `auth/` (API keys, scopes, how a key is bound to a tenant, `auth/middleware.go`, the per-tenant OIDC verification), how the request id is created and carried, and `plugins/auditlog/middleware.go` (what it records as `user_id`).
- **What a guest can read:** the host call that delivers an update to its handler (`cleat_poll_update`), the `UpdateRequestInfo` shape that crosses the ABI, `ABI.md`, and the SDK accessor pattern for an existing per-request value; the SDKs are Go, Python, TypeScript, Rust, Java and C#.
- `docs/explanation/security-model.md` and the secrets and sealing documents (a verified claim is personal data: where it is stored, whether it is sealed, how long it is kept).

**The decisions to take (each a section with options, a recommendation and tests; every one is a row in the questions table):**
1. **Step 1: where the authenticated caller is recorded.** Options: a new field on the `update_received` and `signal_received` history events, or only on the audit row with a join key (the request id) from the event. **State what a history field costs: it is part of the per-row checksum chain, so it is a replay and compaction question** (READ the precedent) **and an old-history question** (the maintainers said an older worker meeting a new history is not a concern for now: say so, and say what it would cost later), against what an audit-row-only record cannot do (a workflow reading the caller). What exactly is recorded (key id, OAuth subject, both, the tenant), and for which routes (updates, signals, start, cancel).
2. **Step 2: the trust model.** The `act_on_behalf` scope on an API key (how scopes exist today: READ), the header that carries the end user's token, **how the worker verifies it** (the tenant's OIDC issuer: READ what is configured and verified today; audience, expiry, clock skew, key rotation and caching), what a failure does (401, 403, or the request proceeds as the service key and says so), which claims may be recorded (an allowlist per tenant? a fixed set?), **personal data** (where the claims are stored, whether they are sealed with the payload key, retention) and **what a forged or replayed token can do** (a token captured by the app and reused: say what the design does about it: expiry only, a nonce, a binding to the request).
3. **How a workflow reads the caller.** An accessor on the update's delivery (the handler's argument) or a host call; determinism and replay (the caller must come from the history, never re-read); the ABI and the six SDKs (which need a half each: say it, do not design six halves; say what the Go and Python halves are and what the other four inherit from a generated adapter or need by hand); the name.
4. **Interaction with the other designs:** the audit split and the `actor` field on `record_event` (cleat#4543); what an authorisation check inside a workflow looks like once the caller is verified (an example); the application that does not forward a token (nothing changes). **The other design document, `docs/design/tenant-policy-audit-and-retention.md` (written by a parallel task), decides the same column (what `actor` on a `record_event` row means, and #4550's plaintext `details` under encryption): state your recommended answer to that shared question and mark it SHARED in the questions table, so a maintainer answers it once.**
5. **Slicing:** step 1 alone (if it is worth shipping alone, as the issue says), step 2's verification and recording, the accessor per SDK; **for each slice the files, the guards it trips (an ABI change trips the ABI, parity, stop-site and fixture guards: READ them from the design `docs/design/wait-for-event-update-delivery-spike.md` section 5.5, which lists the eight the last ABI change tripped) and its serial conflicts**: the engine's update and signal files and the history event (the `wait_for_event` change in flight touches the wait path and the generator, READ which of its files overlap), and `plugins/auditlog/` with the audit split.

**The document's shape (the model is `docs/design/change-feed.md`, PR #4681: read it first, and follow its form).**
1. **First lines:** the title, `**Status: Proposal.** A maintainer reads it and decides afterwards. Nothing here is built.`, the date and the commit the code was read at, and then, BEFORE anything else, **"Questions a maintainer must answer"**: a numbered table, one row per question, each with **the recommended answer in one sentence** and a pointer to the section that argues it. A maintainer who reads only this table must be able to decide. **Every open question in the document is in that table, with a recommendation; a question with no recommendation is a defect.**
2. **"What happens today":** facts, each labelled **READ** (a place: file and line, or the issue and its comment, or a measurement already on an issue, with the commit), **DERIVED** (worked out from READ facts, not run), **INFERRED** (reasoned from documentation or from how something is built, not run) or **UNMEASURED** (not settled, with the command or test that would settle it). **Every claim carries one of the four labels, and a claim you could not label is not made.** Do not state a mechanism you did not read.
3. **One section per decision:** the options (at least two, with what each costs in files, guards, migrations and rollback), the recommendation and why, and **the test that would show each choice right or wrong**, each with the mutant or known-positive that would turn it red.
4. **Slicing into pull requests, smallest first, each reversible:** for each slice, the files it touches (READ them), the guards it trips (READ which guards exist for those files: the repository has tree-scanning guards, a skip ledger, an ABI document and generated adapters; name the ones that apply), its dependency on the other slices, **and its serial conflicts with the other open work in the same files** (say which open pull requests or issues touch them).
5. **"Not measured, and what would measure it"** as the last section: every INFERRED and UNMEASURED item, each with a command or test.
**No code, no migration, no test, no change to any file but the one new document** (and, only if `docs/` has an index that lists the other design documents, one line there: READ whether it does; the change-feed document's PR added no index line). **No container, no build, no benchmark:** a measurement you would want is written down as UNMEASURED with the command, not run. **Do not make the decision: recommend it, with the reasoning, and leave it to the maintainers.**

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading the issues and the code, estimate the total in the plan and CUT to fit 120 minutes** in this order: the questions table and the "what happens today" facts first, then the decisions in the order the issue lists them, then slicing, then "not measured"; say what you cut and mark it UNMEASURED in the document. **Commit and PUSH the document after each section**, so a stopped phase loses at most one. **Before the first push run `scripts/check-doc-consistency.sh`, the repository's markdown and link checks and the whole-tree guards that scan `docs/`** (READ `CLAUDE.md` and the CI workflow for which exist), and say what they printed.

**What the PR body must say:** the questions table (copied, so a reviewer reads the decisions without opening the file); what you read and at which commit; every UNMEASURED item and the command that would settle it; **which code tasks this document feeds, and that none of them starts before a maintainer has answered the questions**.

**Not in this task (each named in the PR body as not done):** any code, migration or test; the audit stream split and per-tenant policy (cleat#4543, #3707: their own design, which this one must not pre-empt); an identity provider, a login flow or a session model (cleat verifies a token the app forwards, it does not authenticate end users); any SDK source.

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

