cleat#4412: a missing `test-go/engine` skip-ledger line fails a PR, not only the nightly `-race` run

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/check-skips.sh`, `scripts/skip-ledger.d/`, the skip-budget tests, and the PR-time job definition only if no script-side shape suffices (then stop and name the owner push). It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4412: the `test-go/engine` skip-ledger key is checked only by the scheduled `-race` engine run; PR engine tests check `test-go/engine-tier1`, a different key. The nightly run was red for four days because tests merged on 11-20 added 11 unledgered skips under `test-go/engine`, and every PR stayed green. The next dialect-gated engine test repeats it.

**Read at your head:** `scripts/check-skips.sh` (how keys are selected and compared), `scripts/skip-ledger.d/`'s keys and how the scheduled run composes `test-go/engine`, the gate's PR-time skip step and `scripts/check-skip-budget.sh`, and the issue's three options.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4412` on a line of its own, whose body says "Closes nothing."**

1. Choose the smallest correct option and say why: (1) a PR-time job computes the `test-go/engine` key's skips (e.g. the Tier 1 engine PostgreSQL leg); (2) fold `test-go/engine` into `test-go/engine-tier1` if the sets are the same; (3) `check-skips` runs every ledger key whose package set a PR's changed tests fall into. **Prefer a script-side shape that needs no workflow edit; if the correct fix needs one, stop and name it as the owner push** (never edit a workflow here).
2. Make the check fail on an **unledgered** skip under the chosen key at PR time — reproduce with a fixture (an unledgered skip), show red before and green after.
3. Also give the scheduled job's failure comment the failing step's name (the issue's last paragraph: today it says "likely an ordinary test failure", pointing away from Skip budget) — only if that lives in a script this task may edit; otherwise name it.
4. **One `changelog.d/` fragment** if the change ships.

**Not for this task:** the ledger's own rules, any test's skip reason, any migration.

## Acceptance

- An unledgered `test-go/engine` skip fails a PR-time check, shown by a red-before fixture; the ledgers still pass as they are.
- The chosen option and its limits are stated; any workflow registration is named, not edited.
- `bash -n`/`shellcheck`, the script's self-test, the guards.
