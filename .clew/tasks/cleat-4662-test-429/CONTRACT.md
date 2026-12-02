# Contract: cleat#4662: the update-state worker test no longer reads its own rate limit as an empty state

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `cmd/cleat-worker/a_resolved_update_promise_means_its_state_is_stored_on_a_real_worker_test.go` and, only if a repository guard requires it, one `scripts/skip-ledger.d/` fragment or the changelog rule's exemption.
- **Not** any product file, any other test, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/rotating_claim.go`, `cmd/cleat-worker/config.go` (the rate-limit defaults stay), `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4662-test-429-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). The test is PostgreSQL only.
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id.
- A test that waits for a promise or a worker has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply to product code is applied to your working tree only, shown in the PR body, and reverted before the commit: **no product file is in the PR.**
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4662`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4662" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a product file: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
