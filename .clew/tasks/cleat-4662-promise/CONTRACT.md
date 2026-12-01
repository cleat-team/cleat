# Contract: cleat#4662: guard the promise UPDATEs with status = 'pending' (hardening only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- The Go files that settle a promise (`engine/update_outcome_store.go`, `engine/store_promises.go`, and the others you find), the tests, `scripts/skip-ledger.d/` fragments, and a `changelog.d/cleat-4662-promise.md` fragment if the rule calls for one.
- **Not** any migration file, in any dialect. **Not** `completeUpdateStep`'s order of writes or anything the issue's "shape 1" would change. **Not** `.github/workflows/`, `go.mod`/`go.sum`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4662-promise-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server.**
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Refs #4662`** on a line of its own, and says it does not close it.
- **Public wording:** the PR, its commits and the tests follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
