# Contract: cleat-4515-s5-metrics: cleat#4515 S5: per-service call metrics, and the operation label removed

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/setup.go` (the declared-call settlement points and the per-call Info log), `engine/durablecalls.go` (the retry counter attributes), `monitoring/prometheus/metrics.go`, `monitoring/grafana/dashboard.json` (the one panel at ~line 1772), new/edited tests under `monitoring/prometheus/` and the package that exercises the call path, one `changelog.d/4515-*.md` fragment.
- `docs/` only if a page states the removed label or the panel's grouping; name the page and quote the before/after.
- **Not** `cmd/cleat-worker/config.go`, any migration, any flag, `tiers.yaml`, `ABI.md`, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never read, print or copy any credential, sealed state or key.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet` on the packages you touched, the touched package's tests, and the tree-scanning guards this slice trips (`python3 scripts/check-changelog-fragments.py`, `scripts/check-skips.sh`, and the monitoring guards named in the task). A guard you did not run is UNMEASURED.
- **This task needs no container beyond what its own tests require; state in the PR (with `docker ps -a` before/after) what you created.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4515` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the per-outcome test and mutant list with red test names, each command with its result line, the per-claim status, a **"Deviations"** section (or "none"), a **"Not done"** section, and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4515-s5-metrics`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
