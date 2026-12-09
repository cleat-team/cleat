cleat#4011: `cleatctl deploy`'s broken refusal line, a no-op MySQL DSN swap, and the how-to's overstated promise — each re-derived at the head first

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleatctl/deploy.go` (the refusal text), the deploy tests' DSN swap and the test that asserts the scratch database, and `docs/how-to/deploy-workflows.md`; one `changelog.d/` fragment only if the repo's rules count it (say which). It must not run beside another task or pull request changing those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4011, three findings from #4004's review. **It is an old issue: re-derive each defect at your head and say which are still real before fixing any.** The second is the one that matters — a test-isolation defect, not text.

1. `requireDeployPluginPorted` ends one line `…DO work on %s -- deploy the module` and begins the next `Use those, or run this command against PostgreSQL.` — the sentence is broken.
2. `swapDSNDatabase` parses with `net/url`; MySQL's conventional DSN (`root:cleat@tcp(host:3306)/cleat`) has no scheme, so `url.Parse` returns it **opaque** and setting `u.Path` rewrites nothing — the mysql arm runs against the environment's shared database, not the scratch one.
3. `docs/how-to/deploy-workflows.md` says `cleat deploy` is "PostgreSQL-only, and it says so"; whether the message names the dialect depends on the DSN form.

**READ at your head, and quote what you find:** the refusal string's exact bytes; `swapDSNDatabase` and every caller; how `testutil.TestDB` names the scratch database and how the test could prove which database the store opened; the how-to paragraph; and whether `mysql.ParseDSN`/`FormatDSN` are already imported anywhere in the tree.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4011` on a line of its own, whose body says "Closes nothing."**

1. **A table of the three findings: still real or not, with the head's evidence.** Fix the real ones; for any that moved, say where.
2. **The refusal text:** end the first line at `…DO work on mysql.` (or whatever the dialect argument renders) so no sentence dangles; a test pins the rendered message.
3. **The MySQL DSN swap:** parse/format MySQL's native DSN with `mysql.ParseDSN`/`FormatDSN`; keep `net/url` for PostgreSQL and SQL Server (URL-shaped). **A test asserts the store opened the scratch database** — not merely that the string changed.
4. **The how-to:** stop promising a diagnosis it does not always give — soften the claim or quote the measured message for a MySQL DSN; say which and show the measurement.
5. **One `changelog.d/` fragment** only if the rules count it; say which.

**Not for this task:** changing deploy behaviour, other dialects' DSN handling beyond the swap, the CI workflows.

## Acceptance

- Each of the three is re-derived with evidence; the real ones are fixed; the refusal message no longer dangles; the mysql arm provably runs on its scratch database; the how-to's promise matches the measured message; tests are named with their output; every claim is READ / MEASURED / UNMEASURED.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
