cleat#4742: docs/design/change-feed.md section 6 says swept heads have a tombstone; say what the sweeper does (a head is swept when its run is gone and its changed_at is past the cutoff)

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/design/change-feed.md` (one paragraph of section 6, and at most the neighbouring sentence that cites it) and nothing else, except `docs/operations/change-feed.md` ONLY IF a check below finds it disagrees. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.**

## Background (READ at `develop` `a3a70265`; confirm at your head and say what differs)

**cleat#4742.** The design document says, in section 6 (about line 228, the paragraph that ends "...Head rows whose tombstone is older than the cutoff are swept too."), that head rows whose **tombstone** is older than the cutoff are swept. The merged sweeper does something else, and says so in its code: `engine/store_change_feed_sweep.go`, step 6 (about lines 129-143): *"`workflow_change_heads` has no `deleted` column: a head is a tombstone when its run no longer exists. Deleting a LIVE run's head would restart its change_seq. The delete that removed the payload fired the trigger, which set `changed_at = now()`, so `changed_at < cutoff` keeps that head until the cutoff passes it."* The statement is `DELETE FROM workflow_change_heads h WHERE h.tenant_id = $1 AND h.changed_at < $2 AND NOT EXISTS (SELECT 1 FROM workflow_payloads p WHERE p.tenant_id = h.tenant_id AND p.id = h.run_id)`. Migration 014's `workflow_change_heads` has columns `tenant_id, run_id, change_seq, last_status, last_state_hmac, last_xact, changed_at`: **no `deleted` column**.

**The operations page already says it.** `docs/operations/change-feed.md`, the paragraph beginning "**Heads.**" (about line 75), reads as the code does and cites `TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest` as MEASURED. **Only the design document is stale.**

**The word "tombstone" has two meanings in the design document, and only one is wrong.** `grep -n -i tombstone docs/design/change-feed.md` lists the candidates (about lines 138, 152, 159, 160, 213, 216, 217, 228, 335, 364). Read each. Those that mean **the `deleted` change kind**, or **the rows a tenant drop or a retention delete emits into `workflow_changes`** (a `deleted` feed row carrying `def_name`), are correct and **stay**. The one that calls a **head** a tombstone (about line 228) is the defect. If you find a second place that says a head is swept by a tombstone, fix it the same way and say so.

## For this task

**DOCS ONLY. No code, no test, no migration, no other document, no container.**

**Deliverable: ONE PR to `develop`, created READY, `Refs #4742` on a line of its own and "Closes nothing"** (never "does not close #4742"). Commit and push after each item.

**What to do, in this order:**
1. **Read** the five places named above, and `git log -3 --format=%h%x20%s -- docs/design/change-feed.md` so the PR says what the file's last edits were. Run `grep -n -i tombstone docs/design/change-feed.md` and paste the list in the PR body with a verdict per line: "the deleted change kind: stays", "a tenant drop's rows: stays", or "a head: corrected".
2. **Correct the sentence.** Replace "Head rows whose tombstone is older than the cutoff are swept too." with a sentence that says, in the file's own voice and labelling rule (every claim READ or INFERRED, a function and a file, never a line number): a **head** has no `deleted` column; the sweep deletes a head when **its run no longer exists** (no `workflow_payloads` row) **and** its `changed_at` is older than the cutoff (READ: `store_change_feed_sweep.go`, the sweep's last step); the head of a live run is never swept, because deleting it would restart that run's `change_seq` (READ: the same place; MEASURED by `TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest`: **read the test and say it measures that before you cite it**).
3. **Add the one line saying why a head is kept until the cutoff passes it:** the delete of the run's payload fired the trigger, which set `changed_at = now()`, so `changed_at < cutoff` keeps the head for one retention period after the run was deleted; the trigger's `INSERT ... ON CONFLICT DO NOTHING` / `SELECT ... FOR UPDATE` pair therefore cannot find its head already deleted (READ: migration 016 and the sweep's step 6 comment: **read migration 016's trigger and confirm the sentence before you write it; if it does not hold, write what the trigger does and say so in the PR**).
4. **Check the operations page.** Read the "**Heads.**" paragraph against the corrected design sentence: they must not disagree. If they do, fix the operations page's sentence minimally and say so; if not, **change nothing there** and say "checked, consistent".
5. **Do not touch the document's other statements**, including its "Status: Proposal ... Nothing here is built" header and its 12b949a5 READ commit (they are stale in other ways; **name them under "Not done"** and do not fix them: a maintainer decides how the design document is brought up to date). Say which of the document's other READ claims you noticed to be stale while reading, in one list, without verifying each (UNREAD, "noticed").
6. **Run the documentation guards** the repository runs on `docs/` (READ `scripts/` and the `Makefile` for the markdown, link and doc-consistency checks, e.g. `scripts/check-doc-consistency.sh` and a link checker if present) on the changed file, and say what you ran and its output. A guard you could not run is UNMEASURED.
7. **A `changelog.d/` fragment is NOT needed for a design document** unless a repository guard requires one: READ the guard that demands fragments and say whether it did.

**Status of every claim:** READ with the file and function, or MEASURED with the test's name, or UNMEASURED.

**Not for this task:** any other change to the design document (a status change, a re-read of the sweeper's other statements, section 6's cost claims, the INFERRED labels the sweeper's tests now measure: those are a separate update); the sweeper; `docs/operations/change-feed.md` beyond item 4.

**Time:** 30 minutes. The phase limit is 180: **estimate in the plan and CUT in this order:** item 6, item 5's list. Mark what you cut UNMEASURED.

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
