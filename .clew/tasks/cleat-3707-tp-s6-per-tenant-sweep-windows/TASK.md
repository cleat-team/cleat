cleat#3707 S6: the retention sweep gives each tenant its own cutoff (its value, the operator's floor and ceiling, the flags as defaults), in the sweep, the admin route and its preview

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/setup.go` (the retention functions: `retentionLoop` about 7700-7739, `runRetentionSweepWindow` about 8030-8097, `previewRetentionSweepWindow` about 8099-8148, `runRetentionSweepAt` about 8156-8268, `retentionOfOtherTenants` about 8297-8352), `cmd/cleat-worker/api_admin.go` (`handleRetentionSweep`, about 570-628), `engine/retention_preview.go`, a new test file and a new helper file beside `setup.go`, `docs/operations/workflow-retention.md`, `docs/reference/worker-config.md` (the three flags' text only) and the changelog fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after slice S5 (the tenant values, the operator's bounds row and their readers/writers on every store) has merged has merged: if that is not on your base, stop and say so: the task was started too early.** It must not run beside #4515's slices S1 to S5 (they are serial on `setup.go` and `config.go` too: **the order between the two is the maintainers'; this text assumes it is told which went first**: if either has an open pull request on those files when you start, stop and say so) or beside S7 (this task's successor, same file).

## Why this task exists

Today one set of three flags is applied to every tenant a worker serves, so a flag is a rule: a tenant cannot keep its history longer or shorter than the operator's flag, and workers with different flags make the shortest window win for everyone (READ `docs/operations/workflow-retention.md`). cleat#3707 asks for a per-tenant setting. S5 stored the values and the bounds; **this task makes the sweep read them.** With no value and no bound written, **every cutoff must come out of the flags exactly as today.**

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

**Deliverable: ONE PR to `develop`, created READY, `Refs #3707` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #3707". A maintainer closes it after S7.)

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**READ before you write (say in the PR what differs from this text):** `docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736) sections 2.2, 2.3, 6 (all of 6.1 to 6.5) and 9; `cmd/cleat-worker/setup.go` at the regions above; `other_tenant_sweep.go`; `api_admin.go`'s `handleRetentionSweep`; `engine/retention_preview.go` and `engine/retention_predicates.go`; `engine/tenant_settings.go` (**its `ClampToCeiling` comment: the existing clamp only tightens; retention's floor needs the opposite comparison: do not reuse it for the floor**); `docs/operations/workflow-retention.md` and the three flags in `docs/reference/worker-config.md`; **the merged S5 pull request: the names of the three tenant values, the representation of "keep forever" (a sentinel column or a boolean: the design left it to S5), the bounds row's reader, and which stores can read them**. **A flag of 0 is "no ceiling", not "the arm is off for everyone" (maintainer decision, 2026-12-03, from the accepted rows 20, 23 and 24).** The completed-run and dead-letter flags default to 0 and were opt-in because they delete the run's record; with this slice a tenant's OWN value on such an arm is a valid window when no ceiling is written, so **a tenant that wrote its own value on an arm whose flag is 0 IS SWEPT on that arm** (a tenant that wrote none is not). **This is a requirement of the task, not a plan decision**, and the docs say it plainly: a tenant can opt its own arm in.

**The windows, as this task reads rows 20, 23 and 24 (state the table in the PR; where this task differs from the rows, the rows win and you say so):** for each arm, with F = the arm's flag in days (0 = off), Lo and Hi = the operator's floor and ceiling on that arm if written, T = the tenant's value if set:
- the **ceiling in force** is Hi if written, else F if F > 0, else none (**a flag of 0 is "no ceiling", not "off"**);
- T unset: the window is F (the flag as the default), **clamped into [Lo, Hi] at sweep time with a warning log** (a flag cannot be refused the way a tenant write can); F = 0 and T unset: nothing is swept on that arm for that tenant (the known-negative of the test below);
- T set: the window is T (**whatever F is, including 0**), **raised to Lo** if T < Lo (the operator raised the floor after the tenant wrote), **capped at the ceiling in force**; T = "keep forever" with no ceiling in force: nothing is swept on that arm for that tenant;
- **if a floor exceeds a ceiling, the LONGER window wins** (the less destructive; PROPOSED: this task's reading, not a row; state it and log a warning once per sweep).
- Two workers with flags 30 and 90 and a tenant value of 60 and no bounds: the first sweeps that tenant at 30 days, the second at 60: **the shortest wins, as row 24 says and as today**: a test shows it, the docs say it.

**Every store.** PostgreSQL, MySQL and SQL Server each get the migration, the store code and a test; a test over `registeredBackends` or over one dialect is **run once per dialect with ONLY that dialect's DSN set first**, you read the skip names, and you add the 4-line `scripts/skip-ledger.d/` fragment (READ its README for the format: one file named after the test) **in the same commit**. **Locally you run ONE PostgreSQL container** (the machine allows two database containers in all); **MySQL and SQL Server are covered by the pull request's CI jobs: say so, and say which of their tests you did not run: UNMEASURED.** A migration is forward-only and applied databases record each file's checksum: take the next free number per dialect at your head (READ `migrations/<dialect>/`), run the repository's migration-number and migration-version guards, and **never edit an applied migration file**. The migration set must still apply as a non-superuser on a cluster where the role `cleat_dispatcher` was never created (READ the note in the change-feed texts: `engine/the_migration_set_applies_without_a_superuser_test.go` passes vacuously on a shared cluster; run it on a cluster you started and proved role-less).

**What to build, in this order (commit and PUSH after each item):**
1. **ONE helper** (a new file beside `setup.go`, e.g. `retention_windows.go`) that returns, for one tenant's store, the three arms' windows and the **source of each** (tenant, bound, flag: the names S5 gave; READ), from the flags and the settings it reads through `engine.TenantSettingsReader` and S5's bounds reader. **It is used by all four of: `runRetentionSweepAt` (the worker's own tenant), `retentionOfOtherTenants` (each other tenant, through its own store as `sweepOtherTenants` already does), `runRetentionSweepWindow` and `previewRetentionSweepWindow`.** A helper used by only one half would leave the own tenant on the flags (the design says so). **A read error for a tenant's settings or the bounds: fall back to the FLAGS for that tenant that pass and log it (the status quo is the safe direction for a destructive operation), never to a longer or shorter window than the flags give; a test injects the error.** The clock is still read ONCE per sweep (`sweptAt`).
2. **The sweep.** Replace the `retentionDays > 0`-style conditions and the day arithmetic in `runRetentionSweepAt` and `retentionOfOtherTenants` with the helper's windows. **The loop's gates must open for a tenant value:** `retentionLoop` returns at about line 7705 when all three flags are <= 0 and the store cannot sweep the feed, and `runRetentionSweepAt` runs the other tenants only `if !ownFailed && (anyFlag || feedOn)` (about 8264): **both would skip a tenant that wrote its own value on an arm whose flag is 0, and that is now a defect: you MUST change both so such a tenant is swept** (the simplest: `retentionLoop` never returns early on the flags alone, as it already does not for every PostgreSQL store because of the feed, and `anyFlag` is replaced by "any arm may have a window for any tenant"; say in the PR which form you took and what a worker with nothing to sweep costs per tick: UNMEASURED unless measured). **The pair of tests is mandatory: with all three flags 0, on EACH arm, (a) a tenant with its own value on that arm IS swept and (b) a tenant with no own value is NOT: the known-positive and the known-negative.** **Keep as they are, with a test that fails if they move:** the `SweepChangeFeed` calls in both functions and their `feedOn` / `sweepFeed` gating; `ownFailed` set only by the worker's own four arms; the per-arm independence (one arm failing for a tenant does not stop its other arms or any other tenant); the counters and log lines (**no per-tenant label** on a counter).
3. **The admin route** (`handleRetentionSweep`, row 25). An `older_than` **shorter than the operator's floor on any arm is refused with a 400 that names the arm and the floor**, nothing deleted; one shorter than the tenant's own value is allowed (an operator's override); non-positive stays refused. `runRetentionSweepWindow` applies the helper's windows for the arms and the override as a cutoff exactly as today, **and a disabled arm stays disabled** (its doc comment: the override does not enable an arm: READ and keep; with this task "disabled" means the helper says off for the worker's own tenant). The manual sweep applies to the **worker's own tenant only**, as today.
4. **The preview** (`previewRetentionSweepWindow`, row 26): for the worker's own tenant, each arm's effective window **and its source**, in an additive field of `retentionSweepResult` (existing JSON keys unchanged); other tenants are NOT previewed (the design defers it: the helper and the per-tenant store access exist, but an operator-only privilege decision does not); say so in the docs. A dry run still writes nothing and does not move the last-run clock.
5. **Tests, each written, then falsified by its mutant (run alone with a short timeout; red for the stated reason):**
   - **two tenants, one sweep, different windows:** each keeps its own. Mutant: use the flags for the other-tenants half only: red.
   - **the worker's own tenant with a value set is swept by that value.** Mutant: leave the own-tenant half on the flags: red.
   - **no value and no bounds: every cutoff equals the flags' (today's behaviour), on the own tenant and another.** Mutant: any default other than the flag: red. (This is the upgrade guard.)
   - **a tenant value above a written ceiling is capped; below a written floor is raised; with a flag-only ceiling a longer value is capped at the flag.** Mutants: clamp the wrong way (use `ClampToCeiling` for the floor: red); no flag ceiling (the rejected design: the tenant's value wins: red).
   - **a flag shorter than the floor sweeps at the floor and logs one warning.** Mutant: use the flag as is: red.
   - **two workers, flags 30 and 90, tenant value 60: the first deletes the tenant's completed runs older than 30 days.** Mutant: the tenant's value wins: red.
   - **flags all 0, on EACH of the three arms: a tenant that wrote its own value on that arm IS swept (rows older than its value deleted, newer kept); a tenant that wrote none is NOT (nothing deleted).** Both on the worker's own tenant and on another tenant. **Mutants (each run alone, red for the stated reason): restore the `retentionLoop` early return on all-flags-0 (about line 7705): red on the first half; restore the `anyFlag || feedOn` gate before `retentionOfOtherTenants` (about 8264): red for the other-tenants case; make the helper sweep a tenant with no own value when the flag is 0: red on the known-negative.**
   - **the admin route:** `older_than` below the floor on one arm: 400, nothing deleted; between the floor and the tenant's value: allowed; the preview shows each arm's window and source and writes nothing. Mutants: keep the positive-only check; let the preview write: red.
   - **a read error for a tenant's settings uses the flags for that tenant and logs.** Mutant: treat the error as "keep forever" or as zero: red.
   - **the change feed's arms are untouched** (the SweepChangeFeed call, `feedOn`, `ownFailed` unaffected by a feed fault): the existing tests pass unchanged and one new test fails if the call is moved or its failure sets `ownFailed`.
   - **per dialect:** the store reads each value on PostgreSQL, MySQL and SQL Server (S5's round trip); this task adds a sweep test over each store you can run, and the helper's unit tests with a fake store.
6. **Docs and one changelog fragment:** `docs/operations/workflow-retention.md` gains the per-tenant model, **the table above**, the three-arm example with two workers (30, 90, tenant 60 → 30), how a tenant opts an arm in when its flag is 0, how an operator sets bounds (S5's command), and the preview's new field. The three flags' text in `docs/reference/worker-config.md` says they are defaults and, where non-zero, ceilings. **Say plainly that `--retention-days` still deletes a failed run's event history and that nothing here changes what an arm deletes, only the cutoff.**
7. **Cost:** the helper reads each tenant's settings once per sweep (one extra read per tenant per day): **UNMEASURED unless you measure it**; do not claim it is small.

**Not for this task:** per-definition retention (rows 21 and 22: deferred by the owner); the tenant route and the bounds writer (S5); the cutoff RECORD (S7, row 28); previewing other tenants; any change to what an arm deletes (`DeleteExpiredEvents`, `DeleteCompletedWorkflows`, `DeleteDeadLetteredWorkflows`, `ClearExpiredCompactionState` and their predicates); the change feed's sweeper and its retention; `config.go` (no new flag: the flags keep their names and defaults); `CHANGELOG.md`.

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
