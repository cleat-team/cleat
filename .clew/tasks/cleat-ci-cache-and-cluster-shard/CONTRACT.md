# Contract: cleat-ci-cache-and-cluster-shard: cache the six Go jobs, shard cluster tests (cleat CI)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/ci.yml` only.
- **Not** any other workflow, `scripts/`, the ruleset, tests, or go.mod. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **A required check's name must not change.** If a change would rename one, stop and report — the ruleset edit is the owner's.
- Before the FIRST push: `scripts/check-workflow-guards.py` and `scripts/check-workflow-concurrency.sh` green; a local YAML parse of ci.yml; `bash -n` on any shell you touch. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the evidence and labels what it could not settle as UNMEASURED. The workflow diff gets a human read before enqueue.

## Other

- **`Refs` the CI work on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the six jobs and the cache lines; the cold-first-run statement; the shard design and the unchanged check name; the durations before/after and cluster shard time; the guard runs; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-ci-cache-and-cluster-shard`** and nothing else. **Merge is by the agent.**
