# Contract: cleat-4514-caller-remaining: the recorded caller, remaining: the three stores, the poll sites and the handlers (#4763/#4764 merged)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0 is the maintainer's to set. Nothing touches `release/*`.

## Files

- `engine/store_promises.go`, `engine/store_signals.go`, `engine/mysql_ops.go`, `engine/mysql_store.go`, `engine/mssql_signals_promises.go`, `engine/updater.go`, `engine/signaller.go`, one new migration in each of `migrations/postgres/`, `migrations/mysql/` and `migrations/mssql/`, `cmd/cleat-worker/server.go` (the two handlers `handleSignal` and `handleWorkflowUpdate` only), `cmd/cleatctl/resealpayloads.go`, `docs/explanation/security-model.md`, `docs/explanation/postgresql-schema.md`, `docs/reference/audit-log.md` and, only where the PostgreSQL store's sealed set needs it, `docs/reference/worker-config.md`, their tests, a `scripts/skip-ledger.d/` fragment per dialect-gated test, one `changelog.d/` fragment. **Done by #4763/#4764 and NOT yours: `engine/types.go`, `engine/store_events.go`, `engine/compaction.go`, `engine/events.go`, `engine/store_interface.go`, `engine/store_types.go`, `engine/caller.go`, `engine/sharded_store.go`.** `cmd/cleat-worker/server.go`: only the two handlers and what they call.
- **Not** `ABI.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml`, `auth/` (a read of `auth.SubjectFromContext` is all this task needs; if a change in `auth/` is unavoidable, that is a Deviation), `plugins/`, `wasm/`, every SDK directory, `engine/store_change_feed*.go`, `cmd/cleat-worker/changes_route.go`, `CHANGELOG.md`, `ABI.md` (unless the task names it), `.github/workflows/`, `go.mod` / `go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED**; a claim you cannot place stays out.

## Safety

- **This machine is shared, and up to eight tasks run on it at once.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, and never delete files this task didn't create (CLAUDE.md).
- Never read, print or copy any credential, a sealed state or a key, including the agent's own.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- **Run `make wasmtime-archive` once in your worktree before any `go` command** (a fresh develop worktree needs it), and use a `git worktree` of your own: never check out in a shared tree.
- Before the FIRST push run, in your worktree: `gofmt -l`, `go vet` on the packages you touched, the whole-package guards of those packages (the tree-scanning ones: `scripts/check-skips.sh`, the doc-comment guard, the `cmd/cleat` fixture test) and the pinned lint if it is installed. A guard you did not run is UNMEASURED in the PR body.
- **These tests need a real PostgreSQL: start ONE PostgreSQL container at a time, named `cleat-cleat-4514-caller-remaining-<random>`, removed with `docker rm -f -v` on every exit path, and no other database's container.** The machine allows two database task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other database container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). The other dialects are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- **A mutant of a loop, a wait or a retry can make a test allocate without bound** (one such run filled a shared machine's swap to 28 GiB). Run every mutant with `-run` naming only that test and a SHORT `-timeout` (two minutes), say so if one reaches it, and quote the peak memory of any `go test` or build you run (`/usr/bin/time -l`) or say "not measured".

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4514`** on a line of its own, and says **"Closes nothing."** (Never write "does not close #4514" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails. A maintainer closes it.) It is created READY, not as a draft. PR bodies use `Closes #N` / `Refs #N`, never `cleat#N`.
- **The body must carry:** the per-test mutant list with the red test names (a mutant that goes red for an unrelated reason proves nothing), each command with the Go version it ran with and its result line, the per-claim status (READ / MEASURED / UNMEASURED) with its place or command, a **"Deviations"** section (or "none"), a **"Not done"** section, and a statement of the containers created. A body without them is a defect the reviewers will name.
- **Time:** the implementation phase has a hard limit of 180 minutes; **estimate the total in the plan, and if it exceeds 150 minutes propose the split of the task text (PR A = the three stores + migrations + sealed set + docs; PR B = the poll sites + the handlers + the audit join) and stop**; if you proceed, CUT in this order: the run-to-run `workflow:<id>` sub-item of the poll sites, the SQL Server round trip (CI-gated: mark it UNMEASURED with the reason only), then docs of item 8 (name them in Not done); never cut a test of items 4, 5 or 6.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4514-caller-remaining`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
