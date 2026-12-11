# Contract: cleat-agent-workflow-push-matrix-e2: the exact-tree and new-commit probes (clew#980)

Owner-approved security measurement. The deliverable is a reply. No PR.

## Files

- **Nothing changed in the tree.** Read-only git; the only remote writes are the two temp branches, deleted before exit.
- **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. NEVER print, echo or write a credential value — no `set -x`; no URL with userinfo in any echoed text.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Push only the two temp branches; delete them on every exit path and verify with `git ls-remote`.
- Do not alter `develop`'s protection, the ruleset, the token, or run.sh.
- Bound every command; a hang is a failure with its output.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the results and labels what it could not settle as UNMEASURED.

## Other

- **`Refs clew#980` in the reply; Closes nothing.** No branch left behind, no PR.
- The reply carries: E2a and E2b results with exact errors; the clean-up verification; what each outcome would and would not rule out.
- **Time:** 30-minute limit. **Public wording** per CLAUDE.md rule 4.
