# Contract: cleat#4662 (shape 1): do not settle an update's outcome until its completion event is durable

The base is current `develop`, **after the hardening PR for this issue has merged** (if it has not, the task stops and says so: do not start from a base without it). The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- `engine/updater.go` and the engine files the rejection of pending update promises needs, the tests (including a `cmd/cleat-worker` test), `scripts/skip-ledger.d/` fragments, a doc under `docs/` if one describes update semantics, and one `changelog.d/cleat-4662-durable.md` fragment.
- **Not** any migration file, in any dialect. **Not** the hardening change (the `status = 'pending'` guards). **Not** `.github/workflows/`, `go.mod`/`go.sum`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4662-durable-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server.**
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a worker kills only the worker process **it started**, found by its own process id.
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body says `Closes #4662` or `Refs #4662`** on a line of its own, as the task text says, and says what remains if it is `Refs`. Never `Closes cleat#4662`.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a migration file: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
