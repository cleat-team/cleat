cleat#4543 S4b: the audit middleware skips a `writes_only` tenant's successful GET and HEAD, decided after the handler, and records everything else

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/auditlog/middleware.go` (the `Middleware` function, about lines 48-96), its tests, `docs/reference/audit-log.md` and the changelog fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after S4a (`cleat-3707-tp-s4a-read-logging-level-and-floor`, the storage and the resolution function) has merged: if that is not on your base, stop and say so: the task was started too early.** It does not run beside S1 to S3 of the design (they also edit this file's neighbours: `queue.go`, `plugin.go`): if any is open when you start, stop and say so.

## Why this task exists

S4a stored the tenant's read-logging level and the operator's floor and built `effectiveReadLevel` (name as merged); nothing calls it, so every request is still recorded. This task is the one behaviour change: **a tenant that chose `writes_only`, and that no operator floor forbids, stops writing a row for each of its successful reads.** That is the whole point of cleat#4543 (a list page costs about 51 audit rows).

## What the maintainers decided (binding; the design is a proposal, these answers are not)

The design's question table (section 1) was answered by the owner on 2026-12-03:
- **Rows 12 to 17 are accepted as written:** the read-logging level is `all` or `writes_only`; **the default with no setting is `all`**; the operator's floor is a database-wide row **seeded at `writes_only`** (the lowest level) with no live flag fallback; an operator's request is **always** recorded; only a tenant-authenticated `GET` or `HEAD` that answered 2xx or 3xx may be skipped, decided **after** the handler.
- **Retention is PER TENANT only in 0.7.0.** Rows 21 and 22 (per definition) are **deferred**: no code, no column and no test in this task is keyed on a definition name.
- **Rows 20, 23 and 24 (the retention model) are accepted as written:** floor and ceiling for each of three windows (events and compaction state; completed runs; dead-lettered runs); a non-zero retention flag is the default ceiling for its arm; the flags become defaults; "shortest wins" across workers stays for the ceiling.
- **Row 28 is accepted:** a per-(tenant, arm) cutoff record written before the arm deletes, held as a running maximum; it is **not tamper-evident**, and a document must say so plainly. No written compliance requirement for a tamper-evident record was found (row 27).
- **Row 9:** the domain stream's retention is its own value, `domain_retention_days`, default 90.
- **Row 8 is SHARED with cleat#4514 and #4550 and is not answered here: build no `actor` column and no `actor` meaning.**

**Serial notes (read before you start).** This text names shared files. The change feed's sweeper and retention setter are MERGED (cleat#4739, #4748): `cmd/cleat-worker/setup.go` already calls `SweepChangeFeed` inside `runRetentionSweepAt` (about 8245-8261) and `retentionOfOtherTenants` (about 8324-8331), gated by `feedOn` / `sweepFeed`; **those two arms are not yours and must keep working exactly as they do (a test shows it)**. #4515's slices S1 to S5 are serial on `cmd/cleat-worker/setup.go` and `config.go` too: if another open pull request changes the lines you edit, stop and say so.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4543".)

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**READ before you write:** `docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736) sections 5.1 to 5.6 (the six rules and the test list you implement are in 5.3 and 5.6); `plugins/auditlog/middleware.go` in full (**read the comment at about lines 66-70: a tenant in the request context may have been put there by a client-supplied header, outside the auth chain: so "the request is tenant-authenticated" must be decided from what the auth chain established, not from a tenant id being present**; find what that is: `auth.SubjectFromContext`, an authenticated-principal accessor, the order of the middleware chain in `cmd/cleat-worker/plugin_middleware.go` and `main.go` about 2197: READ and say which); the merged S4a pull request (the resolution function, its fail-open rule and its nil reader); `plugins/auditlog/queue.go` (`enqueue`, `buffer_full`); issue cleat#3739 (eight `cmd/cleat-worker` tests that assert over every recorded request: with the default `all` they stay true; say which you ran).

**Every store.** PostgreSQL, MySQL and SQL Server each get the migration, the store code and a test; a test over `registeredBackends` or over one dialect is **run once per dialect with ONLY that dialect's DSN set first**, you read the skip names, and you add the 4-line `scripts/skip-ledger.d/` fragment (READ its README for the format: one file named after the test) **in the same commit**. **Locally you run ONE PostgreSQL container** (the machine allows two database containers in all); **MySQL and SQL Server are covered by the pull request's CI jobs: say so, and say which of their tests you did not run: UNMEASURED.** A migration is forward-only and applied databases record each file's checksum: take the next free number per dialect at your head (READ `migrations/<dialect>/`), run the repository's migration-number and migration-version guards, and **never edit an applied migration file**. The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created (READ the note in the change-feed texts: `engine/the_migration_set_applies_without_a_superuser_test.go` passes vacuously on a shared cluster; run it on a cluster you started and proved role-less).

**What to build, in this order (commit and PUSH after each item):**
1. **The decision, in `Middleware`, after `next.ServeHTTP` and before `enqueue`.** A request is **skipped only if ALL hold:** the caller is NOT an operator (`isOperator` is false: an operator's request is **always** recorded, because its row lands on the target tenant's chain, row 16); the request is **tenant-authenticated** (decided as the READ above says: **an unauthenticated request is always recorded**, including one that carries a tenant header); the method is `GET` or `HEAD`; the status is 2xx or 3xx; and `effectiveReadLevel` for that tenant is `writes_only`. **Every other request is recorded exactly as today**, in particular every refusal (a 401, 403 or 404 on a read is the probe a security log exists to keep) and every `POST`, even one that only reads (they stay recorded under `writes_only`: INFERRED, the design leaves route classes for later). **The decision is made after the handler, never before** (the status is not known before it) **and never in the queue's worker** (a skipped row would still cost a slot).
2. **The skipped request leaves no trace in the chain and costs no queue slot, and the middleware stays a pass-through for the response** (the `responseWriter` wrapper, `Flush` and `Unwrap` unchanged). A skipped request is **counted**, so an operator can see the policy working: a counter `audit_reads_skipped_total` or the repository's equivalent (READ how the plugin reports `EventsLost` and its metrics; **if adding a metric needs a host change, do not: say so under "Not done"**). **Never** log or count the path or the subject of a skipped row.
3. **The tests, each written, then falsified by its mutant (run alone with a short timeout; each red for the stated reason):**
   - **upgrade:** a tenant that existed before the change, with NO setting written, still has its `GET` recorded. **Mutant: default `writes_only`: red.**
   - **two tenants, one worker:** each tenant's `GET` rows follow its own level. **Mutant: read the level once per worker/plugin, not per tenant: red.**
   - **operator:** an operator's `GET` on a `writes_only` tenant is recorded on that tenant's chain. **Mutant: apply the target tenant's level to operator requests: red.**
   - **refusals:** a `writes_only` tenant's `GET` that answers 404 and one that answers 403 are recorded; so is an **unauthenticated** `GET`. **Mutant: decide before the handler, on the method alone: red.**
   - **the unauthenticated request that names a `writes_only` tenant** (a client-supplied tenant header, the trap in the middleware's own comment): recorded. **Mutant: treat "a tenant is in the context" as "authenticated": red.**
   - **the floor is not inert:** with the floor seeded `writes_only` and no tenant value, a tenant that writes `writes_only` has its successful `GET`s skipped; with the floor raised to `all`, they are recorded again within one TTL (a fake clock). **Mutant: seed the floor `all`: red** (S4a covers the seed; here the effect).
   - **fail-open known-positive:** a read error on the floor row (then on the tenant's value) records the `GET`. **Mutant: treat an error as `writes_only`: red.**
   - **method and status edges:** `HEAD` skipped, `POST` recorded, a 3xx skipped, a 5xx recorded, a handler that panics (the existing recovery path) is recorded or the PR says what it does: READ and say.
   - **streaming still works:** a handler that flushes (the `/stream` route, the audit export) is unaffected by a skip.
   **Dialects:** these tests run over the plugin's own database fixture on every dialect (READ how `plugins/auditlog` tests pick a backend); once per dialect with only that DSN, skip names read, fragment added.
4. **The measurement the design leaves open (row 30 / section 5.4), optional and CUT FIRST:** the middleware benchmark with the cache and with a query per request (UNMEASURED in the design). If you do not run it, write UNMEASURED and the command; do not claim the cost is small.
5. **Docs and one changelog fragment:** `docs/reference/audit-log.md`: the level, the floor, who sets which, **what is always recorded** (operators, refusals, unauthenticated, writes), the staleness window (one TTL, UNMEASURED number), **and a plain sentence that a `writes_only` tenant's successful reads are not in the log**; the "What is not recorded" section is updated if it exists.

**Not for this task:** the storage, the cleatctl writer, the cache and the resolution function (S4a); `actor`/`user_id` (row 8); route classes, sampling, a `none` level; batching appends (row 30: only if measured); read-after-write for access rows (row 31: document only if the page is where S4a/S1-S3 put it); `CHANGELOG.md`.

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
