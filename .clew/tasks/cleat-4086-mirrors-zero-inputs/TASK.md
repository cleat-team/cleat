cleat#4086: `check-local-package-mirrors.py` fails (or says UNMEASURED) when it scans zero `file:` entries — a guard that passes over nothing is not a guard

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/check-local-package-mirrors.py` (the scan's input count and its summary output) and its `--self-test`; one `changelog.d/` fragment only if the repo's rules count a script change (say which). It must not run beside another task or pull request changing that script: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4086. **READ, verified at `develop`:** the script's own docstring says it: *"As of 42223c71 no tracked lock carries a `file:` entry -- 0 of 5 tracked package-lock.json files -- so the guard checks nothing today; it stays so the next one is checked."* It prints OK over **zero** inputs, which on any CI log is indistinguishable from a guard that checked and found nothing wrong. The issue's point: the guard must be able to say it did not look.

**READ at your head, and quote what you find:** the docstring and the scan (how inputs are counted, what the summary prints, what the exit code is today); its `--self-test`'s synthetic trees; **how CI calls it** (the workflow step and whether it checks the exit code or greps the output) — that decides fail vs UNMEASURED.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4086` on a line of its own, whose body says "Closes nothing."**

1. **A tripwire for zero inputs:** when the scan sees **zero** tracked locks carrying a `file:` entry, the output must not read as a clean pass. Choose and justify: a non-zero exit with a named message ("UNMEASURED: no tracked package-lock.json carries a file: entry — the guard checked nothing"), or an explicit `UNMEASURED` line that the CI step fails on. **Match how CI reads the script** (READ it); either way a human log reader must see it.
2. **Keep it useful for the next one:** when a lock does carry a `file:` entry, the drift check runs exactly as today, and the tripwire's message says how it clears itself (the convention that creates the entry).
3. **The self-test pins all three states:** a synthetic tree with zero `file:` inputs → the tripwire fires; a synthetic tree with a matching pin → OK; a synthetic tree with drifted copies → the failure it already pins. **Name each case.**
4. **One `changelog.d/` fragment** only if the rules count a script change; say which.

**Not for this task:** npm behaviour, the other guards, adding a lock, changing CI's job structure.

## Acceptance

- Zero inputs can no longer print as a clean OK; the three self-test cases are named with their output; the CI caller is quoted and the chosen behaviour matches it; every claim is READ / MEASURED / UNMEASURED; the script's `--self-test` passes.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
