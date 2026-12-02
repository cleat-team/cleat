# Contract: cleat#4691: a poll after a resume must see a cancel, and the answer must replay

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `engine/signaller.go`, `engine/types.go`, `engine/store_events.go`, `engine/compaction.go`, `engine/lifecycle.go` (only if the step needs it), `engine/replay_frontier_test.go`, the new and changed tests and the fixture, `cmd/cleat-worker/a_dag_run_reports_every_task_on_a_real_worker_test.go`, `docs/design/replay-step-dispatcher.md`, `docs/reference/sdk-api.md`, the doc comment in `cleat/dagrun/dagrun.go`, `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4691-cancel-poll-replay.md` fragment (it carries the rollback note).
- **Not** any migration, any store file other than the event write and read arms, `engine/scope.go`, `engine/durablecalls.go`, `engine/heartbeats.go`, `cleat/embedded/`, `cleat/localdev/`, clew, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **Not** dagrun's API or its advice to prefer `PollSignal`: correct only the statements the new behaviour makes false.
- **The event code is a stored format and is never reused:** take a free number and say which in the PR.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4691-cancel-poll-replay-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs (the task text says how to use them).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id.
- A test that waits for a goroutine, a worker or a child run has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Closes #4691`** on a line of its own, and **no negated closing reference** ("does not close #N" is read as closing the issue).
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a migration, a store file beyond the event arms, or another dialect's fixture: that is a finding, said at the top of the PR body.**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
