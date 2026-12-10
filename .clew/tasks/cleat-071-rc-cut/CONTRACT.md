# Contract: cleat-071-rc-cut: land the 0.7.1 cut on release/v0.7.1 (changelog fold, version stamps, merge commit)

The base is `04737cc9e3f4e86e8312aab4640bbfbc8b16706c` (develop's head, where `release/v0.7.1` was created). The PR targets `release/v0.7.1` and is merged as a **merge commit**.

## Files

- `CHANGELOG.md`; the release version-stamp files (the previous release's stamp PR and `check-sdk-version-agreement.py` name them); every `changelog.d/` fragment (deleted by the fold).
- **Not** any `.go`/`.rs`/`.py` source or test (a version constant that IS a release stamp is in scope, nothing else); `deploy/`; `.github/workflows/`; `go.mod`/`go.sum` except a release-stamp require if the previous cut updated one (say which).
- **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print, log or commit a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use your own `git worktree`. **Never force-push, never delete or move `release/**`, never create a release branch** (the `release branches` ruleset cannot delete one).
- Before the FIRST push: the changelog guard on the cut PR as the runbook says, `check-sdk-version-agreement.py --expected 0.7.1`, the release-stamp grep, `bash -n` on any script you touch (none expected). A guard you did not run is UNMEASURED.
- **This task needs no container**; reading a registry digest with `docker buildx imagetools inspect` starts none — say which command you used.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the design of the cut against the runbook and labels what it could not settle as UNMEASURED.

## Other

- **The PR body says "Closes nothing."** and carries the guard lines the runbook lists if needed. READY, not a draft.
- The body carries: the fold's output; the stamp list with old→new; the SDK agreement output; the changelog guard's output; the merge method used and the merge commit; the landing verification; the rc tag, the full rc sha and the index digest, with the `Develop Image` run id; Deviations (or "none"); Not done (release PR, tags, back-merge, clew pin, dogfood).
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **Merge is by the agent, as a merge commit.**

