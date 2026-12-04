cleat#4543 slice S2 (part A): the audit plugin reads, verifies, exports and sweeps both streams, each stream with its own retention, before anything writes a domain row

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/auditlog/routes.go`, `events_cursor.go`, `verify.go`, `export.go`, `export_routes.go`, `chain_retention.go`, `background.go`, `plugin.go` (the `Config` struct and `Init` default only), new test files in `plugins/auditlog/`, `docs/reference/audit-log.md`, `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat-3707-tp-s1-audit-stream-migration (S1) has merged: if that is not on your base, stop and say so: the task was started too early.** `cmd/cleatctl/`, `auth/` and `cmd/cleat-worker/` are part B's, a separate task that starts after this one merges.

## Why this task exists

`docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736; **read it IN FULL first: its section 1 question table, sections 4 to 9, and its own list of what is UNMEASURED in section 10**) is the design. Its slice **S2** makes every reader of the audit chain stream-aware **before** S3 writes the first `domain` row, because a domain head beside an access head would otherwise make retention silently stop (`expiredPrefixEndOn` would stop at the domain chain's recent `seq 1`) or let the stream-agnostic `DELETE` and floor `UPDATE` reach both chains, and `/audit/verify` would walk two interleaved chains against one head and report a fork on an intact log (the design's section 9). The design's S2 lists seventeen files in five packages and two migrations; that does not fit one task, so **S2 is two PRs: this one (the plugin) and part B (the tombstone, the worker's two admin routes, `cmd/cleatctl`)**. Both must merge before S3. After S1 the schema has `stream` and every statement passes `access`; no `domain` row exists in production, so after this PR alone **every read returns what it returns today**; what changes is verify's response shape and the export checkpoint's new `stream` field, which the changelog fragment names.

**The maintainer's answers to the design's questions (2026-12-03; binding; where this task and the design disagree on a row the answer below wins, and the PR says where):** rows 1 to 8 as the design recommends (one table with a `stream` column; per-filter default stream; `/audit/verify` walks both chains; `/audit/export` one chain per call; the cursor carries its stream; old `workflow:record_event` rows stay in the access chain; `run_id` column filled from `cc.RunID`); rows 12 to 17 as written (read-logging level is `all` or `writes_only`, **the default is `all`**, the operator floor is seeded `writes_only`, an operator's request is always recorded); rows 20, 23 and 24 as written (retention model: floor and ceiling for three windows, a non-zero retention flag is the default ceiling); **retention is PER TENANT ONLY in 0.7.0: rows 21 and 22 (per definition) are deferred, so build nothing per definition**; row 28: a per-(tenant, arm) cutoff record, **not tamper-evident, and the documents say so plainly**; row 9: the domain stream's own retention is the plugin-wide `domain_retention_days`, **default 90 days**.

**Row 8 is SHARED with the attested-actor design and is NOT built here:** there is no `actor` column on any audit table until the attested-actor slice S2 (cleat#4514) has merged, `user_id` keeps `cc.WorkflowID`, and #4550's plaintext `details` is not copied, moved or re-hashed by this task (the stream is not part of what is encrypted, and `metadata` is hashed exactly as today). If a step seems to need an `actor`, stop and say so under "Not done".

## Background (READ at `develop`; S1 must be merged on your base; confirm each place and say in the PR what differs)

- `routes.go` `handleQueryEvents` (about line 41) and `queryEventsPage` (107-209): filters `method`, `path`, `status`, `from`, `to`, `user_id`, `run_id` (only `run_id` adds `method = workflowEventMethod`); two phases, chained (`seq IS NOT NULL`, `seq DESC`) and unchained (`seq IS NULL`).
- `events_cursor.go` (85 lines): the cursor is base64 of `c:<seq>:<tenant>` or `u:<micros>:<id>:<tenant>`; `errEventsCursorOtherTenant` refuses another tenant's. The stream joins the cursor the same way.
- `verify.go`: `VerifyOptions{RetentionDays, Now}` (about 104-112), `ChainReport` (about 70-97), `VerifyChain` (141), `readHead` (180), `verifyOnce` (195-375). `BreakFloorUnexpired` is reported when the floor covers rows younger than `RetentionDays` (about 243-251).
- `export.go`: `ExportOptions` (56), `exportCheckpoint` (92-115: one `HeadSeq`, `FloorSeq`, `FloorHash`, `Events`, `Unchained`), `ExportTenant` (118), the cursor (358-392). `export_routes.go`: `handleExport` (20), `handleVerify` (96-114: `VerifyChain(..., VerifyOptions{RetentionDays: p.config.RetentionDays})`).
- `background.go` `cleanupRetention` (67) computes ONE cutoff from `p.config.RetentionDays` and calls `expiredTenants(ctx, cutoff)` (107, by row age, no stream) then `retainTenant(ctx, tid, cutoff)` per tenant; `chain_retention.go` `retainTenant` (39) deletes a per-tenant `seq` prefix and records `floor_seq`, `floor_hash`, `floor_ts` in the head in the same transaction. `plugin.go` `Config` (about 77-88) has `RetentionDays` (default 90, set in `Init` about 118-119).
- **Who calls the exported functions** (the design's section 2.1; re-derive with BOTH greps, they find different things): `git grep -n -E 'audit_events|audit_chain_heads' -- '*.go' ':!*_test.go' ':!plugins/auditlog/*'` and `git grep -n -E 'auditlog\.(VerifyChain|ChainedTenants|ExportTenant|TenantsWithAuditRows)' -- '*.go' ':!*_test.go' ':!plugins/auditlog/*'`. They are `auth/tenant_drop.go` and `cmd/cleatctl/audit.go`, `audit_export.go`: **part B changes them, so this PR keeps every exported signature compiling for them** (add a field to an options struct, or a new function beside the old; **never** a changed positional parameter).

**The dialect rule.** The audit tables exist on PostgreSQL, MySQL and SQL Server (READ `plugins/auditlog/migrations.go`: each version has `Up`, `UpMySQL` and `UpMSSQL`), so every change is made and tested on all three. **Locally you run PostgreSQL only (one container); the MySQL and SQL Server tests are run by the pull request's CI jobs: the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green and you have read its result.** **Before pushing any test over `registeredBackends` or a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (CLAUDE.md rule 1; this has recurred six times). Run `scripts/check-skips.sh` and the pinned lint before the first push.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4543".) **If the plugin work is not green by minute 120, stop, push a draft PR, and say which items remain.**

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Since no production path writes a `domain` row yet, your tests write them through the real append path (a test-only `chainEvent{stream: "domain"}`, which S1 made possible, or direct SQL where that is the point) and say so.** **Write each test, then falsify it: apply the stated mutant to your working tree, run only that test with a short `-timeout`, watch it go red, read WHY (a red for an unrelated reason proves nothing), and restore.** The PR body has the mutant table with the red test names.

**What to build, in this order (commit and PUSH after each item):**
1. **Retention per (tenant, stream)** (the design's section 4.5; row 9): `Config` gains `DomainRetentionDays` (`json:"domain_retention_days"`, **default 90**, set in `Init` as `RetentionDays` is; read how the plugin's config reaches the docs and the worker so the key is documented where `retention_days` is). `expiredTenants` and `retainTenant` take a stream; `cleanupRetention` loops both streams, each with its own cutoff, and sweeps each tenant's stream with that stream's own head and floor. **Verify takes each stream's own retention**: `VerifyOptions` gains what it needs for a per-stream `RetentionDays` (or the caller passes the right one per stream; say which), so a domain chain with a shorter `domain_retention_days` does not report `BreakFloorUnexpired` on an intact log. Tests: (a) *retention touches one stream:* after `cleanupRetention`, an aged domain row is pruned and the access floor is unchanged (**mutant: call `retainTenant` for `access` only: red**); (b) *each stream verifies against its own retention:* `domain_retention_days` 30, `retention_days` 90, aged rows in both, sweep, verify both: both clean (**mutant: verify the domain stream with `retention_days`: red**); the plugin's `now` hook is how you age rows, because rows are hashed and cannot be back-dated.
2. **`GET /audit/events` with a `stream`** (rows 2, 5, 6, 7): `stream=access|domain` (anything else is a 400); with none given the default is chosen per filter: `run_id=` or `method=workflow:record_event` implies `domain`, anything else implies `access`, and `run_id=` or `method=workflow:record_event` with `stream=access` is a 400; the cursor carries its stream and **a cursor issued for one stream is refused on another** (an error like `errEventsCursorOtherTenant`, with its own message); a domain read returns the domain rows and then **the matching `workflow:record_event` rows of the access chain as one more cursor phase** (the legacy phase, `user_id` predicate, because those rows cannot move: a moved row breaks its hash); `run_id=` reads the new `run_id` column in the domain phase and today's `user_id` predicate in the legacy phase. **The break the design states in section 4.2 takes effect at S3, when domain rows first exist; this PR must not claim it in the documents.** Tests: (c) *the per-filter defaults, table-driven* (**mutant: always `access`: red**); (d) *the contradiction is a 400* (**mutant: let it through: red**); (e) *a cursor from one stream is refused on the other* (**mutant: drop the stream from the cursor: red**); (f) *a run that straddles the split reads whole in one paged read, pre-split rows included* (**mutant: drop the legacy phase: red**); (g) *a tenant's domain rows are invisible to another tenant and visible to their own* (the cross-tenant known-positive: copy the shape of `audit_rows_are_scoped_to_their_tenant_test.go`).
3. **`GET /audit/verify`** walks both chains, each reported separately (row 3): `stream=access` or `stream=domain` returns today's report for that stream; with none, one report per stream (the response shape changes: say exactly what it is in the fragment and the reference). `VerifyChain`'s existing signature keeps working for part B (default `access`). Tests: (h) *both chains verify independently with interleaved appends* (**mutant: key `ensureHead` on the tenant alone: red**: this is also S1's mutant, so the test must fail for the reason in YOUR code, not S1's: read the red); (i) *verify with no parameter reports the domain chain* (**mutant: verify `access` only: red**).
4. **`GET /audit/export`** exports one chain per call, `access` by default, `stream=domain` for the other (row 4); the **checkpoint gains a `stream` field** (additive); the export cursor refuses another stream's. Test: (j) *the checkpoint names its stream and a domain export carries only domain rows* (**mutant: default the stream to `access` on every call: red**).
5. **Documentation:** `docs/reference/audit-log.md` says what the read side does, the `domain_retention_days` key and default, the per-filter default (as a rule that matters from S3), verify's new shape and the checkpoint's `stream`; every claim READ, MEASURED or UNMEASURED. `scripts/check-doc-consistency.sh` must pass. The changelog fragment names the verify shape change and the checkpoint field.

**Not for this task:** any `domain` row written by production code (S3); the tombstone, `auth/`, `cmd/cleat-worker/`, `cmd/cleatctl/` (part B); `actor`; read-logging and per-tenant retention; a per-tenant floor or ceiling for the domain stream (the design's row 9 defers it to per-tenant retention); an index on `run_id` unless you measure the need (UNMEASURED otherwise).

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
