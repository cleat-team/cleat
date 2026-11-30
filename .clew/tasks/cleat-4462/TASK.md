cleat#4462: testutil.SuiteTestDB uses a fixed server-level database name, so local runs inherit state from earlier runs

Fix cleat#4462, as the issue below describes. It is copied here as it stood when this task was written. It is a small change to a CI guard script and its tests: no product code, no database.

## The issue: #4462, testutil.SuiteTestDB uses a fixed server-level database name, so local runs inherit state from earlier runs

`testutil.SuiteTestDB` uses a fixed, server-level database name (`cleat_test_cleat_worker`), so a fresh DSN doesn't isolate a run from earlier runs on the same server. cleat-review3 hit it on 2026-11-23 while reviewing #4461: `TestATerminatedWorkflowsDeferSegmentDoesNotContinueAsNew` failed with "refusing to replace the WASM … 2 run(s) are still open", because the database still held a definition deployed on 11-21 by an earlier run. develop failed the same way, and both passed once the stale database was renamed aside. Any long-lived local Postgres can hit this after a version bump, and the 3-DB release gate has to drop it by hand.

**Fix:** derive the suite database name from the DSN's database, or from a per-run suffix, and drop it at the end; or refuse to start when the database already has rows from another run. Then test that a second run on the same server starts clean.


## For this task

- **The fix is in the test helper, not the engine.** `engine/testutil/packagedb.go` (`SuiteTestDB`) and its test. Read how the suite database name is built and who calls it before you change anything.
- **Choose ONE approach and say why, in the PR:** (a) derive the suite database name from the DSN's database or from a per-run suffix, and drop it at the end; or (b) refuse to start when the database already has rows from another run. Consider what each does to a run that was killed before it could clean up, and to two runs at once on one server. Pick the one that is right for all three dialects, not the one that is easiest on Postgres.
- **Reproduce first, on each dialect:** show a second run on the same server inheriting the first run's state (the issue's "refusing to replace the WASM ... still open" is the symptom) before the change, and starting clean after.
- **Add a test that a second run on the same server starts clean.** Mutate it: put the fixed name back and see this test go red for that reason; name the test.
- **Measure on Postgres, MySQL and SQL Server, and say which of the three you actually ran.** CI uses fresh containers, so it cannot show the stale-state case: say what you measured locally and what only CI can show. Do not claim a dialect you did not run.
- **Skip ledger.** A test over `registeredBackends` or over a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names it prints, and add the `scripts/skip-ledger.d/` fragment in the same commit (CLAUDE.md, the multi-dialect rule).
- **The checks may show the known flake #4655** (the MySQL `default_plan` test at line 142 of its file, about 8% of runs; #4657 is open for it). It is not yours. Do not rerun anything by hand and do not touch that test. The agent's CI wait reruns failed jobs once on its own; if you see that test red, say so in the PR, with the check name.
- The PR body has `Closes #4462`.

## Acceptance

- What the issue asks for is done, or the PR says which part isn't, and why.
- **A mutation check for each new guard test, in the PR body.** For each test you add: break the guard in the way the test is meant to catch (revert the fix, or disable the new arm), run the test, and name the test that went red and the reason it went red. Read the failure, not just the exit code: a test that goes red for an unrelated reason (a missing file, a wrong path) proves nothing. Label each claim measured or read from the code.
- **A known-positive for each new check:** show the guard reporting the case it was written for, on the input from the issue.
- The repository's own checks that cover `scripts/` pass locally (run what `CLAUDE.md` and the Lint job run for shell and Python scripts; say which, each with its summary line). If a test you add can skip in any CI job, add its `scripts/skip-ledger.d/` fragment in the same commit.
- The PR body lists each behaviour you changed with where you confirmed it (file and function, or the command you ran), labelled measured, derived or read from the code.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the PR body has `Closes #N` with a plain hash, on a line of its own;
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled measured, derived or read from the code;
  - a change needs a `changelog.d` fragment or a `no-changelog: <reason>` line. A change to a CI guard script is not user-visible, so say that as the reason.
- **Develop only.** The PR targets `develop` and the issue's milestone is 0.7.0. Nothing in this task touches `release/v0.6.1` or any release branch.
- **Change test helpers only:** `engine/testutil/` and the tests that need it. No production code (`engine/` outside `testutil/`, `cmd/`, `plugin/`, `plugins/`, `auth/`, `cleat/`, the SDKs' library code).
- **This machine is shared.**
  - Never run `go clean -cache`, `-modcache` or any prune.
  - Never stop or remove containers you didn't create, and never use a `ws-cleat-*` container: those belong to other work.
  - **This task needs Postgres, MySQL and SQL Server containers for local runs, and it is the only task allowed to use the machine's database path.** Rules:
    - **Run the dialects one after another**, and remove each container before starting the next, so at most one database container of yours exists at a time.
    - **Ephemeral ports only** (`-p 127.0.0.1::5432`, `::3306`, `::1433`, then read the port back). Never a fixed port.
    - **Cap SQL Server's memory:** `-e MSSQL_MEMORY_LIMIT_MB=2048`.
    - **Name every container with the prefix `wt4462-`** and remove only containers with that prefix, including after a failed run. **Never touch a container you did not create.** There is one running that is not yours (`wt4548-pg`); leave it alone, and never use a `ws-cleat-*` container.
    - Use a fresh database in each container. Never connect to a database you did not create.
  - **Disk:** before starting any container, check that `$DISK_LOW_FLAG` does not exist and that `/System/Volumes/Data` has at least 40 GiB free. If either fails, start nothing: stop, and say in your result that the machine is low on disk.
- No `.github/workflows/` edit: the token can't push one.
- **Before heavy work** (a full build, a test run), check the machine's low-disk flag: if `$DISK_LOW_FLAG` is set and that file exists, don't start it. Stop, and say in your result that the machine is low on disk.
- **Before any `go` command in your worktree, run `make wasmtime-archive` once** (from cleat#4569). "reading .wasmtime/wasmtime-go/go.mod: no such file or directory" means it hasn't run.
- Commits keep their `Signed-off-by` line. Add no other trailer.
