cleat#4553 slice 4: `wait` on GET /api/workflows/changes and a waiter cap that answers 429, on PostgreSQL, with the waiter measurement that decides whether SSE is built

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/changes_route.go`, `cmd/cleat-worker/server.go` (two fields only), a new `cmd/cleat-worker/change_feed_wait.go`, `docs/reference/change-feed.md`, `docs/operations/change-feed.md`, `tiers.yaml`. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **cleat#4679 (open, no PR yet) will also touch `server.go` and `state_version_wait.go`; if a pull request for it is open when you start, stop and say so.** It starts after nothing unmerged: slices 1a, 1b, 2, 3a and 3b and cleat#4751 are on `develop`.

## Background (READ at `develop` `a3a70265`; confirm each place at your head and say in the PR what differs)

**The feed today.** `GET /api/workflows/changes?def_name=&after=&limit=` reads one page (`handleChangeFeed`, `cmd/cleat-worker/changes_route.go`); a `wait` parameter is REFUSED with `400 "wait is not supported yet (cleat#4553)"`: this task replaces that refusal. `ReadChanges` (`engine/store_change_feed.go`) runs, per call, **an epoch probe on the pool** (`probeChangeFeedIdentity`: `pg_control_system()`, `pg_control_checkpoint()`) and then **one RLS transaction** (begin, `readChangesSQL`, rollback). So one poll of a waiter is about four round trips and two pool uses: **more than a promise wait's wake (one or two short queries)**; that difference is READ, its cost is UNMEASURED until your numbers.

**The mechanism to reuse (cleat#4751, merged).** `cmd/cleat-worker/promise_wait.go` and `state_version_wait.go` implement a long-poll as a goroutine that polls the row on a timer (10 ms backing off to 100 ms), holds a slot counted in `apiServer.promiseWaiters` / `stateVersionWaiters` (`server.go:95-103`), answers `429` with `Retry-After: 1` and a `detail` code past a per-worker cap (**256, "THE NUMBER IS A GUESS", copied between the two files, not shared**), returns silently when the client is gone, and caps `wait` at 30000 ms (`maxPromiseWaitMs`, "the change feed's maximum, design section 7"). Nothing wakes an HTTP request when a row appears (no LISTEN/NOTIFY, READ). **Build the feed's wait in the same shape, with a counter of its own (`changeFeedWaiters`) so a feed wait cannot starve the other two and the reverse. Do NOT refactor `promise_wait.go` or `state_version_wait.go` into a shared helper in this task** (that would collide with cleat#4679 and with the other open work in those files): say in "Not done" that three copies now exist and that a shared helper is a follow-up, and file nothing.

**What cleat#4552's measurement found (READ the issue comment, `https://github.com/cleat-team/cleat/issues/4552#issuecomment-7300422847`, and cleat#4679's body):** on one machine, loopback, one process, the worker's 15-connection pool read 15 of 15 in use from 16 min_state_version waiters upward, and other reads' maximum went from 11 ms with no waiters to 83-126 ms at 256 (p95 about 4-6 ms). **Your measurement is the feed's version of that, and must say how it differs.**

**The design (`docs/design/change-feed.md`, written at `12b949a5`: say where `develop` differs).** Section 7: API `...&wait=<ms>`, `wait` default 0, maximum 30000, "mirroring #4552's `wait_ms`"; waiting (a) recommended: each waiter polls from 10 ms backing off to 100 ms with a waiter cap answering `429`; the measurement that decides SSE is "the events per second per consumer at which long-poll's re-request overhead exceeds a stated share of worker CPU. Not measured"; section 9's row "poll cost at N waiters" is **1, 16, 64 and 256 idle waiters against one PG, recording CPU, database connections and goroutines, beside a control that does not poll**. Question 16 (recommended, accepted): the `tiers.yaml` tier is **tier 2 until slice 4 is measured**.

## For this task

**Deliverable: ONE PR to `develop`, created READY (not as a draft), `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.) PostgreSQL only: the feed has no other dialect yet; MySQL and SQL Server producers are separate tasks.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (READ each place at your head first; commit and PUSH after each item):**
1. **`wait` on the route.** `wait` is an integer from 0 to 30000 ms (absent = 0); a non-integer or out-of-range value is `400` with the wording of `promiseWaitParam` (copy its test shape); **`after=latest` never waits** (it returns the position at once: say so in the docs and test it). With `wait > 0` and a cursor: read once; if the page has rows, answer it; otherwise poll as the promise wait does until a page has rows, the bound passes, or the client leaves; **answer `200` with an empty page and the last read's `next` when the bound passes**. **Every poll is a full `ReadChanges` (no probe cache: do not add one)**; an error from a poll ends the wait with the route's own mapping (`409 change_feed_disabled`, `410 change_feed_cursor_expired`, `writeStoreError`), so **an epoch change, a reset or a switch-off during a wait answers at the next poll, not at the end of the wait**.
2. **The waiter cap.** A counter `changeFeedWaiters` and an override `changeFeedWaiterCap` on `apiServer` (two fields, in `server.go`, as the other two), the constant `maxChangeFeedWaiters = 256` **labelled a guess until item 4 says otherwise**; past it `429`, `Retry-After: 1`, `detail: change_feed_waiters_exceeded`; the slot is taken only for a wait that will hold (after the first read found nothing), and **released when the client disconnects**. The audit metadata the route already notes (`changeFeedAuditDoc`) gains `wait` (milliseconds, a number only: never the cursor).
3. **Tests.** Each is written, then **falsified: apply the stated mutant, run only that test with `-run` and `-timeout 2m`, watch it go red, read why, restore.** The route tests use the harness of `the_change_feed_route_test.go` (a fake store) for the HTTP behaviour and the real-PG harness of `the_change_feed_route_sweep_test.go` (`testutil.SuiteTestDB`) for the three that need the real read:
   - (a) a wait returns **as soon as a change commits** (fake store: the second read has a row; real PG: a run is started during the wait) and a wait with no change **returns the empty page at the bound, with `next` unchanged in meaning** (a consumer resuming from it misses nothing). **Mutant: return at the first poll regardless: red; mutant: never return before the bound: red.**
   - (b) **no change committed during a wait is skipped** (the stall case with a waiter: a transaction holding an xid keeps the bound back, the row commits after the wait started, the wait returns it once visible). Real PG. **Mutant: advance `next` past the bound on an empty poll: red.**
   - (c) **an epoch change during a wait answers `410` at the next poll** (real PG: `reset-epoch` through the admin function while a waiter is parked) and **a switch-off answers `409`**. **Mutant: swallow the error from a poll and keep waiting: red.**
   - (d) **the cap**: with `changeFeedWaiterCap = N`, N waiters park, the N+1st gets `429` with `Retry-After` and the detail code, **the first N are all served when a change arrives**, and a waiter whose client leaves frees its slot (the next request is admitted). Fake store (the counter is the point). **Mutant: drop the decrement on exit: red; mutant: take the slot before the first read: the `wait=0` case is refused wrongly: red.**
   - (e) **cross-tenant known-positive** on real PG: a waiter of tenant B is not woken by tenant A's change and never sees it, **and the same test as tenant A shows the row** (so the refusal is not a broken fixture).
   - (f) `wait` validation (400 for `abc`, `-1`, `30001`; `30000` accepted; `after=latest&wait=5000` returns at once) and **a feed wait does not take a promise or state-version slot and the reverse**. **Mutant: share the counter: red.**
   - **Skip ledger:** every test over a single dialect gets its 4-line `scripts/skip-ledger.d/` fragment in the same commit: READ one, run each once per dialect with ONLY that DSN set and read the skip names first.
4. **The waiter measurement (section 9's row).** On the ONE PostgreSQL container, with a real worker's store (`testutil.SuiteTestDB` and the route behind `httptest`), for **N = 1, 16, 64 and 256 idle waiters** (each parked on `wait=30000` with no change arriving) and **a control with the same count of idle clients that do not poll**: record the **database connections in use** (`db.Stats()` or `pg_stat_activity` for your database), **goroutines** (`runtime.NumGoroutine`), **process CPU** over a 20 s window (user+system from `getrusage`, not a guess) and **the latency of an unrelated read** (a `GET` of a run) at each N, as the cleat#4552 comment did. Then **the number the design asks for: the events per second per consumer at which long-poll's re-request overhead exceeds a stated share of one worker's CPU**: state the share you chose (say 10 %) and why, drive a consumer that re-requests as soon as it is answered against a writer producing E changes per second for E in {1, 10, 100}, and report the CPU per request and the crossing point **or say that it was not reached up to E = 100**. **Write both tables into the PR body with the command, the machine (cores, memory, PG version, Go version) and "one machine, loopback, one process": they decide whether slice 5 (SSE) is built.** If you cannot run a row, say why: UNMEASURED. **Run it only when free disk is above 55 GiB** and say how long it took.
5. **`maxChangeFeedWaiters`.** If item 4 shows pool exhaustion or an unrelated-read delay at 256 that the cleat#4552 comment did not show for its waiters, **say so in the PR body and still ship 256** (a smaller cap is the owner's call, and cleat#4679 is where a poll limit is decided): do not change the number on your own judgment.
6. **`tiers.yaml` (Question 16, tier 2 until measured).** READ how `tiers.yaml` is structured and checked (`scripts/tier-gate.sh`, the feature entries that carry `- id:`, `status:`, `why:`, `items:`) and **add one entry for the change feed**: status SUPPORTED on PostgreSQL, **tier 2**, **NOT on MySQL, SQL Server or a sharded worker**, with the measured claims and the UNMEASURED ones separated, as `cross-tenant-claim` does. Run the guard that parses `tiers.yaml` and say which and what it printed. **If the repository's guard refuses a new entry shape, that is a finding: stop, say so in the PR body under "Not done"**, and do not alter the guard.
7. **Docs and one changelog fragment.** `docs/reference/change-feed.md` gains `wait`, the `429`, the empty-page-at-the-bound answer, the "`after=latest` never waits" rule and the consumer loop with a wait; `docs/operations/change-feed.md` gains the cap, the poll cost **as measured**, and **removes "(without `wait`)"**; every claim is READ, MEASURED (with the test or command) or UNMEASURED. One `changelog.d/4553-the-change-feed-can-be-waited-on.md` fragment in the shape of the existing `4553-*` fragments (READ one).

**Not for this task:** SSE (slice 5, a later task that starts only if item 4's number says so); any MySQL or SQL Server file; any change to the sweeper, the retention setter or the epoch code; a probe cache; a shared long-poll helper or any edit of `promise_wait.go` / `state_version_wait.go`; cleat#4679's gauge and counter (a feed wait may export none: say so); a per-tenant waiter cap (the cap is per worker, like the other two: say so).

**Time:** the implementation phase has a hard limit of 180 minutes; **estimate the total in the plan and CUT to fit 150 minutes in this order:** items 1, 2, 3(a)(d), 3(b)(c)(e)(f), 6, 7, then the **rows** of item 4 from N = 1/16/64/256 down to 1/64 (each cut row is UNMEASURED in the body), then the E sweep; say what you cut.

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
