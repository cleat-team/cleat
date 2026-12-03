# Contract: cleat#4747: measure whether a run held by the resident set takes the update wake of a WaitForEvent (test-only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **New test files in `engine/`** beside the resident-set and interruption tests (names that say what they pin); `scripts/skip-ledger.d/` fragments only if a dialect-specific test is added (prefer none).
- **`docs/design/wait-for-event-update-delivery-spike.md`**: the one measured section and the pointer from lines 18 and 42's held-run statements. **Nothing else in `docs/`.** A changelog fragment is not needed for a test-only change: use a `no-changelog: <reason>` line in the PR body (READ `changelog.d/README.md`).
- **Not** any non-test `.go` file, `engine/resident.go`, `engine/park.go`, `engine/wait_for_event*.go`, the SDKs, `ABI.md`, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`.
- **A test may read existing test helpers; do not edit an existing test file except to export a helper you need, and say so under "Deviations".**
- **Acceptance's "each new test is shown red before and green after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Prefer no database.** If the held path cannot be driven without a real store, say so in the plan first, then start **one PostgreSQL container at a time, named `cleat-cleat-4747-held-run-takes-the-update-wake-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** If the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (do not stop one that is not yours). **Disk gate: do not start a container if free disk is below 55 GiB.**
- **A mutant of a loop or a wait can make a guest or a test allocate without bound (one such run, a stop-bit mutant of a wait loop with no short timeout, filled this machine's swap to 28 GiB). Run every such mutant with `-run` naming only that test, a SHORT `-timeout` (two minutes, not ten), and a memory bound where the tool allows one (for example `GOMEMLIMIT` on the test binary, or `ulimit -v` in the shell that runs it); if a mutant run reaches its timeout, say so in the PR body with what it cost (peak swap or memory if you can read it), and do not repeat it.** This task's whole subject is a wait that may never wake: every test has its own bounded timeout.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- A test that waits for an update or a wake has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4747` and `Refs #4539`** on lines of their own, and says **"Closes nothing."** Never write "does not close #4747" or any negated closing reference.
- **The branch is `feature/cleat-4747-held-run-takes-the-update-wake`** and nothing else: do not push a branch with another prefix (an extra branch opens a second pull request for one task).
- **Public wording:** the PR, its commits, the tests and the documents follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a product-code change: that is "Not done" and a proposed issue.**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
