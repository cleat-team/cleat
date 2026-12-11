# Contract: cleat-agent-workflow-push-matrix: which transport allows a workflow file (clew#980)

Owner-authorised security measurement. The base is `origin/develop`; the deliverable is a reply (and, if the token allows, a comment on clew#980). No PR.

## Files

- **Nothing on `develop`, `main`, `release/*`, or any existing branch.** One throwaway branch `agent-token-matrix-<UTC>` carrying a new `.github/workflows/token-matrix-probe.yml` and, for probe B only, one comment line added to `.github/workflows/ci.yml`; both reverted/deleted before exit.
- **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. NEVER print, echo or write a credential value — no `set -x`, no URL containing the token in any echoed text, no `git remote -v` output unmasked.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Push only the throwaway branch; delete it on every exit path and verify with `git ls-remote`.
- **Do not alter `develop`'s protection, the ruleset, the token, or run.sh.**
- Bound every command; a hang is a failure with its output.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the matrix and labels what it could not settle as UNMEASURED.

## Other

- **`Refs clew#980` in the reply and any comment; Closes nothing.** No branch left behind, no PR.
- The reply/comment carries: probes A–D with exact errors; the token KIND; the effective insteadOf lines; the clean-up verification.
- **Time:** 45-minute limit. **Public wording** per CLAUDE.md rule 4.
