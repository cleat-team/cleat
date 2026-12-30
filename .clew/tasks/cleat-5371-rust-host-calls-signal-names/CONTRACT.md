# Contract: cleat-5371-rust-host-calls-signal-names (crates/cleat-sdk host_calls.rs: no silent "[]" signal list on a serde error)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`crates/cleat-sdk/src/host_calls.rs`, `crates/cleat-sdk/src/lib.rs` (the `call_error_tests` module or a new test module), `crates/cleat-sdk/src/test.rs` (only if a test helper is needed), `crates/cleat-sdk/tests/` (a new or existing integration test file — name it), one new `changelog.d/` fragment.

**Not**: any other SDK (Go, Python, TypeScript, Java, C#), the WIT, the host/engine side, `crates/cleat-sdk/src/plugins.rs`, any other `eprintln`. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- All five sites are changed; each PR body row names the direction (propagate vs infallible encoding) and why; no `"[]"` fallback and no guest stderr write for the unreachable error remains.
- Tests cover escaping (quote, backslash, control, non-ASCII) and the exact JSON given to the host import; a named mutant makes them red.
- The raw-import scan test passes; `cargo test`, clippy/lint-rust, `bash scripts/lint.sh`; changelog fragment follows `changelog.d/README.md` (`section: fixed`).
- Only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: each site and direction, the tests and mutant, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5371-rust-host-calls-signal-names` and nothing else. Merge is by the agent; never merge on red.
