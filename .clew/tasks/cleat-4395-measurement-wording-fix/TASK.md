cleat#4395: correct statements in the GOMEMLIMIT mixed-load measurement document and its README, plus one driver line

The mixed-load measurement for cleat#4395 merged with three statements that go beyond what its rows show (a non-Go range that omits 958 MiB and a "larger part" claim two rows do not decide; a "not higher at any limit" claim shown only at 614 MiB; a section-6 sentence that still defines the metric the document withdraws). This task corrects those three sentences in the one document, with no new measurement.

## For this task

**Serial hold, first line: this task edits `docs/benchmarks/gomemlimit-mixed-load.md`, ONE SENTENCE of `testdata/gomemlimit-mixed/README.md` and ONE LINE of `testdata/gomemlimit-mixed/gml_row.py`, and nothing else. It starts only after pull request cleat#4738 (the measurement itself, branch `feature/cleat-4395-gomemlimit-mixed-load-measurement`) has MERGED into `develop`: if `docs/benchmarks/gomemlimit-mixed-load.md` is not on `develop` when you start, stop and say so in your result. It must not run beside another open pull request that edits `docs/benchmarks/gomemlimit-mixed-load.md`, `testdata/gomemlimit-mixed/` or `docs/benchmarks/gomemlimit-mixed-load/`: if you find one when you start, stop and say so.**

**Deliverable: one PR to `develop`** (`Refs #4395`, milestone 0.7.0, a `no-changelog: <reason>` line of its own, and the PR body says "Closes nothing." Never write "does not close #4395" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It corrects six statements in `docs/benchmarks/gomemlimit-mixed-load.md`, one sentence of the README and one line of the driver; the statements are ones the round-3 reviewers of the measurement found to say more than the measured rows show. NO NEW MEASUREMENT: no row is run, no number is added that is not already in `docs/benchmarks/gomemlimit-mixed-load/raw.jsonl` or in the document's own tables. The document's conclusions stay what they are except where they rest on one of the three statements.**

## Background

The measurement (cleat#4395: what share of a loaded worker the Go heap is, and what `GOMEMLIMIT` does) merged with its raw rows, `testdata/gomemlimit-mixed/` (the driver `gml_row.py` and the parser `gml_parse.py`) and the document. Two reviewers read it after its third round and converged on: "Neither needs a new measurement. Contained edits to the document." The review cap of the process then blocked a further review of the 517 KB diff, so the statements below were never re-checked by a reviewer after the round-3 fixes, and the owner accepted the pull request on that basis. **This task is that last fix.** Read the numbers from the committed rows and the parser, never from this text:

`python3 -I testdata/gomemlimit-mixed/gml_parse.py --phases docs/benchmarks/gomemlimit-mixed-load/raw.jsonl` prints the section-6 phase table; `python3 -I testdata/gomemlimit-mixed/gml_parse.py --table --load bigheap docs/benchmarks/gomemlimit-mixed-load/raw.jsonl` prints the per-row table (READ `testdata/gomemlimit-mixed/README.md` for the exact arguments; say in the PR what you ran). Treat the document and the rows at `develop` as the truth, and the line numbers below (read at head 72cf62de of the measurement's branch) as a guide: find each statement by its quoted text.

## The six document edits, the README sentence and the driver line (each: what the document says, what is wrong, the fix; the reviewers' own words are quoted)

**Edit 1: section 0, answer 1, the large-heap Go share** (the paragraph that begins "The Go share there, at the end of recording", about line 21; and section 7(1), "In the large-heap load, at the end of recording, the Go heap was the biggest part of the process ...", about line 180).
- **The document says:** "with no limit Go in use was 354-484 MiB of 896-1,312 MiB `RssAnon` (non-Go 151-454 MiB, a range)" and then "the Go heap was the larger part of the process when no limit or a loose one applied" (section 7(1): "the biggest part ... (Go in use 307-484 MiB of 630-1,312 MiB)").
- **Reviewer 1:** "The 1,312 MiB and the 354 MiB come from `bigheap-k60-unset-r2`, whose pre-signal non-Go range is 150.9-**958.2** MiB, so the unset non-Go range is 151-958, not 151-454. ... Go is the larger part of `RssAnon` only if Go > `RssAnon`/2. ... So 2 of the 7 loose/unlimited rows do not decide it, one at each of unset and 614 MiB. The direction flatters the finding: the omitted 958 is what would show the overlap. Fix: correct the non-Go range to 151-958. Say 'in 5 of 7 rows; in `unset-r2` and `formula-upper-r2` the split's range does not decide it' in both section 0.1 and section 7(1)."
- **Reviewer 2:** "The 454 is `bigheap-k20-unset`'s 453.9, which is outside the K = 60 set the sentence describes ... `bigheap-k60-unset-r2` (Go in use 353.7 / `go_held` 1,161.0 against non-Go 150.9-958.2) nor `bigheap-k60-formula-upper-r2` (Go 307.1 / 479.5 against non-Go 150.9-323.3): only `go_held` puts Go above non-Go, and section 0.1 prints `go_inuse` only. ... Fix: state the non-Go range as 151-958, give `go_held` beside `go_inuse` (or say the conclusion rests on the held end of the range), and either narrow 'the larger part' to the four rows the range separates (unset rep 1, `formula-upper` reps 1 and 3, and `k20`) or say it is undecided in the other two."
- **What to do (edit 1, the range):** correct the non-Go range to 151-958 and print `go_held` beside `go_inuse` where the sentence draws its conclusion (read both from the parser's output). **Edit 4 below is the "larger part" qualification.** **Re-derive each figure you write from the parser and name the command in the PR body. If a number in this text differs from the parser's output, the parser is right, and you say so in the PR.**

**Edit 2: "not higher at any limit"** (section 0, answer 2, about line 26: "the resume's own high-water is not higher at any limit than in the unlimited rows"; and section 6, the bullet "What a limit did, per phase", about line 156: "So the resume's high-water was not higher under any limit than without one, in these rows; a limit did not make the resume reach more").
- **Reviewer 2:** "That is not established by the rows. For `bigheap-k60-unset` (unlimited rep 1) the resume's own high-water is bounded **above** by the final `memory.peak` 1,900.6 and **below** by its resume-window working-set sample `resume_max_ws_ratio` 0.81 x 2,048 MiB ~ 1,659 MiB; the 51 and 38 MiB rows read 1,782.7 and 1,772.0, inside that interval. The claim is therefore decided only for the 614 MiB rows (1,494-1,572 < 1,659) and undecided for the 38/51 rows: comparing an exact value against the unlimited row's *upper* bound does not settle it. ... Fix: add the lower bound (or the 0.81 sample) to the table/caption, restrict 'not higher' to the 614 MiB rows, and say the 38/51 comparison is undecided."
- **Reviewer 1** (the same point): "State the lower bound for rep 1 and narrow the 51/38 comparison to rep 2." (Against unlimited rep 2's exact 1,910 the 51/38 rows are lower; against rep 1 it is undecided.)
- **What to do:** restrict "not higher under any limit" to the 614 MiB rows in BOTH places; state that at 51 and 38 MiB the comparison with unlimited rep 1 is undecided (its resume high-water is bounded to roughly 1,659-1,901 MiB: derive the lower bound from the row's `resume_max_ws_ratio` and the container size in `raw.jsonl`, say how) and holds against rep 2; if the phase table does not print the lower bound, say so in the caption in one sentence rather than editing the parser (the parser is not in this task). Section 7(1)'s counterpart (about line 180) is already restricted to 614 MiB and stays as it is.

**Edit 3: the section 6 lead-in states the withdrawn metric** (about line 136, the paragraph that begins "The two phases must be read apart").
- **The document says:** "`memory.peak` is cumulative, so its value at the pre-signal reading is the peak of the **recording phase** (start to all-ten-suspended) and the row's final value less that is what the **resume** added."
- **Reviewer 1:** "This is exactly the reading the round-2 BLOCKER showed to be wrong. The table's own caption, fifteen lines later, says the opposite: 'The difference final - recording is not printed because it is not what the resume used.' ... Fix: replace the second half with the caption's high-water reading. For example: '...and the row's final value is `max(recording, resume)`, so the resume's own high-water is known only where the final exceeds it.'"
- **Reviewer 2:** "That is the round-2 BLOCKER's metric, stated as fact, and it contradicts three things on the same page: the table's caption ('The difference final - recording is not printed because it is **not** what the resume used'), the last bullet ('that figure is not the resume's use, and the claim is withdrawn'), and the PR body ('The earlier \"resume added\" figure ... is withdrawn'). Fix: replace with the high-water definition the caption uses."
- **What to do:** replace the second half of that sentence with the caption's high-water reading; keep the "Re-derive:" command. Search the whole document for any other sentence that defines or uses "what the resume added" (`grep -n 'resume added\|added by the resume' docs/benchmarks/gomemlimit-mixed-load.md`) and say what you found in the PR body.

**Edit 4: "the larger part / the biggest part of the process"** (section 0, answer 1 at about line 21: "the Go heap was the larger part of the process when no limit or a loose one applied"; section 7(1) at about line 180: "the Go heap was the biggest part of the process when no limit or a loose one applied (Go in use 307-484 MiB of 630-1,312 MiB `RssAnon` ...").
- **What to do:** qualify both statements to **"in 5 of 7 rows"** (the loose or unlimited large-heap rows) and **name the two rows the split's range does not decide**: `bigheap-k60-unset-r2` (Go in use 353.7 MiB / `go_held` 1,161.0 against a non-Go range of 150.9-958.2) and `bigheap-k60-formula-upper-r2` (Go 307.1 / 479.5 against non-Go 150.9-323.3). The test is Go > `RssAnon`/2 at the pre-signal reading: re-derive the seven rows from the parser's output and write the count the rows give; if it is not 5 of 7, the rows are right and you say so in the PR. Both statements in both places, with the numbers the parser prints.

**Edit 5: one range, said one way** (section 0, answer 1 at about line 18: "... against 360-436 MiB `RssAnon`").
- **Reviewer 2 (nit):** "the mixed unlimited rows' `RssAnon` is given as '360-436 MiB'; section 5 and the rows give 358-436 (`mixed-child-unset-r2` is 358.5 MiB). Use one range."
- **What to do:** read the three unlimited `mixed-child` rows' `RssAnon` after the load from the parser (`--table --load mixed`), write the range the rows give in that sentence, and make sections 0, 5 and 7 agree (`grep -n 'RssAnon' docs/benchmarks/gomemlimit-mixed-load.md` for the other places that quote it). The document already says 358-436 at about lines 124 and 129.

**Edit 6: the killed row's `reason` cell** (section 6's full per-row table, the row `bigheap-k60-unset-r3`, about line 174: ` oom_kill=0 docker_oom=true|false|137`).
- **Reviewer 2 (nit):** "the unescaped `|` characters split the cell, so the table row renders with three extra columns. Escape them (`\|`) in the document or have `finish()` join `container_state` with another separator."
- **What to do:** escape the two `|` in that one cell in the document (`\|`), nothing else in the row. The committed rows and the parser are not changed, so the parser prints that cell unescaped: **where the document says the table is the parser's output verbatim, add "except that the pipes in one `reason` cell are escaped for the Markdown table"** (find the sentence; `grep -n 'verbatim\|prints' docs/benchmarks/gomemlimit-mixed-load.md`).

**Edit 7: the README's safety sentence** (`testdata/gomemlimit-mixed/README.md`, "Safety the driver enforces", first bullet: "It refuses ... at a macOS memory pressure level of 2 or more, with swap grown by more than 1 GiB since the first row, or while more than one other PostgreSQL container runs. The sampler re-checks every 10 s and tears the row down if any trips, or if free disk falls below 50 GiB.").
- **Reviewer 2 (nit):** "a running row is torn down only at memory pressure level >= 4 (`gml_row.py:89`, `gate(hr, midrow=True)`), which the document's Deviations section states. Say so, or the README contradicts the record."
- **What is READ in the driver at the measurement's head (confirm at `develop`):** the sampler loop (`gml_row.py` about lines 268-285) checks every 10 s `disk_free_gib < 50` and then `gate(hr, midrow=True)`; `gate()` (about lines 84-93) refuses on `disk_free_gib < 55`, `host_avail_mib < 3 GiB`, pressure level `>= 4` when `midrow` (otherwise `>= 2`), and swap grown by more than 1 GiB; **the "more than one other PostgreSQL container" check is NOT in `gate()` and so is not re-checked mid-row.** The sentence "tears the row down if any trips" is therefore false as written (level 2 and 3, and the PostgreSQL-container count, do not tear a running row down).
- **What to do:** rewrite that one sentence so it says what the sampler does, from the code you read at `develop`: which conditions are re-checked every 10 s and with which thresholds, and that the start-only conditions (pressure level 2, the other-PostgreSQL-container count) apply only to starting a row. The document's Deviations section ("a row already running is torn down only at level 4") is the record it must agree with. No other change to the README.

**The driver line (`testdata/gomemlimit-mixed/gml_row.py`, about line 667; ONE line, the only change to that file).**
- **Reviewer 1:** "`gml_row.py:667` `{{range .RepoDigests}}{{.}}{{end}}` concatenates several digests with no separator. This does not matter for a local image (empty) or a single pull, and it is UNMEASURED, since no committed row exercised it."
- **What to do:** change the `docker image inspect -f` template on that one line so that several digests are joined with a separator that is not `|` (the line's own output is split on `|`): for example `{{range $i, $d := .RepoDigests}}{{if $i}},{{end}}{{$d}}{{end}}`. No other change to the file. **No container is started to try it:** show the line before and after, run `python3 -I -m py_compile testdata/gomemlimit-mixed/gml_row.py` and the parser's self-test, and say in the PR that the template's output with several digests is UNMEASURED (READ the Go template documentation for `range $i, $d` instead). If `docker image inspect` of a local image is possible without starting anything, you may show its output for the single-digest or empty case; say what you ran.

**The PR body must also carry the guard the third review round asked for (a nit about the merged PR's body, now this one's):** the `phase_values()` guard in `testdata/gomemlimit-mixed/gml_parse.py`, with its mutation, its red line and the green after, as CLAUDE.md rule 6 asks per guard. READ the reviewers' reproduction: in a COPY of `gml_parse.py` under `$TMPDIR`, change `elif fp > pp + 0.05:` to `elif True:`; the self-test exits 1 with `phase: final == pre -> bounded, never 0 added: got '1000.0', want '<= 1000.0'`; the unmutated copy exits 0. **Re-run it yourself, paste the red and green lines, and delete the copy.** The parser itself is not changed.

## For this task

1. **READ first**, at `develop`: the three places and the parser's output (commands above), the document's section 6 caption and Deviations section, and the nearby sentences each edit must stay consistent with (sections 0, 6 and 7). Say in the plan which sentences you will change and which rows decide each.
2. **Make edits 1 to 6 in the document, edit 7 in the README and the one driver line**, nothing else in those files: no re-wording that is not one of them, no new section. Anything the reviewers wrote that is not in edits 1 to 7 and the driver line is NOT in this task: if you find another inaccuracy while reading, list it in the PR body under "Not done" so a maintainer sees it.
3. **Check, with no container and no build:** the parser self-test (`python3 -I testdata/gomemlimit-mixed/gml_parse.py --self-test`), the two re-derivation commands, `scripts/check-doc-consistency.sh`, and the document checks CI runs on a docs-only change (READ `.github/workflows/` for the doc and link checks and run what runs locally; say what you could not run). Show each figure you changed next to the parser line it came from.

**The time.** The implementation phase has a hard limit of 180 minutes; this is a small edit, so **estimate in the plan and cut to fit 75 minutes**; the order is edit 3, edit 1, edit 4, edit 2, edit 5, edit 6, edit 7, the driver line, the guard's red and green lines.

**What the PR body must say:** for each edit the old sentence, the new sentence, the rows and the parser line that decide it; the commands you ran and their output; what you found in the search for other uses of the withdrawn metric; every claim READ, MEASURED (re-derived from the committed rows) or UNMEASURED; and **what is not done: any new measurement, any change to the parser, any other change to the driver or the README, the raw rows.**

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

