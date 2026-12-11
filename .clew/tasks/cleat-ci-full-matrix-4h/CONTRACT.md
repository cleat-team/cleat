# Contract: cleat-ci-full-matrix-4h: breadth on a 4-hourly sweep, per-PR heavy jobs path-gated (cleat CI)

The base is current `develop` (after `cleat-ci-cache-and-cluster-shard` merges, merge develop in rather than re-deriving it). The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.github/workflows/full-matrix.yml` (new); `.github/workflows/ci.yml` and the other PR workflows' heavy jobs; ONE classifier under `scripts/` with a `--self-test`.
- **Not** the ruleset, tests, engine, go.mod, or other scripts. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **A required check must report on every PR and merge_group, and its name must not change.** If a design would break either, stop and report — the ruleset edit is the owner's.
- **A workflow push refused is not a reason to amend, squash or force-push: leave the commit and report branch + full sha + the exact refused command + the PR body.** The owner lane pushes.
- The docs-only evidence PR: clearly labelled, closed afterwards, never merged; say so.
- Before the FIRST push: the classifier's `--self-test`; every repo workflow guard; a local YAML parse. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff, the guards and the evidence; the workflow diffs get a human read before enqueue.

## Other

- **`Refs` the CI work on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the workflow and the path-gating table; the divergence guard; the four evidence items; the guard outputs; Deviations (or "none"); Not done (including any job left ungated and why).
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-ci-full-matrix-4h`** and nothing else. **Merge is by the agent.**
