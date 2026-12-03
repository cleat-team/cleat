cleat#4684: measure what held runs do to --concurrency and other work on a worker with the merged fix, and add the missing gauge test; no product change

The fix for cleat#4684 (a held run no longer occupies a `--concurrency` slot) is merged (cleat#4702) and its load measurements were deferred to after the merge. This task runs them, adds the one test the merge left out, and writes down what held runs do to the worker's other work. It changes no product code.

## For this task

**Serial hold, first line: this task adds NEW test and fixture files and ONE document, `docs/benchmarks/held-runs-and-concurrency.md`, and changes NO product code. It must not run beside another task that edits `engine/resident.go`, `engine/park.go`, `cmd/cleat-worker/setup.go` or the held-run tests (`cmd/cleat-worker/a_held_run_*`, `a_woken_held_run_*`, `engine/a_woken_held_run_is_gated_test.go`): if you find another open pull request that changes one of those files when you start, stop and say so in your result. (The held `WaitForEvent` fix, cleat#4750 option 1, edits the hold's recheck in `engine/resident.go`: it must not start while this task is open.) **This task is also a load measurement: it starts only when the machine's 1-minute load is below 10, and each row records the load (Step 2).**

**Deliverable: one PR to `develop`** (`Refs #4684`, `Refs #3552`, milestone 0.7.0, a `no-changelog: <reason>` line of its own, and the PR body says "Closes nothing." Never write "does not close #4684" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It answers one question by measurement: on a worker that has the merged fix (#4702), do held runs leave the worker's `--concurrency` slots, and other tenants' and other workflows' runs, alone?** Whatever the answer, the PR states it with the numbers; a surprising answer is a RESULT. **If a row shows a defect (a row that fails its pass criterion, a work-conservation break, a gate bound exceeded, a hang): this task files NOTHING and fixes NOTHING.** Its result names the row, the numbers, the build and commit, the load and the command that reproduces it, in the PR body and in `docs/benchmarks/held-runs-and-concurrency.md`, and stops measuring that row; the maintainers file and decide. Do not open an issue, do not comment on any issue, and do not change product code.

## Background (READ; confirm each place at `develop` and say in the PR what differs)

- **The issue.** cleat#4684: "A worker whose `--concurrency` is no larger than the number of held runs finishes no other run". Measured before the fix (the issue's table, one run per row, linux/arm64 container with `--memory 2g`, `postgres:16`): with `--concurrency 10` and 10 held `IdleHeld` runs, **0 of 1,000 `Quick` runs done in 306 s** (develop `1fa342f0`) and **0 of 1,000 in 125 s** on the 0.6.1 candidate; with 5 held, 16 s; with 9 held, 45.6 s; with residency off (`--resident-max-runs 0`) or `--concurrency 60`, 14 to 17 s. Read the issue's body and its comments first: the workflow shapes and the reproduction steps are there.
- **The fix, merged: cleat#4702** (2026-12-02, `e25b7f49`; READ its body): a held run stops counting against `--concurrency` (`free = DynamicConcurrency() - (inflight - held) - claiming`, capped by `maxBatchSize`, 20), and a held run whose wait ends waits at a gate for a free executing slot before it resumes (`holdEndedFor`, in `ResidentRun.Wait` before `resume(true)`). Tests T1 to T5 pin the logic on a mock store and one real-store row per dialect. **Its own "Not done": T2(d), "the resident gauges read 0 while a run waits at the gate", has no test; the gauges are moved before the gate in `Wait` (READ), untested.** The PR said the load measurements the issue asks for run after the merge. **None has been posted.**
- **The design that asked for them:** the design comment on cleat#4684 (https://github.com/cleat-team/cleat/issues/4684#issuecomment-7315541404), section 6, rows R0 to R8, and the review of it (https://github.com/cleat-team/cleat/issues/4684#issuecomment-7315574707). **The fix must stay WORK-CONSERVING.** The design states it (section 2): "WS-cleat-2's constraint is that the fix be work-conserving, so a lone tenant may still use every slot", and a cap that holds capacity back undoes the fairness work (items 5a and 5b of cleat#3552). Every row below is also a check of that: a lone tenant's `Quick` runs must use every free slot while held runs are present.
- **Prior art that must NOT be applied:** a prototype of item 5a (a second claim round for a lone busy tenant; patches kept outside the repository) predates the merged idle backoff by pass (#4714) and the reclaim wake (#4727). **5a is deferred; do not apply or recreate it.** The idle-backoff code is not part of this task.

## For this task

**Step 1 (READ only; write it into the plan):** which of the design's rows R0 to R7 the merged tests already cover and which they do not (T1 to T5: name each test, the mutant, and what it shows), so that the rows you run are only the ones nothing covers; and the exact reproduction of the issue's table with the in-tree fixtures (`testdata/residentsleep/workflow.go` has `SleepThenCall`, `SleepMsThenCall` and others; there is NO `IdleHeld` in the tree: say whether you add a small one under `testdata/` for this task, and keep every fixture small).

**Step 2: the rows, in this order (commit and PUSH after each; each row says its known-positive, its precondition and its pass criterion before it runs).** Use the issue's method: the worker image built from the repository's `Dockerfile`, `postgres:16` beside it, `--memory 2g`, residency on (the default), `--rate-limit 0` so the start burst is not throttled, one run per row unless a row says repeats. **Record the machine's 1-minute load and the other containers on the host at the start of every row, and mark a row whose load was above 8; never drop a row for it.**
- **R0 known-positive (the old behaviour, on the parent of `e25b7f49`):** the issue's row A reproduces 0 of 1,000 `Quick` done within a fixed window. If it does not reproduce, nothing below means anything: say so and stop measuring.
- **R1 single tenant, the merged build:** the same row A (10 held at `--concurrency 10`, then 1,000 `Quick`): the 1,000 finish in about the residency-off time of the SAME build (do not compare across builds). Then the boundary rows (5, 9, 10, 11 held) and `--concurrency 60`.
- **R2 two tenants, held runs:** tenant A's runs are HELD (precondition: `cleat_resident_runs` equals `--concurrency` before any probe), probes are runs of another tenant B; READ how `cmd/cleat-worker/tenant_scale_measure_test.go` (build tag `tenantscale`, the `TENANTSCALE_*` variables) registers N tenants, and use that fixture's setup if it can hold runs (its first version of this row blocked EXECUTING runs inside the guest with no residency, which measures capacity, not held runs: the row is wrong if its precondition is not the held count). Pass: B's first-notice is the normal figure; on the pre-fix parent the probes are missed (the known-positive).
- **R3 the gate bound:** 17 or more held runs due in the same second at `--concurrency 10` with an executing backlog, and a guest-side or store-side count of simultaneous executions: the maximum must not exceed `--concurrency`; **mutant: remove the gate (the `holdEndedFor` admit check) in a working-tree copy: the count must exceed it** (a mutant of a wait, so the memory bound below applies).
- **R4 wake latency:** R3's setup, gate on versus residency off: the added wake delay as a DISTRIBUTION (p50, p95, max over at least 30 wakes), not a mean.
- **R5 threads:** held 16, 64 and 256 (raise `--resident-memory-budget-mb` to allow it): the process's thread count against held runs; the design's baseline is about +12 per 16 held, plateauing.
- **R6 store load:** 256 held signal waits: statements per second per worker from `pg_stat_statements` or the equivalent, against held 17.
- **R7 languages:** the R1 row with Python and C# guests held (the C# charge is 59 MiB) if the in-tree fixtures allow it; otherwise "not run: <why>".
- **R8 is dropped:** it asked for the 5a interaction and 5a is deferred.
**Cut order if time runs out (state what you cut and mark it UNMEASURED):** R0, R1, R2, R3 first; then R4; then R5; then R6 and R7.

**Step 3: the missing gauge test (T2(d)):** a test that reads the resident gauges (`cleat_resident_runs` and the memory gauge, READ `engine/resident.go`) while a woken held run is BLOCKED at the gate, and shows they have already moved (the run no longer counts as held and holds no budget); **mutant: move the gauge update after the gate in a working-tree copy: red, with the red line in the PR body.** Put it beside T2 (`engine/a_woken_held_run_is_gated_test.go`) or in a new file; no change to non-test code. If it needs a dialect-gated test, run it **once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (READ `scripts/skip-ledger.d/a-held-run-frees-its-slot-against-a-real-store.tsv` for the shape; the gate and gauges are upstream of the store, so a store-free test is preferred).

**Step 4: write `docs/benchmarks/held-runs-and-concurrency.md`:** the rows as a table (the build and commit each ran on, flags, the guest, the precondition result, the number, the load, MEASURED or UNMEASURED); what the numbers say about work conservation in one paragraph; which design claims they confirm and which they do not; what each row did NOT measure (SQL Server and MySQL: the gate is upstream of the store, READ, so only PostgreSQL ran; say so). **Raw rows stay out of the diff** (the review's size cap counts data files, clew#864): the document is the size of an issue comment, the rows are summarised in its table, and the raw output is NOT committed (keep it in the PR body only as far as it fits; name where it was kept). At most one small summary file, under 5 KB. Re-derivation commands are named in the document.

**What the PR body must say:** the Step 1 coverage table; per row the known-positive, the precondition, the number and the load; every mutant with its red line; the guards you ran and their output; what you cut; any container and its removal; and **what is not done: any product change, 5a, the idle-backoff code, SQL Server and MySQL rows, a high-scale (N above 200) run.**

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

