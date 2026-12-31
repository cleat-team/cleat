# Contract: cleat-5368-docs-link-and-gomod-checks (docs link/anchor/path checker over every tracked *.md; nested go.mod self-require check)

serial-after: cleat-5345-skip-guards-from-base

The base is current `develop` after #5345 merges (it edits `.github/workflows/ci.yml`). The PR targets `develop`. Nothing touches `release/*`.

## Files

`scripts/check-app-design-docs.py`, `scripts/check-doc-consistency.sh`, the new markdown-link checker `scripts/check-markdown-links.py` (rename only if the repo's naming calls for it — say so in the PR body), the new nested-gomod checker `scripts/check-nested-gomod-pins.py`, a known-hits ledger file if used (name it, e.g. `scripts/markdown-links-known-failures.txt`), `.github/workflows/ci.yml` (only if the step cannot go through `scripts/check-doc-consistency.sh`), and — only if you take option (a) — `go.mod`, `go.sum`, `cleat/go.mod`, `cleat/go.sum`, `cleat/backendkit/go.mod`, `cleat/backendkit/go.sum`, `tests/cross-language/go.mod`, `tests/cross-language/go.sum`, `tests/plugin-harness/go.mod`, `tests/plugin-harness/go.sum`. No `changelog.d/` fragment unless a guard requires one (docs/CI-only; say so on its own line in the PR body).

**Not**: fixing the documents the checker finds (a known-hits ledger or a follow-up instead), the existing rules of `check-app-design-docs.py`, the ABI checks in `check-doc-consistency.sh`, any doc outside the ledger. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The new checker runs on every tracked `*.md`; the GitHub `#L<N>` permalink class and the verified exemptions are not re-flagged; the measured hit count on develop is quoted and the check is green (ledger or fixes).
- `--self-test`/`--mutation-test` cover the new rules; Lint runs them through `check-doc-consistency.sh`.
- The nested-gomod rule is stated in the PR body and measured on today's tree; (a) pins fixed and all modules build/vet, or (b) known-hits ledger with the named follow-up.
- Only the listed files changed; each command with its result line.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the rules, measured hit counts, the pin decision, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5368-docs-link-and-gomod-checks` and nothing else. Merge is by the agent; never merge on red.
