cleat#4440: what the C# guest's GC settings do to a held instance's memory after large-object churn (measurement only)

A held C# workflow instance costs about 57 MiB after large-object churn (16.8 idle), against a documented charge of 59 MiB. The issue asks whether the GC's own settings can bring that well under 59 MiB. This task measures that, for four settings, and recommends. It changes no behaviour.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4440`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4440" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a MEASUREMENT: it changes no behaviour. It adds a record of what each GC setting does to the memory of a held C# workflow instance after large-object churn, the commands that produced it, the raw numbers, and a recommendation.** It does not change `packages/cleat-csharp/build/Cleat.Sdk.props`, the engine or any SDK source.

**The question (issue #4440, direction 1 only).** A held C# instance costs 16.8 MiB idle and 57.4 MiB after the "stage-0" large-object churn probe, with the SDK's 8 MiB GC segments (default segments: 48.7 idle, 65.3 after). The issue's acceptance is a held instance "well under 59 MiB" on that probe. **Which of these settings, passed to the guest's GC through `<IlcArg Include="--runtimeopt:...">` (the only route that reaches this GC; a `RuntimeHostConfigurationOption` does not: READ the comment in `Cleat.Sdk.props`), lowers the held instance's memory after the churn, by how much, and at what cost?** The settings: `GCHeapHardLimit`, `GCConserveMemory`, the gen0 budget (`GCgen0size` or `GCgen0MaxBudget`: READ which the GC in the pinned ILCompiler runtime reads), and the large-object threshold (`GCLOHThreshold`). **READ each setting's name, type and meaning in that runtime's GC configuration before you use it, and say in the PR which names you used and where you read them.**

**The instrument already exists: reuse it, do not re-invent it.** READ first, on the public branch `feature/resident-memory-percent-design` of this repository (`git fetch origin feature/resident-memory-percent-design`; it is a measurement branch and is NOT to be merged):
- `testdata/heldmem/cs-churn/Program.cs` (the C# guest; its `heldmem` mode with `churn_big_mb` is **the stage-0 probe's pattern: 4 MiB chunks, one byte written per 4 KiB page, each kept in a static until replaced, then dropped**) and `testdata/heldmem/cs/defer_order.csproj` (the guest project; build per `engine/testdata/csharp_defer_order/PINS.md` on `develop`);
- `engine/held_mem_measure_test.go` and the patches it needs in `engine/backend_wasmtime.go` and `engine/component_cgo.go` (a measurement-only harness: the guest is held through the REAL residency path, N instances in one process, the Pss read from `/proc/self/smaps_rollup`, the held count checked equal to N);
- `testdata/heldmem/analysis/hm_fit.py` and the `hm_batch*.sh` and `knob*.sh` drivers (the fit: Pss delta = shared + N x per-instance), and `testdata/heldmem/raw/churn/README.md` (which earlier runs used the WRONG pattern: do not repeat them).
**Say in the PR which of these you carried over and what you changed.** Anything you add to the repository is a measurement aid that develop's guards accept (see Files in CONTRACT.md); if a guard cannot accept the harness as a compiled test, keep it as files the guards do not compile (the branch uses `.go.txt`) and say so as a deviation.

**What to measure (arm64 Linux in a container only; x86-64 is UNMEASURED and is said so):**
1. **The baseline, re-measured in this task.** The SDK's shipped build (8 MiB segments, no other option) and the same guest at default segments, each with the churn (256 MiB total in 4 MiB chunks) and without it. Same N values, same repetitions, same session as every option row. **These are the known positives: the shipped build must read near 57.4 MiB per instance after the churn and 16.8 without; the default-segment build near 65.0 and 48.9.** If a known positive does not reproduce within 2 MiB, **say so first in the PR body and treat every option row as distrusted until you can say why: an earlier measurement in this area went wrong exactly by reporting a failed known positive as "not reproduced" and moving on.** Use your baseline, not the issue's, for every difference you report, and report the difference between the two.
2. **A screen, then a fit.** For each setting, **screen** two or three values (one reading each at N=4 and N=16, with the churn) to see whether it moves the number at all. Then, **for every value that moved the per-instance cost by 3 MiB or more, and for the best value of each setting that did not, run the full fit: N = 4, 8, 16 and 32, two repetitions each, one process per configuration (the allocator's retention from one must not reach the next), Pss per instance as the fit's slope (as `hm_fit.py` does), with R-squared and the largest residual.** Report the per-instance Pss, and RSS at N=16, **per option, in one table**, each row with the exact build and run command and the numbers it printed. Then **one combined row**: the best value of each setting that helped, together.
3. **A control that each setting reached the GC (the known positive for THAT setting).** A setting the GC does not read, or clamps, changes nothing and looks like "no effect". **For each setting, show one printed value that differs from the same guest built without it** (for example the guest's `GC.GetGCMemoryInfo()` figures that `Program.cs` already prints, such as the available or total committed bytes, or a probing allocation that is refused under a hard limit and is not without it). **A setting you cannot show reached the GC is reported as "no effect shown: not shown to reach the GC", never as "no effect".**
4. **What each setting costs.** A lower hard limit or a conserve setting can make a large allocation fail or the GC run more often. For each reported value, say whether the 256 MiB churn **completed** (the guest's result is `{"kept":...}`; a run that failed or trapped is a failure row, not a low-memory row), and **the wall time of the churn phase** if the guest prints it (add one `Stopwatch` print if it does not; say so). **A live set is not the churn:** also run the shipped build and the best option with 16 MiB of live 1 MiB arrays held (`mb=16` in the `heldmem` mode: the issue's earlier measurement was +20.5 MiB for the shipped build) and say whether the option helps or hurts there. If you cannot, mark it UNMEASURED.
5. **What it means.** **A recommendation with its margin:** which setting and value (or none), its per-instance cost against the baseline and against 59 MiB, the cost in completion and time, and **what you did not measure** (x86-64; a real workflow's allocation pattern; the effect on the engine's `--memory-soft-limit` accounting). **Do not decide what "well under 59 MiB" means: print the number and the margin and say that a maintainer decides.** **If one option clearly gets a held instance well under 59 MiB, say so and name the follow-up (a SEPARATE task changes `Cleat.Sdk.props` and the charge in `engine`); do not make that change here.** If none does, say so plainly.

**The run order, so the machine is not overloaded, and so a stopped phase loses little:**
- **At most TEN builds in the screen, one at a time: the two baselines (shipped 8 MiB segments, default segments) and two values of each of the four settings, in this order: `GCConserveMemory`, the gen0 budget, `GCLOHThreshold`, `GCHeapHardLimit`.** Build a variant, run its measurements, then the next. The full fit (item 2) is for the values that moved the number, and only as time allows.
- **The implementation phase has a hard time limit of 180 minutes, and a stopped phase loses everything not committed.** After the FIRST build, **estimate the total wall time in the plan from that build's measured time (and one run's), and CUT the variant list and the fit's N values to fit 150 minutes; say what you cut.**
- **Append each run's JSON line to the raw results file as you go, and COMMIT and PUSH the branch after each setting** (a setting's screen rows, or its fit), so a stopped phase loses at most one variant. **If the phase is cut, the PR body says which rows are missing and marks them UNMEASURED.**
- Before every run read the Docker VM's memory (`docker info`) and the free memory inside the container; **choose N so that N x 60 MiB plus the harness fits in half of the VM's memory, and if N=32 does not fit, run N = 4, 8, 16 and say so.** A reading taken while the container's memory shows swap in use is discarded and repeated. The C# build is the heaviest step: never run two builds, or a build beside a run.

**The tests.** This is a measurement, so there is no fix to falsify. **The falsifications are the known positives above:** (1) the default-segment build reads far above the shipped one; (2) the churn raises the shipped build from about 17 to about 57 MiB; (3) per setting, a printed value that differs. Name each, with the command and the line it printed. **If you add a test file, it is a tooling test that runs without a database and without Docker (a fit function, a parser of the harness's output) and is shown red on a wrong input and green on a right one.** No new `t.Skip` and no new `testdata` Go fixture unless unavoidable: run `scripts/check-skips.sh` and the fixture guard BEFORE the first push and say what they printed.

**What the PR body must say:** the baseline table first (with the known positives and whether each reproduced); then one table per setting (value, build command, run command, per-instance Pss, RSS at N=16, R-squared, repetitions, completed or not, churn time, and the control that it reached the GC); the combined row; the live-set check; the recommendation with its margin; every claim READ, MEASURED or UNMEASURED; **x86-64 UNMEASURED**; the container, its image and its removal. The raw lines (one JSON line per run) go in the repository next to the document, so a later reader can refit them.

**Not in this task (each named in the PR body as not done):** compacting or decommitting before a run is parked (issue direction 2); pre-initialised snapshots (direction 3); the upstream reports (direction 4); x86-64 (direction 5); any change to `Cleat.Sdk.props`, the GC segment size, the engine's charge for a C# run (59 MiB), or the SDK; Python and Go; the earlier measurements' conclusions (do not restate them as yours).

**Which files:** one new document that holds the results, the commands and the recommendation (READ `docs/` for where measurement records of this kind live and name the place you chose); the raw run lines next to it; the measurement aids from the branch that the task needs (a guest project variant and its build and run drivers), placed where the repository's guards accept them; one changelog entry only if `changelog.d/README.md` says a docs-only change needs one, otherwise a `no-changelog: <reason>` line.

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

