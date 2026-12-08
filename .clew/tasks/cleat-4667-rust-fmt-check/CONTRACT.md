# Contract: cleat-4667-rust-fmt-check: cleat#4667: the seven Rust crates formatted, and cargo fmt --check in CI

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `.rs` sources in the seven crates named in TASK.md; `Makefile`'s `fmt-rust` target (and a `fmt-check` target if added); `.github/workflows/ci.yml` (one formatting step in the Lint job).
- **Not** `Cargo.toml`/`Cargo.lock`, any clippy warning, any other workflow file, any non-Rust source, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, `cargo clean`, or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree. **A failed workflow push is not a reason to amend, squash or force-push: leave the commit exactly as it is** so the owner can push that sha.
- Before the FIRST push attempt: `cargo fmt --check` in all seven crates, `cargo build --all-targets` in `crates/cleat-macro`, `crates/cleat-sdk`, `crates/cleat-test`, and a YAML sanity read of the workflow edit. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR (or result) with `docker ps -a` before/after that you created none.

## Review phases

**Review phases read and think. They start no container, run no build and no benchmark, and do not check out the branch.** A reviewer reads the diff, the workflow step and the formatting commands' output, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4667` on a line of its own; the body says "Closes nothing."** If the push succeeds it is created READY, not as a draft; if the push is refused, the result carries the same body text plus the refused command and the commit sha.
- The body (or result) carries: per-crate `cargo fmt --check` before/after; the CI step as added; the agreement between the CI list and any Makefile list; `git diff --stat`; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 120-minute implementation limit; over 90 minutes, stop and report what is done.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4667-rust-fmt-check`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`) once a PR exists; the owner pushes a refused branch first.
