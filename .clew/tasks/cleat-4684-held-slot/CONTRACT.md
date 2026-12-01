# Contract: cleat#4684: a held run must not occupy a --concurrency slot (the gated wake)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `cmd/cleat-worker/setup.go`, `engine/resident.go`, `engine/park.go` (only if the gate needs it), the tests, `docs/design/resident-suspended-runs.md`, `cmd/cleat-worker/config.go` (the `--concurrency` help text), `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4684-held-slot.md` fragment.
- **Not** `cmd/cleat-worker/rotating_claim.go` (how `limit` is split across tenants), `cmd/cleat-worker/memory_controller.go`, any migration, any store file, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **Not** the semantics of `w.inflight`, the heartbeat, the drain or `MarkHeld` / `ClearHeld`: they stay as they are.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4684-held-slot-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs (the task text says how to use them).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id.
- A test that waits for a goroutine or a slot has a bounded timeout and prints the goroutines when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4684`** on a line of its own, and says it does not close the issue.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a store file, a migration or another dialect's fixture: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
