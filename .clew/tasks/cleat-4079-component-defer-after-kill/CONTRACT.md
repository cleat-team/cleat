# Contract: cleat-4079-component-defer-after-kill: cleat#4079: a killed component guest's defers

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/component_cgo.go`, `engine/backend_wasmtime.go` (the kill sites only), their tests and fixtures, one `changelog.d/4079-*.md` fragment, and `ABI.md` / the tier documentation **only if** the component model cannot drain after a kill.
- **Not** the core-module defer path, the SDKs beyond what the fix requires, any migration, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the touched packages' tests, and the guards; the fixture build is documented with its container and `componentize-py` pin. A check you did not run is UNMEASURED.
- State in the PR, with `docker ps -a` before/after, every container you created (the fixture build) and that you removed only those.

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4079` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the falsifying test red; the measurement of re-entry after a trap; the branch taken (drain or documented refusal) and why; the log fix; the mutant with its red name; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 210-minute implementation limit; over 180 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4079-component-defer-after-kill`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
