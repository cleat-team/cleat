# Contract: cleat-4464-pip-version-message: cleat#4464: the skip names pip's interpreter

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat/vet_python_hint.go`, `cmd/cleat/an_agent_python_requirements_txt_resolves_test.go`, their tests, one `changelog.d/` fragment.
- **Not** the SDK's `requires-python`, other hint branches, the gate's scripts, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./cmd/cleat/`. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR (with `docker ps -a` before/after) that you created none.

## Review phases

**Review phases read and think. They start no container, run no test and no build, and do not check out the branch.** A reviewer reads the diff and labels what it could not settle as UNMEASURED; a command it wants run is a finding for the implementer.

## Other

- **`Refs #4464` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the before/after message; the red-then-green case; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 90-minute limit. **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4464-pip-version-message`** and nothing else. **Merge is by the agent.**
