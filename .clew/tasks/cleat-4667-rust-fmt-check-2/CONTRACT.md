# Contract: cleat-4667-rust-fmt-check-2: cleat#4667 (widened): formatting + the census regex + the CI check

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.rs` sources in the seven crates named in TASK.md; `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` (the two rust regexes) and `cmd/cleat-worker/plugin_wrapper_census_baseline_rust.txt` (re-derived by the test's own mechanism); `Makefile`'s `fmt-rust` (and a `fmt-check`); `.github/workflows/ci.yml` (one formatting step in the Lint job).
- **Not** `Cargo.toml`/`Cargo.lock`, any clippy warning, any other test or baseline, any other workflow file, any non-Rust source, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. A number copied from the previous artifact is UNMEASURED; re-derive it.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, `cargo clean`, or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree. **A failed workflow push is not a reason to amend, squash or force-push: leave the commit exactly as it is.**
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit (`diff -q` against a copy, as the previous run did).
- Before the FIRST push attempt: `cargo fmt --check` in all seven crates; `go test ./cmd/cleat-worker/ -run TestEveryPluginWrapperNamesAPluginAndFunctionTheWorkerRegisters` (green) and the same test red with the narrow regex; `cargo build --all-targets` in `crates/cleat-macro`, `crates/cleat-sdk`, `crates/cleat-test`; a YAML sanity read of the workflow edit. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR (or result) with `docker ps -a` before/after that you created none.

## Review phases

**Review phases read and think. They start no container, run no build and no benchmark, and do not check out the branch.** A reviewer reads the diff, the workflow step, the regex change and the commands' output, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4667` on a line of its own; the body says "Closes nothing."** READY when a PR exists; otherwise the result carries the same body plus the refused push and the commit sha.
- The body (or result) carries: per-crate `cargo fmt --check` before/after from this run; the patch's applicability (or the fallback to `cargo fmt`, with the reason); the regex before/after with the measured match counts (14 vs 18, and the Python 19 if re-measured); the re-derived baseline diff; the red test with the narrow regex; the CI step and the Makefile agreement; **CI's rustfmt version and the step's output, or UNMEASURED with the reason**; `git diff --stat`; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop and report what is done.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4667-rust-fmt-check-2`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`) once a PR exists; the owner pushes a refused branch first.
