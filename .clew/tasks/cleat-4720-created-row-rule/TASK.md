cleat#4720: settle whether a `created` feed row is compared by `change_seq`, make the design and reference pages say one thing, and make the harness consumer agree

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/design/change-feed.md` (section 5's consumer rule), `docs/reference/change-feed.md` (the consumer rule), `engine/the_change_feed_read_harness_test.go` (the harness consumer's `apply`), and a Go test against PostgreSQL that builds the interleaving — plus one `changelog.d/` fragment if a behaviour change ships. It must not run beside any change-feed task or pull request (the MySQL/SQL Server reads and sweepers, the SSE docs text): if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4720: the design (`docs/design/change-feed.md` §5) says a `created` row "is applied unconditionally and clears the record" and argues an inverted older change cannot be a `created` row on PG; the reference page (`docs/reference/change-feed.md`) compares a `created` row by `change_seq` like any other. The page's reading allows a `created` row delivered after a `changed` row with a higher `change_seq`, and a tombstone before its run's `created` row — under the design's rule a deleted run could come back as a ghost. Both readings are INFERRED; neither is measured. The harness consumer applies `created` with no comparison and is described as the page's reference consumer.

**Read at your head, and quote what you find:** both pages' consumer-rule text; the trigger in `migrations/postgres/016_the_change_feed_is_written_by_triggers.sql` and the feed's transaction-id order; `engine/the_change_feed_read_harness_test.go`'s `changeFeedConsumer.apply`; the engine write paths that perform an unrelated write before writing a run created after it (search for the interleaving the issue names); §5's `TestAnInvertedPairOnOneRunConvergesToTheLaterChange` (the inverted-pair test that exists).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4720` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Answer the question with a measurement, not a reading:** determine whether an engine write path can commit a run's `created` row with a `change_seq` lower than a `changed` row already delivered (READ the store code, then a Go test against PostgreSQL that sets up exactly that interleaving — transaction A writes something unrelated, takes the lower xid, waits; B creates the run and commits; A changes it and commits). State the result MEASURED or UNMEASURED.
2. **One rule in both pages:** make `docs/design/change-feed.md` §5 and `docs/reference/change-feed.md` say the same thing, citing the test. If the design's rule is right, the page changes; if the page's is right, §5 changes and the "cannot be a created row" argument is corrected — say which, and why.
3. **Make the reference consumer agree:** `changeFeedConsumer.apply` in the harness implements whichever rule was chosen (an unconditional apply, or a compared one), so the page's reference consumer is not a rule the pages do not state.
4. **Tests:** the interleaving test (PG; skip-ledger fragment if dialect-parameterised — state it); the inverted pair still converges; a mutant that applies `created` the other way showing the intended red.
5. **One `changelog.d/` fragment only if a behaviour change ships** (a docs + test change ships none — say which).

**Not for this task:** any store or trigger change (unless step 1 shows a real defect — then stop and report it rather than fixing it here), the MySQL/SQL Server feed work, the SSE docs text, any migration.

## Acceptance

- The interleaving question is answered with a run (or explicitly UNMEASURED with the reason), and both pages state one rule citing it.
- The harness consumer implements that rule; the mutant shows the test would catch the other.
- `scripts/check-doc-consistency.sh` and the doc guards pass; no change-feed task was running beside it.

CONTRACT.md is binding and wins where this file and it disagree.
