# Contract: cleat-4287-step-spec-use-crosscheck: cleat#4287: a use-side cross-check of the step-spec registry

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/step_dispatcher_test.go` (or a sibling `engine/*_test.go`) — the new cross-check and its fixtures. **Test-only; no production file changes.**
- **Not** `engine/*.go` production code, the existing scans' logic or messages, the registry list, any other guard, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./engine/ -run '<the set you state>'`. A guard you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4287` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the call sites and specs counted; the both-directions failures by name; the known-positive fixture's three results; the uncallable call sites (or zero); the changelog decision; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4287-step-spec-use-crosscheck`** and nothing else. **Merge is by the agent.**
