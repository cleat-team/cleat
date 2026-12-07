# Contract: cleat-4816-ws-dependabot-bump: cleat#4816: the two examples' ws is past GHSA-37g9-w4hg-h9qr

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `examples/integration-hub-dbos-port/{package.json,package-lock.json}` and `examples/order-lifecycle-dbos-port/{package.json,package-lock.json}` (lockfile-first; `package.json` only for an `overrides` entry), one `changelog.d/` fragment.
- **Not** any Go code, `engine/`, the product's own dependencies, any other example, or `deploy/`, `CHANGELOG.md`, `.github/workflows/`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never read, print or copy any credential, sealed state or key.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. An open transaction a test holds is closed on every exit path.
- A mutant is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet` on the packages you touched, the package's tests, and the tree-scanning guards (`scripts/check-skips.sh`, the doc-comment guard, the `cmd/cleat` fixture test). A guard you did not run is UNMEASURED.
- **This task needs no container beyond what its own checks require; state in the PR (with `docker ps -a` before/after) what you created.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4816` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the per-test mutant list with the red test names (where tests apply), each command with its result line, the per-claim status, a **"Deviations"** section (or "none"), a **"Not done"** section, and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4816-ws-dependabot-bump`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
