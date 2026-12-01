# Contract: cleat#4553 (PostgreSQL only): slice 1a: the PostgreSQL schema (tables, switch, epoch, enable/disable, tenant drop)

The base is current `develop`, **after** cleat#4681 (the design) has merged. cleat#4552 (`state_version`, cleat#4680) has merged already. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- The new PostgreSQL migration, the tests, `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4553-s1a-schema.md` fragment.
- **Not** a trigger, a store writer, `cmd/cleatctl/`.
- **Not** any file under `migrations/mssql/` or `migrations/mysql/`, any MySQL or SQL Server store file, or any other dialect's test fixture. **Not** an applied migration file. **Not** `.github/workflows/`, `go.mod`/`go.sum`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4553-s1a-schema-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Other

- **The PR body has `Refs #4553`** on a line of its own, and says it does not close it.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another dialect's file or an applied migration: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
