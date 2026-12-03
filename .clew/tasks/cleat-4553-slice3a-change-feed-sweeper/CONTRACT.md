# Contract: cleat#4553: the change feed's sweeper: retention in cursor order, a per-tenant low-water mark, and the 410 below it (slice 3a, PostgreSQL only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `engine/store_change_feed.go` and a new file beside it for the sweeper; the optional interface beside `ChangeFeedReader` for the sweeper (no other store changes); `cmd/cleat-worker/setup.go` (the retention loop's calls only), `cmd/cleat-worker/changes_route.go` (the `410` body only, if it must change); the tests; `scripts/skip-ledger.d/` fragments; `docs/operations/change-feed.md`, `docs/reference/change-feed.md`; one `changelog.d/` fragment.
- **Not** any migration, `cmd/cleatctl/` (slice 3b), the triggers or the producer (migration 014 and the files of PR #4703), `cmd/cleat-worker/server.go` beyond the route's registration if unavoidable, any MySQL or SQL Server file, `tiers.yaml`, the run-retention flags and their code paths, the audit-log plugin, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`, the SDKs, the release notes on `release/v0.6.1`.
- **Acceptance's "each new test is shown red before and after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **These tests need a real PostgreSQL: start ONE PostgreSQL container at a time, named `cleat-cleat-4553-slice3a-change-feed-sweeper-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4553`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4553" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the documents follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another dialect, `wait`, or a per-tenant retention: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
