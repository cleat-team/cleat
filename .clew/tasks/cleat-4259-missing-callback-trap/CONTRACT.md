# Contract: cleat-4259-missing-callback-trap: cleat#4259: a missing callback entry traps; a nil handler does not

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/component_cgo.go` (the guard and its comment), its tests under `engine/`, one `changelog.d/` fragment.
- **Not** the dispatchers' handler-nil checks, `lookupCB`'s id minting, residency, any other callback path, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it waited for; it never sleeps to "let it settle".
- Mutants are applied to your working tree only, shown, and reverted before the commit (`diff -q` against a copy); use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the component tests you state (with any build tag), the guards. A check you did not run is UNMEASURED.
- **A test that needs a database or a component toolchain starts ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4259` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the two halves' behaviour with the tests that pin each; the Python and C# trap surfaces quoted; the release-before mutate's before/after counts and the silently-passing tests named; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 150-minute limit; over 120 minutes, stop and report what is done. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4259-missing-callback-trap`** and nothing else. **Merge is by the agent.**
