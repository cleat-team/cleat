Rust host_calls.rs: five sites silently substitute "[]" for the caller's signal list on a serde error — propagate or make the encoding infallible

Read cleat#5371. `crates/cleat-sdk/src/host_calls.rs` has five sites (at `96e96e04`: lines 909, 947, 1414, 1569, 1629 — re-derive with `git grep -n 'failed to serialize signal names' origin/develop -- crates/`) that do roughly:

```rust
let names_json = serde_json::to_string(signal_names).unwrap_or_else(|e| {
    eprintln!("warning: failed to serialize signal names: {}", e);
    "[]".to_string()
});
```

On a serialization error (unreachable in practice for `&[&str]`) the code prints to guest stderr — which now has an explicit per-execution cap (cleat#5301) — and waits for **zero** signals instead of the caller's list. Found by the 0.8.1 RC docs-vs-code review (finding C4). Not release-gating.

**For this task.** ONE PR to `develop`, READY, `Closes #5371`, branch `feature/cleat-5371-rust-host-calls-signal-names`.

1. **Read all five sites** and say, for each, which direction it takes and why: the functions that return `Result` (e.g. `coded_wait_for_event`, `coded_wait_for_event_resumable`) can propagate the serialization error (map it into the error type they return — read `CodedCallError`/`CallError` first; if the type cannot carry it, say so). Functions that cannot return an error must encode the names with a path that cannot fail — e.g. build the JSON array by hand with correct escaping for `"`, `\` and control characters, or a serde_json path you prove infallible — with no silent `[]` and no guest stderr write for an unreachable error. Do not swap one silent fallback for an `.expect()` panic in a wasm guest unless the PR body argues why that cannot trap a run.
2. **Tests.** Cover the encoding with names that need escapes (a quote, a backslash, a control character, a non-ASCII name) and prove the JSON handed to the host import (`imports::cleat_wait_for_event` / its sibling's names argument) equals the caller's list; for any site that now propagates, a test of that path. The crate's unit tests live in `crates/cleat-sdk/src/lib.rs` (`mod call_error_tests`) and `src/test.rs`; integration tests in `crates/cleat-sdk/tests/`. Name the mutant that turns the new tests red (e.g. restore the `"[]"` fallback → the JSON-equality test fails).
3. **Careful with the raw-import scan.** The comment above `coded_wait_for_event` says a private helper that reaches the raw import would fail the scan test (`plugin_deps_scan_test.go`, discussed in `docs/design/plugin-operation-names-measured.md`; find its Go test with `git grep -ln 'pub fn' -- '*_test.go'` or similar). A helper that only encodes the signal names is fine; run that test.
4. **Verify** (each command with its result line): `cargo test` for the crate (name the exact command — `cargo test -p cleat-sdk` in the workspace or `make test` in `crates/cleat-sdk/Makefile`); `cargo clippy` / `make lint-rust` if that is the repo's target; the Go raw-import scan test; `bash scripts/lint.sh`. One `changelog.d/5371-<slug>.md` (`section: fixed`; follow `changelog.d/README.md`).
5. **Not in scope:** the Go, Python, TypeScript, Java or C# SDKs; the WIT; the host side; changing what a signal list means; any other `eprintln` in the crate.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5371` on its own line; body: each of the five sites and its direction, the tests and mutant, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
