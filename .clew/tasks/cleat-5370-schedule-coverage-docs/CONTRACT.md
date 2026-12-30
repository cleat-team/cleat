# Contract: cleat-5370-schedule-coverage-docs (troubleshooting entry for the schedule-coverage startup errors; reference page for cmd/cleat-coverage-controller)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/troubleshooting.md`, `docs/reference/coverage-controller.md` (new; or the sibling name you choose — name it in the PR body), `docs/index.md` (only if reference pages are listed there). No `changelog.d/` fragment (docs-only; say so on its own line in the PR body).

**Not**: any Go code (`cmd/`, `internal/`, `engine/`), `docs/design/schedule-coverage-guard.md`, `docs/reference/worker-config.md` (a sibling task owns it), the generalised docs checker (#5368), any credential value. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every flag, env-var name, registry field, route and error string in the new pages exists in the code at the pushed head (quote the `file:line` of each in the PR body).
- The troubleshooting entry's error strings match `cmd/cleat-worker/config.go` verbatim.
- `bash scripts/check-doc-consistency.sh`; markdownlint over the touched files; `bash scripts/lint.sh`; every new relative link resolves; only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the error list, the page's sections, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5370-schedule-coverage-docs` and nothing else. Merge is by the agent; never merge on red.
