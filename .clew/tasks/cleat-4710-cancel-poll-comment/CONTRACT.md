# Contract: cleat-4710-cancel-poll-comment: cleat#4710: the cancel-poll test's comment matches what it pins

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat-worker/a_cancel_poll_after_a_resume_replays_on_a_real_worker_test.go` (comment; the import line only if measured as needed); one `changelog.d/` fragment or an explicit `none`.
- **Not** the engine-side test, `engine/durablecalls.go`, `cleat/runtime_workflow.go`, any production code, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, the test. A check you did not run is UNMEASURED.
- **A test that needs a database starts ONE container, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4710` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 60 minutes. **Merge is by the agent.**
- Body: the before/after comment; the test's result; the import decision; the changelog decision; containers.
