cleat#4667: the seven Rust crates `cargo fmt --check` rejects are formatted, and CI runs `cargo fmt --check` over every one of them

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `.rs` sources in `crates/cleat-js-plugin/`, `crates/cleat-sdk/`, `crates/cleat-test/`, `crates/cleat-macro/`, `crates/cleat-js-link/`, `examples/rust-workflow/`, `tests/plugin-harness/testdata/rustworkflow/`, the `Makefile`'s `fmt-rust` target, and `.github/workflows/ci.yml` (one `cargo fmt --check` step in the Lint job). It must not run beside another task or pull request that changes any `.rs` file in those paths, the `Makefile`'s `fmt-rust` target, or `.github/workflows/ci.yml`: if you find one open when you start, stop and say so. A PR touching only a crate's `README.md` is not a conflict. No migration.**

## Why this task exists

cleat#4667 (measured by the filer): `cargo fmt --check` fails on **7 of the Rust crates** and **no CI job runs it**: `crates/cleat-js-plugin`, `crates/cleat-sdk`, `crates/cleat-test`, `crates/cleat-macro`, `crates/cleat-js-link`, `examples/rust-workflow`, `tests/plugin-harness/testdata/rustworkflow`. There is no `rustfmt.toml`. `Makefile:404-407` (`fmt-rust`) runs `cargo fmt` — not `--check` — and only in `crates/cleat-macro` and `crates/cleat-sdk`. CI's Lint job (`ci.yml`, around :1951-1973) runs `cargo clippy --all-targets -- -D warnings` for three crates and has no formatting step at all. So formatting drift is invisible until someone runs fmt by hand.

**Read at your head, and quote what you find:** `cargo fmt --check` in each of the seven crates (the failing list, per crate); `Makefile`'s `fmt-rust` target; the Lint job's Rust steps in `.github/workflows/ci.yml` and where a fmt step fits beside them; `crash.yml`/`ecosystem-ci.yml`'s Rust jobs if they already run anything format-adjacent.

## For this task

**Deliverable: ONE branch that formats the seven crates and adds the CI check. Read the push caveat below before you claim a PR.**

1. **Format the seven crates** with `cargo fmt` — only layout changes; no behaviour, no dependency, no `Cargo.toml` edits. Record, per crate, `cargo fmt --check` failing **before** and exiting 0 **after**, with the command and its output line.
2. **Make the check permanent:** a `cargo fmt --check` step in the Lint job in `.github/workflows/ci.yml` covering **every one of the seven crates** (a loop over the list is fine; keep the list in one place and say where). If you extend `Makefile`'s `fmt-rust` to the same seven and add a `fmt-check` target, say so; it must agree with the CI list.
3. **The push caveat — read it twice.** No agent token has ever pushed a `.github/workflows/` change: every workflow-touching PR this cycle was pushed from the owner's clone. So:
   - Make the whole change (source + workflow step), commit it, and run `cargo fmt --check` in all seven crates plus `cargo build --all-targets` in the three crates CI builds today.
   - **Attempt the push.** If it succeeds, open the PR as usual (READY, `Refs #4667`, body says "Closes nothing.") and report its number.
   - **If the push is refused for workflow scope, stop cleanly:** leave the branch in place in your worktree, do **not** rewrite or drop the commit, and report in your result the branch name, the **full commit sha**, the exact push command that was refused verbatim, and the PR you would have opened. Never claim a PR you could not push; never split the workflow file out silently — the commit stays whole so the owner can push the same sha.
4. **State the formatting delta:** `git diff --stat` over the seven crates, so the owner sees the blast radius (layout only).

**Not for this task:** `cargo clippy` warning cleanup, `Cargo.toml`/`Cargo.lock`, any non-Rust file, the other rust crates outside the seven, any other workflow file, any migration.

## Acceptance

- All seven crates pass `cargo fmt --check`; the CI step exists and covers the same seven; the workflow's list and any Makefile list agree; the diff is layout-only (`git diff --stat` shown).
- The push outcome is stated exactly: a PR number, or the refused push verbatim with the commit sha and branch.
- What the task asks for is built, or the PR/result says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
