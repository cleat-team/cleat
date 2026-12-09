cleat#3680: a bare migration citation that resolves to the wrong file is a finding — the guard's resolution rule stated, both directions pinned

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/check-postgres-migration-citations.py` (the bare-citation resolution and its reporting) and its `--self-test`; one `changelog.d/` fragment only if the repo's rules count a guard change (say which). It must not run beside another task or pull request changing that script: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#3680. The guard handles the `migrations/postgres/NNN_name.sql` path form, but a bare "migration NNN" that resolves to the screen the day it is written **never enters the baseline**, so the guard cannot see it (the script's own docstring says so). The issue: a wrong-resolving bare citation is exactly the case the baseline cannot catch.

**READ at your head, and quote what you find:** the guard's whole resolution rule for a bare citation (the anchor/precedence order the script documents), what it accepts, what it baselines, and what `--update`/`--accept-resolved` do; then the `--self-test`'s synthetic corpora.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #3680` on a line of its own, whose body says "Closes nothing."**

1. **State the resolution rule** a bare citation uses today, quoted from the script, and decide whether it is the right one — say why, and change it only with the both-directions evidence.
2. **Make a wrong-resolving bare citation a finding at check time** (not only through a baseline diff): a bare citation whose resolved file is not the one the author meant must fail with a message naming what it resolved to. A correct bare citation still passes.
3. **Pin both directions** in the `--self-test`: a synthetic corpus with a correct bare citation → pass; one with a wrong-resolving bare citation → fail with the named message; the baseline and `--accept-resolved` paths unchanged.
4. **One `changelog.d/` fragment** only if the rules count a guard change; say which.

**Not for this task:** the path-form citations, the CI wiring, adding or editing real citations.

## Acceptance

- A wrong-resolving bare citation fails at check time with its resolution named; a correct one passes; the self-test covers both and the existing cases still pass; every claim is READ / MEASURED / UNMEASURED.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
