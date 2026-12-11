# Contract: cleat-4766-tier1-umbrella-rerun: the gate's verdict survives a rerun attempt (cleat#4766)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/tier1-gate.yml` (the `tier1` umbrella job); `scripts/` for one new or amended verdict script with a `--self-test`.
- **Not** the shard jobs' test contents; other workflows. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **A workflow push refused is not a reason to amend, squash or force-push: leave the commit and report branch + full sha + the exact refused command + the PR body.** The owner lane pushes.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Before the FIRST push: the verdict script's `--self-test` green; the repo's workflow guards (`scripts/check-workflow-guards.py` or what the tree names) green; a local YAML parse. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4766` on a line of its own.** READY when a PR exists; otherwise the result carries the same body plus the refused push and the sha.
- The body carries: the failure recap; the adopted fix and why the other candidates do not fit; the self-test fixtures and output; the guard runs; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4766-tier1-umbrella-rerun`** and nothing else. **Merge is by the agent** once a PR exists.
