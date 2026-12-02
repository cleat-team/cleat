# Contract: cleat#4535: re-replay of a failed run: four measured cases as permanent chaos tests (test-only; no engine change)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- New `tests/chaos/*_test.go` files (build tags `chaos timing`), a skip-ledger fragment only if the repository's guards require one.
- **Not** any file under `engine/`, `cmd/`, `cleat/`, `migrations/`, `.github/workflows/`, `go.mod` / `go.sum`, an existing chaos test, `testdata/chaosscript` (unless an operation the cases need does not exist: then it is a finding in the PR, and a change to the guest is the smallest one that adds it, named in the PR), or the release notes on `release/v0.6.1`.
- **No engine change of any kind.** A result that looks like a bug is reported, not fixed.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4535-rereplay-measure-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **After any `go test` that is killed or times out, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive** (a killed test leaves its container behind). Never remove one you did not start. **The PR body says which containers you removed, or that none were left.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id. A test that corrupts a stored checksum restores it, on every path, in the same test, and only on a database it created.
- A test that waits for a run or a worker has a bounded timeout and prints the worker's log tail and what it was waiting for when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own. The admin API key the harness creates is the test's own and is not printed.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4535`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4535" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the issue comment follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for an engine, store or API file: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
