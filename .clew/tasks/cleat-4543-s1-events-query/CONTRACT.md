# Contract: cleat#4543: audit-log slice 1: GET /audit/events takes run_id and user_id filters and a seq cursor

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `plugins/auditlog/routes.go` (and one helper file if the cursor needs it), the new tests, `docs/reference/audit-log.md`, one `changelog.d/` fragment, `scripts/skip-ledger.d/` fragments.
- **Not** `plugins/auditlog/middleware.go`, `host_functions.go`, `chain_store.go`, `queue.go`, `background.go`, `verify.go`, `export*.go` (read them; do not change the export), any migration (`plugins/auditlog/migrations.go` and `migrations/`), any other plugin, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **No new column and no new migration.** If a filter needs an index, the task text says what to do (a finding, with a plan).

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4543-s1-events-query-<random>`, removed with `docker rm -f -v` on every exit path. No MySQL, no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs (the task text says how to use them).
- **Disk gate: do not start the container if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- Never remove a container you did not start. **The PR body says which containers you removed, or that none were left.**
- A test that waits for a writer or a queue has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- Never read, print or copy a credential, a sealed state or a key, including the agent's own. **A test asserts what a response contains by checking for a sentinel it planted; it never prints an audit row's metadata.**

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4543`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4543" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for a migration, the chain, the writer or another plugin: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
