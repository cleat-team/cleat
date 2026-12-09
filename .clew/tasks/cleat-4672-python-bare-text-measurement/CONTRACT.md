# Contract: cleat-4672-python-bare-text-measurement: cleat#4672: what a Python guest sees on a failed bare-text result, measured and documented

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- One documentation passage (`docs/reference/sdk-api.md` or `docs/how-to/call-an-update.md`) and, if stable, one test or fixture under `engine/` or `python-sdk/tests/`. **No production code.**
- **Not** the host's refusal, the SDK's raise behaviour, the promise/row semantics, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own.
- Before the FIRST push: the measurement run; the docs' own checks; `gofmt`/`go vet` for any Go file. A check you did not run is UNMEASURED.
- **Start ONE container at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path, no other database's container.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4672` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 150 minutes. **Merge is by the agent.**
- Body: the measurement (command, output, the guest's observations); the docs before/after; the test or its absence and why; the per-claim status; containers.
