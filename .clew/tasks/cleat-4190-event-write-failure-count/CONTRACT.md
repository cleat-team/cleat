# Contract: cleat-4190-event-write-failure-count: cleat#4190: pin the event-write failure count

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- A test in `engine/` beside the existing quota test (or in the same file), plus whatever test-only recorder it needs. **No production file changes.**
- **Not** `engine/lifecycle.go`, `engine/store_event_write.go`, the latch, the failure path, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- The mutant (latch removal) is applied to your working tree only, shown red, and reverted before the commit (`diff -q` against a copy); use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the test set you state. A check you did not run is UNMEASURED.
- **A test that needs the stock test database starts ONE container, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path**; state what you created and that each is gone.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4190` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the recorder's wiring; the count assertion; the mutant's red output with the count 2; the existing test quoted green; the changelog decision; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4190-event-write-failure-count`** and nothing else. **Merge is by the agent.**
