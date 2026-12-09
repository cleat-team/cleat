cleat#4876: the changelog guard's `pull_request` path fetches the PR body from the API like the merge-queue path, and fails closed when it cannot

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `.github/workflows/ci.yml` (the Lint job's changelog-fragment step) and `scripts/check-changelog-fragments.py` / its self-test only if the new case needs a seam there; one `changelog.d/` fragment only if the repo's rules count a CI/guard change (say which). It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4876 (filed 2026-12-09 by the coordinator from #4874's red). The guard's two event paths disagree:

- `.github/workflows/ci.yml:906` binds `PR_BODY: ${{ github.event.pull_request.body }}` — the payload as of the run's creation — and the `pull_request` branch (`:913-918`) passes it straight to `scripts/check-changelog-fragments.py`.
- The `merge_group` branch (`:920-936`) instead fetches the live body with `gh api ... --jq '.body // ""'` into a file and **fails closed (exit 2, UNMEASURED)** when the fetch fails.
- A re-run replays the original event payload, so a body edited after the run was created can never be seen: the guard's own advice ("put `no-changelog:` in the body") is unfollowable on a re-run. MEASURED on #4874: attempt 2 failed the guard while the live body passes (`OK: changelog guard (25 changed path(s) read)`).

**READ at your head, and quote what you find:** the whole changelog-fragment step, both branches; `scripts/check-changelog-fragments.py`'s `--body-file` handling and the self-test that already covers the queue path against a stand-in `gh`; and how `EVENT_NAME`, `PR_NUMBER`, `PR_BODY`, `QUEUE_REF` are set.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4876` on a line of its own.**

1. In the `pull_request` branch, fetch the body through the API **exactly as the merge-queue branch does** — `rm -f` the file first, then `gh api "repos/${GITHUB_REPOSITORY}/pulls/${PR_NUMBER}" --jq '.body // ""' > /tmp/pr-body.txt`, and on a failed fetch print the UNMEASURED line and `exit 2`. Do not invent a third shape; copy the queue one.
2. Leave everything else in the step unchanged (the file list fetch, the self-tests, the merge-queue and the else branches).
3. **A self-test case:** a body edited after the event is read live (the stand-in `gh` serves the edited body while the payload env holds the stale one), and **a failed fetch is a finding/unmeasured, not a pass**. Name the test.
4. **Show the evidence you can:** the guard's whole self-test output; `python3 scripts/check-changelog-fragments.py --files-file … --body-file … --branch … --pr-number …` against a live body and against a stale one; the yaml diff. Say plainly that GitHub only exercises the workflow on a PR, so the workflow change itself is UNMEASURED until a PR runs it.
5. **Mutant:** revert the fetch to `printf '%s' "$PR_BODY"` in a scratch copy and show the new self-test go red.

**Not for this task:** anything in the agent, the service, or the repositories' code; any other guard; any migration.

## Acceptance

- The `pull_request` path reads the body live and fails closed when it cannot; the self-test pins both directions; the mutant reddens the new case; every claim labelled READ / MEASURED / UNMEASURED (the workflow itself is UNMEASURED until a PR runs it).
- The guard's self-test passes, and `gofmt`/vet are not touched by this change (no Go changes expected — say if that is wrong).

CONTRACT.md is binding and wins where this file and it disagree.
