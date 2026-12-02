# Contract: cleat#4539: the Go SDK dispatches updates before WaitForEvent (step 1 of 2; it does not fix the engine cause)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `cleat/runtime_signals.go`, `docs/reference/sdk-api.md`, the new tests, a `testdata` fixture only if T1 needs a guest, one `changelog.d/` fragment, and `scripts/skip-ledger.d/` fragments if a dialect-specific test is added.
- **Not** anything under `engine/` other than new test files, any store file, any migration, the other SDKs (`crates/`, `python-sdk/`, the Java, TypeScript and C# SDKs), `engine/wait_for_event.go`, `engine/an_update_interrupts_a_wait.go`, `engine/updater.go`, `engine/step_dispatcher.go`, the ABI documents, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **No prototype of the engine fix, and no name for a preferred design, anywhere in the PR's files.**

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Prefer a test with no database.** If T1 or T2 needs a real store, start **one PostgreSQL container at a time, named `cleat-cleat-4539-go-dispatch-before-wait-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **After any `go test` that is killed or times out, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive** (a killed test leaves its container behind). Never remove one you did not start. **The PR body says which containers you removed, or that none were left.**
- A test that waits for an update or a wake has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4539`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4539" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for the engine's wait loop, the ABI or another SDK: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
