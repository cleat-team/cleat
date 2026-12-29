cleat#5372: NOTICE points at the pre-rename github.com/rcownie/cleat — change it to github.com/cleat-team/cleat (owner decision)

Read cleat#5372 and `NOTICE` at the pushed head under `origin/develop` (5 lines; line 5 is `https://github.com/rcownie/cleat`). Owner confirmed 2026-12-29 that the attribution URL should be `https://github.com/cleat-team/cleat`, matching every other file in the repo.

**1. Fix the URL.** Change only the URL on `NOTICE` line 5 from `https://github.com/rcownie/cleat` to `https://github.com/cleat-team/cleat`. Keep the file's wording and the copyright line as they are.

**2. Check the sweep.** `git grep -n "rcownie/cleat" -- NOTICE README.md ARCHITECTURE.md CLAUDE.md CONTRIBUTING.md SECURITY.md docs/ LICENSE LICENSING.md` (and the tree if you wish): the only other hits are dated history (`REVIEW-2026-08-09.md`, `IMPROVEMENT-PLAN-CLOSED.md`) — leave those alone and say so in the PR. If another current-state file names the old URL, report it in the PR body (do not edit it here unless it is NOTICE).

Verify: `git diff` shows NOTICE one line; `grep -n "github.com/" NOTICE` prints the new URL; the repo's docs/tree guards; no code change, so no build or test. Out of scope: everything else (the other docs-wave tasks own the other files).

PR: READY; `Closes #5372` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), every file:line true at the pushed head; branch `feature/cleat-5372-notice-url`; merge by the agent; never merge on red. Docs-only: light merge gate (D58).
