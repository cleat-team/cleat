# Contract: cleat#4553: the change feed's retention setter and reset-epoch (slice 3b, PostgreSQL only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **One new** `migrations/postgres/` file (the next free number at your head). **Not** an edit of 014, 015 or 016.
- `cmd/cleatctl/`: one new file for the `change-feed` command group, `main.go` and `ported.go` (the registrations), the tests, and any census file their guards name (READ which).
- The tests in `engine/` (new files beside the switch's tests), `scripts/skip-ledger.d/` fragments for single-dialect tests.
- `docs/operations/change-feed.md`, one `changelog.d/` fragment, and a document that lists the `cleatctl` commands only if one does (READ).
- **Not** `cmd/cleat-worker/`, `engine/store_change_feed*.go` (the sweeper and the read), the triggers or the producer, any MySQL or SQL Server file, `docs/design/change-feed.md`, `tiers.yaml`, the audit-log plugin, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`, the SDKs, the release notes on `release/v0.6.1`.
- **Acceptance's "each new test is shown red before and after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **These tests need a real PostgreSQL: start ONE PostgreSQL container at a time, named `cleat-cleat-4553-slice3b-retention-setter-and-reset-epoch-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **A test that can allocate without bound (a mutant that breaks a loop, a runaway query) has a short `-timeout` and a memory bound, and is run with `-run` naming only that test; one such test once filled this machine's swap.**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4553`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4553" or any negated closing reference.
- **The branch is `feature/cleat-4553-slice3b-retention-setter-and-reset-epoch`** and nothing else: do not push a branch with another prefix (an extra branch opens a second pull request for one task).
- **Public wording:** the PR, its commits, the tests and the documents follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for the restore test, another dialect, `wait`, or a per-tenant retention: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
