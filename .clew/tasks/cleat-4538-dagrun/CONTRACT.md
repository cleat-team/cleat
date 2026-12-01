# Contract: cleat#4538: dagrun extension points (Done, Cancelled, OnStart, OnComplete with a Disposition, a Report), with a real-engine test

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- `cleat/dagrun/` (the executor, its types, its tests), the real-engine integration test (where the repository's other worker-level tests live), the reference page for `dagrun`, `scripts/skip-ledger.d/` fragments the tests need, and one `changelog.d/cleat-4538-dagrun.md` fragment.
- **Not** `engine/`, `wasm/`, the host ABI or any host call. **Not** any migration. **Not** `.github/workflows/`, `go.mod`/`go.sum`. **Not** anything in another repository.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4538-dagrun-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server.**
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills and restarts a worker kills only the worker process **it started**, found by its own process id.
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4538`** on a line of its own (never `Closes cleat#4538`).
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for an engine change: that is "Not done".**
- **`Drain` and `Stop`'s termination of running children are UNMEASURED in the issue.** The PR labels them MEASURED only with the command and the output.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
