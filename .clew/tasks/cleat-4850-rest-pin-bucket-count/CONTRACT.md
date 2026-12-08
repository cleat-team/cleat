# Contract: cleat-4850-rest-pin-bucket-count: cleat#4850: the rest-bucket pins survive a bucket-count change

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/tier-gate.sh` (`rest_shard_names`, the pin table and its recipe comment) and its self-test, one `changelog.d/` fragment if the change ships.
- **Not** the bucket counts, any test's content, any `.github/workflows/` file, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `bash -n`, shellcheck, `scripts/tier-gate.sh --self-test`, `--verify-shard-coverage 8 --engine-buckets 4`, and the guards. A check you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4850` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the re-derivation (or the honest deletion), the guard with its red mutant, the before/after split, each command with its result line, the per-claim status, a **"Deviations"** section (or "none"), a **"Not done"** section, and the containers statement.
- **Time:** 120-minute implementation limit; over 100 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4850-rest-pin-bucket-count`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
