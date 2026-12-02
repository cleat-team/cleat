# Contract: cleat#3552: the idle backoff counts completed passes over the tenant list, with a configurable period (30 s by default)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `cmd/cleat-worker/rotating_claim.go`, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/config.go`, `cmd/cleat-worker/main.go` (only the flag's wiring), the new tests, `docs/reference/worker-config.md`, `docs/operations/tuning.md`, `docs/explanation/execution-engine.md`, `docs/design/resident-suspended-runs.md`, the comments in `cmd/cleat-worker/dispatch_nudge.go`, and one `changelog.d/3552-the-idle-backoff-counts-passes.md` fragment.
- **Not** `cmd/cleat-worker/notify.go` or the listener's wiring and tests, `cmd/cleat-worker/memory_controller.go`, any store or engine file, any migration, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **Not** `claimRotating`'s share of `limit` across tenants, the reaper and heartbeat loops, or `maxBatchSize`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **These tests need no database and no container.** If you decide one does, say why in the PR, start **one PostgreSQL container at a time, named `cleat-cleat-3552-pr1-idle-pass-period-<random>`, remove it with `docker rm -f -v` on every exit path, and start no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that waits for a goroutine or a tick has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". No test waits the real 30 s period: the sleep choice is a pure function for that reason.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #3552`** on a line of its own, and says **"Closes nothing."** Never write "does not close #3552" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for the listener, a store file or another dialect's fixture: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
