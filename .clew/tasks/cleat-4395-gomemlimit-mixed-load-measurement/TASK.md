cleat#4395: the Go heap's share of a loaded worker's memory under a mixed load, and what GOMEMLIMIT does to it (measurement only)

The worker sets no `GOMEMLIMIT`, and the issue asks whether a limit would help when most of a loaded worker's memory is not Go heap. A first measurement ran a Go-only held load and a Python compile apart. This task measures the cases it did not: a mixed load at once, a Go heap that is really large, and the formula the issue proposes. It changes no behaviour.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4395`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4395" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a MEASUREMENT: it changes no behaviour and sets no `GOMEMLIMIT` in the worker, the chart or the Dockerfile.** It adds a record of what a loaded worker's memory is made of, what `GOMEMLIMIT` does to it, the commands that produced it, the raw numbers, and what a maintainer can decide from them.

**The question (issue #4395).** The worker sets no `GOMEMLIMIT`. Most of a worker's memory is not Go heap: the compiled-component cache, the guests' linear memories, and compile scratch are C and mmap allocations the Go collector neither sees nor frees. The issue asks: **(1) does the Go heap's share of a loaded worker's memory justify a limit at all; (2) if so, should it be `container limit - (compiled-component cache bound + residency budget + a margin)`; (3) should the chart or the worker set it.** **Read the issue and BOTH of its comments first.** The second comment is a first measurement: a Go-only held load, a Python compile run SEPARATELY, and `GOMEMLIMIT` at 50 %, 90 %, 128 MiB and the 64 MiB known positive. It found the Go heap a minority of the worker's memory, and a limit at 50 % or 90 % of the container never engaging. **Its own "Limits" section lists what it did not do. That list is this task's work:**
1. **A real MIXED load, all at once**: held Go runs, a Python component compile (both the default child-process compile and `--component-precompile=false`), held Python runs, and a burst of short Go runs, together (the first measurement ran the Python compile apart from the held load).
2. **A Go heap that is actually large.** The first measurement's heap was about 60 to 200 MiB, nowhere near a limit. Produce a load where the Go heap is large for a real reason (workflows with large inputs and outputs, a long history replayed, many running instances at the worker's default concurrency) and say what makes it large. **If no ordinary load makes the Go heap approach a limit set near the formula, say that: it is the answer to question (1).**
3. **The formula's value.** Compute `container limit - (compiled-component cache bound + residency budget + margin)` for the chart's default container (2 GiB, `charts/cleat/values.yaml`). **READ the cache bound (the flag from cleat#4389: find its name, default and meaning in `cmd/cleat-worker/config.go`) and the residency budget (`--resident-memory-percent`, 20 % of the container limit by default), and say where each is read. Choose the margin from what you measure, state it and why.** Run each load with `GOMEMLIMIT` unset, at the formula's value, at 90 % of the container limit, and at the known positive (a value far below the live Go heap: the first measurement used 64 MiB).
4. **The worker's own soft and hard limits.** `--memory-soft-limit` (0.80) and `--memory-hard-limit` (0.95) read the cgroup (`cmd/cleat-worker/memory_monitor.go`). **Record whether either trips in each row** (the worker logs it and the claim stops), so the report says whether a `GOMEMLIMIT` changes when those fire. The monitor reads the cgroup, not the Go heap: READ and say so, with the line.

**The instrument.** The first measurement's scripts are not in the repository: **build your own, in the PR's measurement aids, from what the issue's comments describe.** Method (READ the comments, reuse it): one worker in a **Linux arm64 container with `--memory 2g`** (the chart's default; the macOS host has neither cgroup accounting nor `RssAnon`) built from the repository's own `Dockerfile` at your head, with `--pprof-addr` on; one `postgres:16` container with `--memory 1g`; `--rate-limit 0` so your own start bursts are not throttled. Read inside the worker container: `/proc/1/status` (`RssAnon`, `RssFile`), `/sys/fs/cgroup/memory.current`, `memory.peak`, `memory.events` (the `oom` and `oom_kill` counts), and the worker's `/debug/pprof/heap?debug=1` header lines (`HeapSys`, `HeapInuse`, `HeapReleased`, `StackSys`, `Sys`). **Also read `runtime.MemStats` directly if you can do it without changing the worker (the pprof header lines are the same figures: say which you used).** The Go share is a RANGE, not a number (the Go runtime does not report which resident pages it owns): low end = `RssAnon` minus `Sys - HeapReleased`, high end = `RssAnon` minus `HeapInuse + StackSys`; "in use" includes garbage not yet collected, so read each state at least three times, spaced, and report the spread. **Python and C# guests:** build them as the repository documents (READ `python-sdk/` and `packages/cleat-csharp/`; the Python component needs its toolchain image, the C# build is heavy: **if you cannot build one, say so and mark the rows that need it UNMEASURED; do not substitute another guest silently**). A Go guest that holds on `AwaitSignals`, a trivial Go workflow, a Go guest with a configurable payload size, and `python-sdk/examples/hello_workflow.py` are the guests the first measurement used.

**Known positives (each shown before any row counts):**
- **The split sees non-Go memory:** the issue reports a Python compile at +475 to +525 MiB of `RssAnon`, almost all outside the Go heap, and the first measurement reproduced +545 MiB with the in-process compile (44 MiB of it Go). **Reproduce it first.** If it does not reproduce within 100 MiB, say so first in the PR body and treat the split as not validated.
- **The limit is read:** with `GOMEMLIMIT` far below the live Go heap, GC cycles and GC CPU rise visibly (the first measurement: 10,459 cycles a minute and 91 % of a core idle at 64 MiB). If that row reads like the others, the other limit rows mean nothing.
- **The cgroup reading:** at the empty state `memory.current` must agree with `RssAnon + RssFile` plus page cache within a margin you state.

**What each row reports:** `RssAnon`, the Go in-use and Go-held figures and the non-Go range, `memory.current` and `memory.peak`, `memory.events` (and whether an OOM kill happened), threads, GC cycles and the share of time in GC (`GODEBUG=gctrace=1`), worker CPU, the time to finish the fixed burst of short runs, whether the soft or hard limit tripped, and whether every run completed. **A run that failed or was killed is a failure row, not a low-memory row.** One sample per row is not enough to read a 1 to 3 s difference: **repeat the rows that decide the recommendation (three repetitions) and say what the noise is.**

**What it means.** A section that answers the issue's three questions **with the numbers, each answer READ, MEASURED or UNMEASURED**: (1) the Go share under each load, and whether a limit near the formula ever binds; (2) whether the formula's value helps, hurts or does nothing, and the cost (GC CPU, burst time); (3) **by reading, not by building: where a worker that read the cgroup limit itself would do it** (`memory_monitor.go` and the residency budget's start-up read are the places to name) **and what a chart-set variable cannot cover.** **Do not recommend a value, or who should set it: print the evidence and say that a maintainer decides.** If the evidence says a limit would only cost throughput, say that plainly.

**Not in this task (each named in the PR body as not done):** setting `GOMEMLIMIT` anywhere, or any change to `cmd/cleat-worker`, the chart or the Dockerfile; a `debug.SetMemoryLimit` call; amd64 (UNMEASURED); a production cluster's sizing; changing `--memory-soft-limit`, the residency charge or the cache bound; Java, Rust, JavaScript and TypeScript guests.

**Which files:** one new document that holds the results, the commands and the findings (READ `docs/` for where measurement records of this kind live and name the place you chose); the raw rows (one JSON line per reading) next to it; the measurement aids (the drivers, the guest sources you added, the parsers), placed where the repository's tree-scanning guards accept them. **No new `t.Skip` and no new `testdata` Go fixture unless unavoidable:** run `scripts/check-skips.sh` and the fixture guard BEFORE the first push and say what they printed. A parser or fit function you add has a tooling test that runs with no database and no Docker and is shown red on a wrong input and green on a right one. One changelog entry only if `changelog.d/README.md` says a docs-only change needs one, otherwise a `no-changelog: <reason>` line.

**Time.** The implementation phase has a hard time limit of 180 minutes, and a stopped phase loses everything not committed. After your first full row, **estimate the total wall time in the plan from that row's measured time and CUT the row list to fit 150 minutes; say what you cut.** **Append each reading to the raw file as you go and COMMIT and PUSH the branch after each load** (mixed, large heap, formula), so a stopped phase loses at most one load. If the phase is cut, the PR body says which rows are missing and marks them UNMEASURED.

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

