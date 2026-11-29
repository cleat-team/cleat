cleat#4527: Rust SDK: README builds for wasm32-wasip1 (unrunnable) and documents an update-handler function that attaches no handler

Fix cleat#4527, as the issue below describes. It is copied here as it stood when this task was written. It is a documentation task.

## The issue: #4527, Rust SDK: README builds for wasm32-wasip1 (unrunnable) and documents an update-handler function that attaches no handler

Found while porting one realistic workflow (update handlers, query state, plugin calls, signals) to the Rust SDK on `release/v0.6.0` `70e51029`. The port passes the same 18 HTTP checks as Python once these are worked around. Each problem below would stop a reader who follows the README.

## 1. The README's build target produces a module the worker can't run

`crates/cleat-sdk/README.md` says to build for `wasm32-wasip1`. `cleat build --target rust` (`cmd/cleat/build_rust.go`) always uses **`wasm32-unknown-unknown`**, deliberately, to avoid nondeterministic WASI imports.

**Measured:** the same crate built for `wasm32-wasip1` imports `wasi_snapshot_preview1::{random_get, environ_get, environ_sizes_get, fd_write, proc_exit}`. None of these is in cleat's `env` ABI, and `random_get`/`environ_get` are exactly the nondeterminism sources the build tool's own comment names.

**Fix:** document `wasm32-unknown-unknown` (and `cleat build --target rust`), and remove the wasip1 instructions or scope them clearly.

## 2. The documented update-handler function attaches no handler; the one that works is undocumented and untested end to end

- The README's HostCalls table lists `register_update_handler` ("Register bi-directional update handler"). That function only **announces the name** to the host; it attaches no closure.
- The working API is `register_update_handler_fn(name, handler, validator)` (`crates/cleat-sdk/src/updates.rs:140`). It appears in neither the README nor `docs/reference/sdk-api.md`.
- Using only the documented function **compiles**, then refuses every update with `no update handler registered for <name>`. That reads like a typo in the name, not the wrong function.
- I found **no end-to-end use of `register_update_handler_fn`** in `examples/`, `tests/` or `testdata/`, only native unit tests in `updates.rs`. A Java bug of exactly this kind (#4524: an update completion that never reaches the host) went unnoticed because Java had no live update test either.

**Fix:** document `register_update_handler_fn` in the README and `sdk-api.md`. Either have `register_update_handler` take the closure, or deprecate it with a pointer. Add a live (real WASM, real engine) update test for Rust.

## 3. Smaller

- **`#[cleat_entry]` requires the host parameter to be named `h`.** The macro rewrites the first parameter as `h: &cleat_sdk::HostCalls` whatever it's called. Naming it `host` gives `error[E0425]: cannot find value 'host' in this scope`, with no hint at the cause. *Fix:* keep the user's name, or emit a clear compile error from the macro.
- **A handler with no validator needs a turbofish:** `None::<fn(&str) -> Result<(), String>>`. A plain `None` is `E0283`. *Fix:* add a validator-less variant or a builder.

## What worked well
- `Err(String)` from a handler reaches the caller's `error_msg` verbatim.
- The determinism vet's R008 refuses `HashMap`/`HashSet` iteration at build time.
- A `path =` dependency on `crates/cleat-sdk` builds from outside the checkout.
- Module size: 153 KB.
- Cold start: 0.33 s.


## For this task

- Parts 1 and 3, and part 2's documentation: `crates/cleat-sdk/README.md` names `wasm32-unknown-unknown` and `cleat build --target rust`; it documents `register_update_handler_fn` (with an example) and what `register_update_handler` alone does. Add the same function to `docs/reference/sdk-api.md`'s Rust section. Check each against `cmd/cleat/build_rust.go` and `crates/cleat-sdk/src/updates.rs`.
- Follow-up, not this task: an end-to-end test of `register_update_handler_fn`.
- **This task does the documentation parts only:** READMEs, `docs/`, and shipped examples. Each part that needs a change to SDK library code, the CLI, templates, tests or packaging goes in the PR under "Follow-ups", one line each, with the file it would change. The maintainers file them.
- **Closing:** if the PR does every part of the issue, `Closes #N`. Otherwise `Refs #N`, plus the sentence `Does not close it.` (CLAUDE.md rule 3), and check `closingIssuesReferences` is empty after opening.

## Acceptance

- What the issue asks for is written, or the PR says which part isn't, and why.
- Every link resolves (relative links to files that exist on `develop`), and every command or request shown matches the code you cite.
- `scripts/` and CI's docs checks pass. Run any docs or link check the repository has locally, and say which you ran in the PR, each with its summary line.
- The PR body lists each behaviour you documented with where you confirmed it (file and function, or a command you ran), labelled measured, derived or read from the code.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - a docs-only PR needs no `changelog.d` fragment and no `no-changelog:` line;
  - the PR body has `Closes #N` with a plain hash, on a line of its own;
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail;
  - every claim is labelled measured, derived or read from the code.
- **Docs describe the code on `develop`, not the issue.** Each behaviour the issue reports was observed on 0.6.0. Check every one against the code before writing it down, and cite the file and function. Where the code and the issue disagree, follow the code and say so in the PR.
- **Never change product code** (`engine/`, `cmd/`, `plugin/`, `plugins/`, `auth/`, `cleat/`, the SDKs' library code). If the docs can't be right without a code change, write the docs for today's behaviour, and say in the PR what should change, as a follow-up.
- **This machine is shared.**
  - Never run `go clean -cache`, `-modcache` or any prune.
  - Never stop or remove containers you didn't create, and never use a `ws-cleat-*` container: those belong to other work.
  - If you run anything against a database, start your own container on an ephemeral port (`-p 127.0.0.1::5432`, then read the port back), use a fresh database, and remove the container when you finish.
- No `.github/workflows/` edit: the token can't push one.
