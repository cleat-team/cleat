cleat#4699: the scheduled ./engine/... -race run is red on develop — find all 8 failing tests, fix what is real, and leave the skip budget honest

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/` (the tests and their harness) and, only where a skip is legitimate, `scripts/skip-ledger.tsv`; one `changelog.d/` fragment. It must not run beside another task or pull request that changes `engine/` or the skip ledger: if you find one open when you start, stop and say so.**

## Why this task exists

The scheduled **Engine Race Detector** run is failing on develop: run `46734929222` on `05825bfc`, no `WARNING: DATA RACE` in the output, but `passed=8115 failed=8`, and `scripts/check-skip-budget.sh` then fails because the skip ledger is at its budget. One failure is visible in the log: `TestForeignSessionsAnswersUnderPostgresConnectionExhaustion` — `connection budget exhausted after 95 held connections: pq: sorry, too many clients already (53300)`. A known-red scheduled signal hides real regressions.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4699` on a line of its own, whose body says "Closes nothing."**

**READ before you write:** run `46734929222`'s full log (all eight failures, not only the visible one); `scripts/check-skip-budget.sh` and the header of `scripts/skip-ledger.tsv`; the failing tests' harness code in `engine/`.

**What to build:**
1. **List the 8 failures** in the plan and in the PR, each on its own line, and classify each: a test/harness defect (fix it), an environment assumption that is wrong under `-race`/parallel scheduling (fix the test to be legal under the real environment), or a legitimate skip (ledger change, per the ledger's own rules — never to make a red test disappear).
2. **Fix the failures** so the scheduled run's evidence is green. The connection-exhaustion one is the anchor: the test holds connections while the package's pool is exhausted — bound it, serialise the conflicting part, or raise the limit the test itself uses, and say which and why.
3. **Keep the skip budget honest**: if and only if a legitimate skip is added/removed, update `scripts/skip-ledger.tsv` by its header's measurement procedure, and say the before/after numbers.
4. **Tests**: each fixed test, run alone with `-race -run` and a short timeout, shown red before and green after (name the red). Do not weaken an assertion to make it pass.
5. **One `changelog.d/` fragment** only if behaviour (not just tests) changes; otherwise say "tests only" in the PR body.

**Not for this task:** the `mirror.gcr.io` throttle (#4689/#4812 diagnosis), any workflow change, or the `CodeQL` alert.

## Acceptance

- All 8 failures accounted for; each fixed or (legitimately) skipped with the ledger rule applied.
- The package's tests and `scripts/check-skip-budget.sh` pass with the change; show both.
- Nothing is promoted.

CONTRACT.md is binding and wins where this file and it disagree.
