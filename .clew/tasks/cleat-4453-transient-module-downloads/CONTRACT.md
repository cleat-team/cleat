# Contract: cleat-4453-transient-module-downloads: transient sum.golang.org and registry failures inside test and guest builds are retried from a warm cache

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- the module-download path inside tests and guest builds (a shared helper or `scripts/`), its callers, tests, and the CI steps only if a script-side fix cannot reach them (then stop and name it).
- **Not** the module graph, any test that measures CI duration, any migration, `CHANGELOG.md`, any `.github/workflows/` file (a change that needs one is stopped on and named), `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: the touched files' checks (the script's self-test and shellcheck for a shell change; `gofmt`/`go vet`/the package's tests for Go), plus the guards the change trips (`scripts/check-skips.sh`, the changelog guard, the doc guards). A check you did not run is UNMEASURED.
- **This task needs no container beyond what its own checks require; state in the PR (with `docker ps -a` before/after) what you created.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4453` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the reproduction (red before), the fix, each mutant with its red name, each command with its result line, the per-claim status, a **"Deviations"** section (or "none"), a **"Not done"** section, and the containers statement.
- **Time:** 120-minute implementation limit; over 100 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is feature/cleat-4453-transient-module-downloads** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
