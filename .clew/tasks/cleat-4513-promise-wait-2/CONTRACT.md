# Contract: cleat#4513: GET /api/workflows/:id/promises/:promiseId reads one promise and, with wait, holds the request until the promise settles (long-poll)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `cmd/cleat-worker/server.go` (the `promises` cases of the route table, the counter and its cap field on `apiServer`, the new handler may live in a new file beside `state_version_wait.go` instead: prefer that); one new file in `cmd/cleat-worker/` for the handler; the store method for "does this promise belong to this run" **only if the READ shows the existing methods cannot answer it**, in `engine/store_interface.go` and the three stores' promise files (`engine/store_promises.go` and the MySQL and SQL Server equivalents) with a parity test; the tests; skip-ledger fragments if a test is single-dialect; `docs/how-to/call-an-update.md`, the one reference page that lists the promise routes; one `changelog.d/` fragment.
- **Not** `POST .../update/:name` or `handleUpdate*`, `cmd/cleat-worker/state_version_wait.go` and its constants, `cmd/cleat-worker/changes_route.go`, any migration, the ABI, `wasm/`, the SDKs, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`, the release notes on `release/v0.6.1`.
- **Acceptance's "each new test is shown red before and after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Prefer tests with no database.** If a test needs a real store, start **one PostgreSQL container at a time, named `cleat-cleat-4513-promise-wait-2-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`).** MySQL and SQL Server are covered by the pull request's CI jobs.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.** After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; a wait the test measures uses a stated tolerance, not a sleep to "let it settle". A request or goroutine a test starts is ended on every exit path.
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4513`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4513" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the documents follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for the POST `?wait=` form, a LISTEN/NOTIFY wake-up or a combined cap: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
