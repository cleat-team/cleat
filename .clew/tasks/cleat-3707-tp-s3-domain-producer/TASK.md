cleat#4543 slice S3: a workflow's `record_event` writes the domain stream, with its run id, on its own hash chain; reads of the old form stop returning workflow events

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/auditlog/host_functions.go` (`recordEvent` only), `plugins/auditlog/chain_store.go` (the insert statement's `run_id` only), `plugins/auditlog/queue.go` (the `chainEvent` built at about line 262, naming `access`), new and changed tests in `plugins/auditlog/`, `docs/reference/audit-log.md`, one `changelog.d/` fragment and `scripts/skip-ledger.d/` fragments. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after BOTH cleat-3707-tp-s2a-audit-readers-both-streams AND cleat-3707-tp-s2b-tombstone-and-cleatctl-both-heads (S2 parts A and B) has merged: if that is not on your base, stop and say so: the task was started too early.**

## Why this task exists

`docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736; **read it IN FULL first: its section 1 question table, sections 4 to 9, and its own list of what is UNMEASURED in section 10**) is the design; this is its slice **S3, the producer, and the last audit slice**. The ordering rule of its section 9 is the whole reason for the sequence S1, S2 (A, B), S3: **no slice writes a `domain` row before every statement that reads, verifies, exports or deletes the audit chain is stream-aware.** S1 made the schema and the statements stream-aware, S2 made the readers, the retention loop, the tombstone and `cleatctl audit` stream-aware, and **this PR is the first to write a `domain` row in production.** From here a revert must run in the opposite order (S3, then S2, then S1): say that in the PR body. **This PR also makes the documented break of the design's section 4.2 take effect:** a read that does not select the domain stream stops returning workflow events written after the split. Its changelog fragment and the reference page name all of it.

**The maintainer's answers to the design's questions (2026-12-03; binding; where this task and the design disagree on a row the answer below wins, and the PR says where):** rows 1 to 8 as the design recommends (one table with a `stream` column; per-filter default stream; `/audit/verify` walks both chains; `/audit/export` one chain per call; the cursor carries its stream; old `workflow:record_event` rows stay in the access chain; `run_id` column filled from `cc.RunID`); rows 12 to 17 as written (read-logging level is `all` or `writes_only`, **the default is `all`**, the operator floor is seeded `writes_only`, an operator's request is always recorded); rows 20, 23 and 24 as written (retention model: floor and ceiling for three windows, a non-zero retention flag is the default ceiling); **retention is PER TENANT ONLY in 0.7.0: rows 21 and 22 (per definition) are deferred, so build nothing per definition**; row 28: a per-(tenant, arm) cutoff record, **not tamper-evident, and the documents say so plainly**; row 9: the domain stream's own retention is the plugin-wide `domain_retention_days`, **default 90 days**.

**Row 8 is SHARED with the attested-actor design and is NOT built here:** there is no `actor` column on any audit table until the attested-actor slice S2 (cleat#4514) has merged, `user_id` keeps `cc.WorkflowID`, and #4550's plaintext `details` is not copied, moved or re-hashed by this task (the stream is not part of what is encrypted, and `metadata` is hashed exactly as today). If a step seems to need an `actor`, stop and say so under "Not done".

## Background (READ at `develop`; S1, S2a and S2b must be merged on your base; confirm each place and say in the PR what differs)

- `plugins/auditlog/host_functions.go`: `recordEvent` (about line 153-280) builds `ce := chainEvent{tenantID, method: workflowEventMethod, path: input.EventType, userID: cc.WorkflowID, metadata: details}` (about 199-205), derives a deterministic id (`recordEventDeterministicID` about 283, `recordEventStepID` about 323) so a replay can ask "did attempt one commit?", and on `errAlreadyRecorded` checks the stored path (`selectStoredPathSQL`, about line 48: `WHERE tenant_id = $1 AND id = $2`, **stream-agnostic on purpose**: the id is unique per tenant). `RegisterHostFunctions` (72). `cc.RunID` is "not yet distinct from WorkflowID" today (`plugin/host_helpers.go` about 42-45): they are equal only because of that.
- `plugins/auditlog/queue.go` `appendEvent` (about 250-268) builds the `chainEvent` for the middleware's rows; `chain_store.go` `insertChainedSQL` (186) lists the columns, `appendOnce` (248) is the single append path and its retry check (about 281: `SELECT 1 FROM audit_events WHERE tenant_id = $1 AND id = $2`).
- **S1 and S2 already did** (so do not redo): the `stream` and `run_id` columns, the head key `(tenant_id, stream)`, `chainEvent.stream`, `ensureHead`/`headsSeen` keyed on `(tenant, stream)`, every reader's stream predicate, the Down step that refuses once a `domain` row exists, retention per stream, the cursor's legacy phase for the pre-split `workflow:record_event` rows. Read the merged code before you write a line.
- **The row hash does not cover `stream` or `run_id`** (`chainRecord`, `chain.go` about 52-67; the test vectors pin it). `stream` is covered by position (each stream is its own chain); **`run_id` is an indexed convenience column that the hash does not cover** (DERIVED): someone with database write access could change it without a verify finding. Say that plainly in the reference page, and **report it under a "Findings for the maintainers" heading in the PR body** (hashing it would change the pinned format). **Do NOT build a hash change and do NOT file an issue**: the finding is information, not a decision for this task.
- Open work in these files (re-check at your start with `gh pr list --state open`): cleat#4550 (`record_event` details stored in the clear under payload encryption: `metadata`), cleat#4514 (an `actor` on these rows: **not here**), cleat#3894 (more chain appends).

**The dialect rule.** The audit tables exist on PostgreSQL, MySQL and SQL Server (READ `plugins/auditlog/migrations.go`: each version has `Up`, `UpMySQL` and `UpMSSQL`), so every change is made and tested on all three. **Locally you run PostgreSQL only (one container); the MySQL and SQL Server tests are run by the pull request's CI jobs: the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green and you have read its result.** **Before pushing any test over `registeredBackends` or a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (CLAUDE.md rule 1; this has recurred six times). Run `scripts/check-skips.sh` and the pinned lint before the first push.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4543".)

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Write each test, then falsify it: apply the stated mutant to your working tree, run only that test with a short `-timeout`, watch it go red, read WHY (a red for an unrelated reason proves nothing), and restore.** The PR body has the mutant table with the red test names.

**What to build, in this order (commit and PUSH after each item):**
1. **The producer.** `recordEvent` sets `stream: domain` and `run_id` from `cc.RunID` on its `chainEvent`; `user_id` keeps `cc.WorkflowID`; the middleware's rows name `access` explicitly (no reliance on the default); `insertChainedSQL` writes `run_id` (null for access rows). **The retry check in `appendOnce` and `selectStoredPathSQL` stay stream-agnostic** (the id is unique per tenant): a replay of a step that recorded its event BEFORE this release finds the old access row and succeeds, and writes no second row. **`record_event`'s input and output do not change; so no ABI, SDK or generated-client change is expected: READ `host_functions.go`'s input struct and the `ABI.md` entry, run `scripts/check-generated-plugin-clients.sh` and `scripts/sdk-host-call-coverage.py`, and say what each printed (UNMEASURED if you cannot run one).**
2. **Tests**, each with the mutant named (the rule above: write it, falsify it, read the red):
   - (a) *`record_event` writes a domain row with its run id on the domain chain, and the access chain gets none of it;* both chains verify. **Mutant: leave `stream` as `access`: red.**
   - (b) *The middleware's rows stay `access`.* **Mutant: set `domain` on the queue's rows: red.**
   - (c) *Two chains, two locks (MEASURED on PostgreSQL):* hold one transaction on a tenant's `domain` head lock (`FOR UPDATE`), run an access append for the same tenant, and show it completes (bounded by a short timeout) while the domain lock is held; the design says this effect is UNMEASURED (its sections 4.6 and 10), this test is the first measurement and says so. **Mutant: `lockHeadSQL` keyed on the tenant alone: the access append blocks: red.**
   - (d) *A replay across the upgrade:* an access row written by the old producer for a step's deterministic id, then the same step run again through `recordEvent`: success, no second row, no domain row. **Mutant: make the retry check stream-specific: the insert collides on the id: red.**
   - (e) *A run that straddles the split reads whole through `GET /audit/events?run_id=`:* a pre-split `workflow:record_event` row (in the access chain) and a post-split one (domain) come back in one paged read. **Mutant: drop S2's legacy phase: red.**
   - (f) *`/audit/verify` with no parameter is clean for both chains after interleaved HTTP and `record_event` traffic for one tenant.*
   - (g) *The break, pinned:* a `path=` or `user_id=` read with no `stream` no longer returns a post-split workflow event, and the same read with `stream=domain` does. **Mutant: default every read to the domain stream or to both: red.**
   - (h) *Cross-tenant known-positive:* a tenant's domain rows are invisible to another tenant.
   - (i) *Down step:* with a domain row written by `recordEvent`, the migration's Down refuses (S1 built the guard; this is the first test that reaches it with a real producer).
3. **Existing tests that assert the old behaviour** (`record_event_test.go`, `workflow_event_method_test.go`, `events_a_runs_audit_trail_is_read_completely_and_in_chain_order_test.go`, the worker tests that assert on every recorded request: cleat#3739): change each ONLY where it asserts a read that the break changes, and **list every changed test and why in the PR body**; never loosen an assertion to make it pass.
4. **Documents.** `docs/reference/audit-log.md`: the two streams, which routes read which by default, the break in full (what stops being returned, and that `stream=domain&<same filter>` is the replacement), that rows before the split stay in the access chain and are read by the legacy phase, that `run_id` is not covered by the row hash, retention per stream, and **what is NOT recorded** (unchanged: a retention sweep writes no audit row). Every claim READ, MEASURED or UNMEASURED. `scripts/check-doc-consistency.sh` must pass. **The changelog fragment names the break and says S3 is the release that changes what a read returns.**

**Not for this task:** `actor` (cleat#4514's slice S2 owns it and the shared question, row 8); #4550's encryption of `metadata`; the read-logging policy and per-tenant retention; batching appends (the design's row 30: it needs a measurement this task does not run); a change to the hash.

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
