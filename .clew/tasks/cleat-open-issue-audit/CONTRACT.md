# Contract: cleat-open-issue-audit: the unassigned backlog, pass 1 (cleat#4931)

The base is current `develop`, read only. The deliverable is a comment on cleat#4931; there is no PR and no branch.

## Files

- **None changed.** Read any tree file; write nothing to the repo (a scratch file under `$TMPDIR` is fine).
- The only writes are: one comment on cleat#4931 via `gh issue comment`.
- **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Read-only git (`git log`, `git show`, `git grep`, `git diff`); no checkout of another branch, no worktree changes. `gh issue view`/`gh issue comment`/`gh api` (read) only.
- No builds, no tests needed for this pass; if you run one, bound it and say why.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer re-reads the evidence lines and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4931` in the reply; Closes nothing.** No PR, no branch, no push.
- The comment carries: the pass-1 window (25 lowest-numbered unassigned issues, listed); the three lists; every "fixed" with full sha + proving line; the known-live three explained.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4.
