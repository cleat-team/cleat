# Contract: cleat-ci-path-scoped-dryrun-cluster: docs-only PRs skip the two long jobs, checks still report (cleat CI)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/ci.yml`; ONE new classifier under `scripts/` with a `--self-test`.
- **Not** any other workflow, the ruleset, tests, go.mod, or other scripts. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **A required check must still report on every PR and merge_group, and its name must not change.** If a change would break either, stop and report — the ruleset edit is the owner's.
- The throwaway docs-only PR: clearly labelled, closed, never merged; say so in the body.
- Before the FIRST push: the classifier's `--self-test` green; `scripts/check-workflow-guards.py` and `scripts/check-workflow-concurrency.sh` green; a local YAML parse. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED. The workflow and classifier diffs get a human read before enqueue.

## Other

- **`Refs` the CI work on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the classifier's rules and fail-open cases; its self-test; the docs-only PR evidence (or UNMEASURED and why); this PR's run showing the affected path; the unchanged check names; the guard runs; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-ci-path-scoped-dryrun-cluster`** and nothing else. **Merge is by the agent.**
