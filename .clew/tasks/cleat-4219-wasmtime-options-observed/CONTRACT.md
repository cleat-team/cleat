# Contract: cleat-4219-wasmtime-options-observed: cleat#4219: observe the wasmtime options or record the decision

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/`'s `wasmtimeOptionsFromFlags` and its comment; new or extended tests beside the #4217 test; one `changelog.d/` fragment only if production code changes.
- **Not** the defaults or the flags' semantics, #4217's memory-limit test, any other backend, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it waited for; timing assertions follow the repo's rule (assert the error, not the elapsed time).
- A mutant is applied to your working tree only, shown red, and reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./engine/` (the set you state), the guards. A guard you did not run is UNMEASURED.
- **A test that needs the stock test database starts ONE container, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED; a command it wants run is a finding for the implementer.

## Other

- **`Refs #4219` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the per-option table (observed by which test / deliberately not, why); the mutants with red names; the negative controls and what each changes; the changelog decision; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit; over 150 minutes, stop and report what is done. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4219-wasmtime-options-observed`** and nothing else. **Merge is by the agent.**
