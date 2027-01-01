cleat#4034: check-pr-routed-sha.py fails on a ROUTED line that is not a comment's first line (instead of silently passing)

Read cleat#4034, `scripts/check-pr-routed-sha.py` (its docstring ~:1-35: first-line-only detection ~:53, `--require-routed`, the exit codes, the `--self-test` cases), `.github/workflows/ci.yml:1300-1301` (the guard runs `--self-test`, then the script on the PR without `--require-routed`), and cleat#4030 (a PR whose routing comment carried `ROUTED … <sha>` at the END of a summary body; the guard found no ROUTED and exited 0 — lint green on a check that measured nothing).

**The gap (keep first-line-only detection).** A sentence that mentions ROUTED mid-body must not count; that is the right rule. But "no ROUTED comment yet" and "a ROUTED line in a form the guard cannot read" are different states, and today both exit 0.

**For this task.** ONE PR to `develop`, READY, `Closes #4034`, branch `feature/cleat-4034-routed-sha-midbody`:

1. **The narrow fix.** When no comment's first line starts with `ROUTED`, but some comment has a line matching `^ROUTED\b` AFTER its first line and that line contains a 40-hex sha: exit **1** with a message naming the comment id and the line number (e.g. "a ROUTED line was found on line N of comment <id>; the convention is the FIRST line, so this guard cannot read it — re-post it with ROUTED as the first line"). Stay exit **0** when no comment has such a line at all (a PR not yet routed), and keep `--require-routed`'s behaviour. A quoted "ROUTED" mid-sentence (not at line start) stays exit 0; a ROUTED line with no 40-hex sha follows the script's existing rules (say which).
2. **Self-tests.** Add cases to the script's `--self-test` the way the existing ones are written: the #4030 shape (ROUTED on the last line with a full sha → 1); a FINAL body quoting "ROUTED" mid-sentence → 0; the not-yet-routed PR → 0; and keep every existing self-test passing. Show the mutant (revert the new check) making the #4030 case return 0 again, then restore.
3. **Verify** (each command with its result line): `python3 scripts/check-pr-routed-sha.py --self-test`; the script run on a captured #4030-like body; `scripts/pre-push-guards.sh` for the changed paths (and `make lint` if it triggers anything for `scripts/`; name what ran); `python3 scripts/check-changelog-fragments.py` (read its header; add `changelog.d/4034-*.md` if required — a CI guard change may be exempt, say).
4. **Not in scope:** widening detection to the whole body (rejected in the issue), requiring a ROUTED before Lint passes, the CI workflow's flags, other guards.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4034` on its own line; body: the change, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
