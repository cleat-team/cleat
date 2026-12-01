# Contract: cleat#4553 (PostgreSQL only): slice 1b: the PostgreSQL producer (triggers, coalescing, digest writers, reseal list)

The base is current `develop`, **after** `cleat-4553-s1a-schema` has merged. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- The trigger migration, **one new small migration that redeclares the two switch functions (item 5; never edit migration 014)**, the PostgreSQL store files that write sealed state, `cmd/cleatctl/` (the reseal list only), the tests, `scripts/skip-ledger.d/` fragments, `docs/` statements the design says change, and one `changelog.d/cleat-4553-s1b-triggers.md` fragment.
- **Not** the schema migration of the previous task (a fix there is a new migration, and the PR says why).
- **Not** any file under `migrations/mssql/` or `migrations/mysql/`, any MySQL or SQL Server store file, or any other dialect's test fixture. **Not** an applied migration file. **Not** `.github/workflows/`, `go.mod`/`go.sum`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4553-s1b-triggers-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- A test that kills or restarts a process kills only the process **it started**, found by its own process id.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Other

- **The PR body has `Refs #4553`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4553" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails (it did on the first slice).
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another dialect's file or an applied migration: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.
