cleat#4667: the seven Rust crates reformatted from the saved 23-file patch (re-derived), the wrapper census regex tolerating rustfmt's line breaks, and `cargo fmt --check` in CI

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `.rs` sources in `crates/cleat-js-plugin/`, `crates/cleat-sdk/`, `crates/cleat-test/`, `crates/cleat-macro/`, `crates/cleat-js-link/`, `examples/rust-workflow/`, `tests/plugin-harness/testdata/rustworkflow/`, the regex in `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` (~:138) with `cmd/cleat-worker/plugin_wrapper_census_baseline_rust.txt` re-derived by the test's own mechanism, the `Makefile`'s `fmt-rust` target, and `.github/workflows/ci.yml` (one `cargo fmt --check` step in the Lint job). It must not run beside another task or pull request that changes any `.rs` file in those paths, that test or baseline, the `Makefile`'s `fmt-rust` target, or `.github/workflows/ci.yml`: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4667 (measured by the filer): `cargo fmt --check` fails on **7 of the Rust crates** and no CI job runs it: `crates/cleat-js-plugin`, `crates/cleat-sdk`, `crates/cleat-test`, `crates/cleat-macro`, `crates/cleat-js-link`, `examples/rust-workflow`, `tests/plugin-harness/testdata/rustworkflow`. There is no `rustfmt.toml`; `Makefile:404-407` (`fmt-rust`) runs `cargo fmt` (not `--check`) in two crates only; the Lint job runs clippy in three and no formatting. **The previous run of this task did the formatting and measured a consequence the first text missed:** rustfmt breaks the SDK's multi-line receiver chains, and the census test's regex (`self\.host\.plugin_call\(\s*"…"`) then finds **14 of the 18** wrapper calls — so the formatting cannot land without widening that regex. The owner approved the wider scope, and the previous run's work is saved as a patch.

**Reuse, then re-derive — a patch is a claim; the run measures.** The previous run left `task_state/cleat-4667-rust-fmt-check/artifacts/cleat-4667-formatted.patch` (23 files, 2572 insertions / 892 deletions). Apply it if it still applies at your head (it may not, after later merges — say so and fall back to `cargo fmt` over the seven), and then **measure everything yourself**: every "before/after" number in the PR body is from your run, never copied from this text or the old artifact.

**Read at your head, and quote what you find:** `cargo fmt --check` in each of the seven crates; `Makefile`'s `fmt-rust`; the Lint job's Rust steps in `.github/workflows/ci.yml`; `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go`'s `pluginWrapperSources` entries for rust (~:136-141 — the two regexes and `minCalls: []int{18, 0}`), `extractWrapperPairs`, `censusFailures`, `readBaseline` and how the baseline is generated; the existing baseline file's contents.

## For this task

**Deliverable: ONE branch that formats the seven crates, widens the census regex, re-derives its baseline, and adds the CI check. Read the push caveat before you claim a PR.**

1. **Apply the saved patch or re-run `cargo fmt`** over the seven crates — layout only; no behaviour, no dependency, no `Cargo.toml` edits. Record, per crate, `cargo fmt --check` failing **before** and exiting 0 **after**, from your own run.
2. **The regex change is part of the change, not a follow-up.** Widen the two rust patterns to tolerate rustfmt's line breaks in the receiver chain — e.g. `self\s*\.\s*host\s*\.\s*plugin_call\(\s*"([^"]+)",\s*"([^"]+)"` (and the streaming variant) — with the measured evidence in the PR: the narrow pattern finds **14** of the 18 calls after formatting; the widened one finds **18** (and the Python half was measured at 19 with the widened form — record what your run finds; if the count differs from 18, say why before changing `minCalls`). **`#[rustfmt::skip]` is forbidden** as a way to keep the count.
3. **Re-derive the baseline:** run the test's own census mechanism to regenerate `cmd/cleat-worker/plugin_wrapper_census_baseline_rust.txt` (do not hand-edit it) and show the diff. The test must pass with the widened regex and the new baseline, and it must **fail** with the narrow regex — the mutant: revert the two patterns → the test reports 14 of 18 and goes red; name it.
4. **Make the check permanent:** a `cargo fmt --check` step in the Lint job covering **every one of the seven crates** (a loop over one list; keep the list in one place), and extend `Makefile`'s `fmt-rust` to the same seven plus a `fmt-check` target that agrees with it. **Pin the rustfmt version you verified against** (the previous run's local rustfmt was 1.9.0-stable) and require the PR to carry **CI's own "Rustfmt check" step output and the version CI ran** — formatting skew between a local rustfmt and CI's `@stable` is UNMEASURED until CI runs; the PR is where it is measured.
5. **The push caveat — read it twice.** No agent token has pushed a `.github/workflows/` change; every workflow-touching PR this cycle came from the owner's clone. Make the whole change, commit it, run `cargo fmt --check` in all seven crates and `cargo build --all-targets` in the three crates CI builds, and **attempt the push**. If it succeeds, open the PR READY (`Refs #4667`, body "Closes nothing.") and report its number. **If it is refused for workflow scope, stop: leave the branch and commit untouched and report the branch, the full commit sha, the exact refused push command, and the PR you would have opened.** The previous run did this correctly — same shape.
6. **State the formatting delta:** `git diff --stat` over the seven crates plus the test and baseline, so the owner sees the blast radius.

**Not for this task:** clippy warning cleanup, `Cargo.toml`/`Cargo.lock`, any non-Rust file beyond the test/baseline/Makefile/workflow named above, any other Rust crate, any other workflow file, any migration.

## Acceptance

- All seven crates pass `cargo fmt --check`; the census test passes with the widened regex and re-derived baseline and fails with the narrow one (named); the CI step exists, covers the same seven, and its list agrees with the Makefile's; the PR carries CI's rustfmt version and step output, or says UNMEASURED because the push was refused.
- The push outcome is stated exactly: a PR number, or the refused push verbatim with the commit sha and branch.
- What the task asks for is built, or the PR/result says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
