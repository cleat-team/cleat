cleat#4553 slice 3c: measure what a restore does to the change feed (backup, write, restore into a second cluster, write, read with an old cursor), and correct the two pages that say it is unmeasured

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits new test files under `engine/` (named `the_change_feed_restore_*_test.go`), `docs/operations/change-feed.md` (the "Restoring" section only), `docs/design/change-feed.md` (the two "Not measured: the restore test" sentences only), `scripts/skip-ledger.d/`. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** Nothing else of the feed changes: if a measurement shows a defect, **say so in the PR body and file nothing** (a maintainer files). It starts after nothing unmerged: slices 3a (cleat#4739) and 3b (cleat#4748, `reset-epoch`) are on `develop`.

## Background (READ at `develop` `a3a70265`; confirm each place at your head and say in the PR what differs)

**The claim to measure.** `docs/design/change-feed.md` section 4 ("Epoch: restore and failover"): a cursor carries an epoch, the hash of the feed's own UUID (`change_feed_meta.epoch`) and the server's identity, `system_identifier/timeline` from `pg_control_system()` and `pg_control_checkpoint()` (`probeChangeFeedIdentity`, `effectiveEpoch` in `engine/store_change_feed.go`). A restore into a new cluster has a new identifier; a point-in-time restore ends on a new timeline; so an old cursor answers `410`. A restored database also carries `workflow_change_marks.low_water`, the outbox's `xid` values and the heads' `last_xact` **from the old cluster's xid space**, and the design says (INFERRED) that without `reset-epoch` a fresh `after=latest` cursor `(B_new, 0)` sits below the restored low-water so every read and every resync answers `410`, the restored outbox rows sit above the new visibility bound, and the sweeper never reaches them. **Section 4 ends "Not measured: the restore test (backup, write, restore, write, check an old cursor gets `410`) and each probe under the application role." `docs/operations/change-feed.md` ("Restoring") says the same and names what would be measured: that restored rows "can become visible later and move a resynced projection back to an old state" (UNMEASURED).** The only measurement of the reset today is `TestAResetEpochLeavesAFreshCursorReadable` (`engine/the_change_feed_reset_epoch_test.go`), which **sets a mark above the bound synthetically**: it is not a restore.

**The probes.** `TestTheEpochProbeUnderTheApplicationRole` (`engine/the_change_feed_read_epoch_probe_test.go`) already covers the probe under the application role: do not redo it.

**How tests in this repository start their own PostgreSQL.** `startSandboxPostgres` in `cmd/cleat/fullstack_template_run_starts_a_workflow_test.go` runs `docker run -d --name ... --label cleat.test.pid=<pid> ... postgres:16`, removes it with `docker rm -f -v` in `t.Cleanup`, and takes a unique name per run. **READ it and how that test is gated and listed in the skip ledger, and do likewise** (a test that needs docker must skip cleanly where docker is absent and be ledgered).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** The PR is **a measurement with its test and the two corrected pages**: no product code changes.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (READ each place first; commit and PUSH after each item):**
1. **A harness** in a new `engine/the_change_feed_restore_harness_test.go` (no `Test` function): starts **two labelled `postgres:16` containers one after the other** (a primary A and a target B; names and labels as the rules say), a helper to run `pg_dump -Fc` in A and `pg_restore` into B with the roles and schema the application needs (**READ `docs/operations/disaster-recovery.md`, "Restore from pg_dump", follow it, and report every extra step the restore needed**), a helper that **burns N transaction ids** on a cluster (a `DO` block that calls `pg_current_xact_id()` and `COMMIT`s in a loop is one way; say which you used and how long N took) so that A's xid space is far above B's, and an engine `PostgresStore` per cluster. **Gate the test file on docker and ledger it** (item 6).
2. **Scenario S1: a dump restored into a new cluster (design section 4's "a dump restored into a new PG cluster").** In A: switch the feed on, write runs through the real producers, burn xids so A's xids are far above anything B will have, read a page and keep the cursor **C_old** and **L_old = `after=latest`**; sweep A once with a short retention so A has a **mark**; write more in A; `pg_dump` A; restore into B. In B **without `reset-epoch`**, record (**MEASURED**, each a number or a status, in a table in the PR body): (i) `ReadChanges` with C_old: `410`? (the identity probe should differ: say what it printed); (ii) `after=latest` in B, then a read from that cursor: `200` or `410`, **and a resync loop: does a second `after=latest` and read ever succeed?** (design: always `410` while B's xids are below the restored mark); (iii) how many restored rows B's read can see (`xid < bound`) and how many sit above the bound; (iv) **run the sweeper in B** with a retention that makes every row old: how many rows it deleted, and how many restored rows remain (design: it never deletes rows above the bound); (v) **burn xids in B until its bound passes A's** and read again: **do the restored rows become visible, and does a consumer that resynced earlier receive a row whose `state` is older than the state it already holds** (the design's "move a resynced projection back" claim)? Burning to A's level takes as long as it took on A: **state the time, and if it is unreasonable use a smaller N on both and say so**. Then **run `reset-epoch`** (the admin function the same way `cmd/cleatctl/changefeed.go` calls it, or the command itself) and record the same five rows: **old cursors `410`; a fresh `after=latest` reads; the restored rows are gone; new writes in B are delivered**.
3. **Scenario S0: a restore into a SECOND DATABASE of the same cluster (the case the operations page says keeps the cluster's identity).** One container is enough (use A): restore the dump into a second database `a2`; record **whether C_old is accepted by `a2`** (design: the probe cannot tell, so `410` only if the high-water or low-water check catches it) and that **after `reset-epoch` it is `410`**. This is the case the runbook line "run `reset-epoch` whether or not the probe detected the restore" exists for: say whether the measurement supports that wording.
4. **Scenario S2 (only if time allows: it is the first thing to CUT): a base backup + point-in-time restore on a new timeline** (`pg_basebackup` of A, promote B on a new timeline with a recovery target; READ the PITR procedure in `disaster-recovery.md`): the system identifier is the same, the timeline differs: record whether C_old is `410` (the probe's timeline arm) **and with the probe refused** (`REVOKE EXECUTE ON FUNCTION pg_control_checkpoint()` from the application role in B, as the probe test does): whether it is detected at all (design: it is not). **If cut, say UNMEASURED in the body and leave the page sentence about PITR as it is.**
5. **Mutants** (each applied to your working tree, run with `-run` naming only the scenario and a SHORT `-timeout` that covers the burn, watched red, restored): (a) **drop the identity from `effectiveEpoch`** (return `metaEpoch`): S1(i) goes red (C_old is accepted in B); (b) **make `reset-epoch` leave `workflow_change_marks`**: S1's post-reset rows go red (a fresh cursor still `410`); (c) **make `reset-epoch` leave `workflow_changes`**: the restored rows are still counted (red). **A red for an unrelated reason proves nothing: read each and say why.**
6. **The skip ledger and the gate.** The test skips where docker or the images are absent; READ how the 1969-pg test is gated, ledger it the same way (the 4-line `scripts/skip-ledger.d/` fragment, run once per dialect with ONLY that DSN set, read the skip names), and say which CI job (if any) would run it: **if no CI job has docker for it, say so, and that the evidence is the PR body's table**.
7. **Correct the two pages with exactly what you measured**: `docs/operations/change-feed.md` "Restoring" (replace "is still unmeasured" and the two UNMEASURED claims with MEASURED rows naming the test, or leave them UNMEASURED if a scenario was cut) and the two "Not measured: the restore test" sentences in `docs/design/change-feed.md` (section 4 and the section 12 row if present: `grep -n -i "restore test" docs/design/change-feed.md`). **If a measurement contradicts the design or the runbook, write what was measured and say so in the PR body under "Findings"**: do not soften it and do not change code.

**Not for this task:** any product code, any migration, the sweeper, the route, `cmd/cleatctl/` (it is called, not changed), a fix for anything the measurement finds, MySQL or SQL Server, S2 if time is short.

**Time:** the implementation phase has a hard limit of 180 minutes; **estimate the total in the plan and CUT to fit 120 minutes** in this order: items 1, 2, 5, 6, 7, then 3, then 4 (S2). The xid burn is the slow part: **measure its rate first and choose N so the whole run stays under 15 minutes**; say N and the time.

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
