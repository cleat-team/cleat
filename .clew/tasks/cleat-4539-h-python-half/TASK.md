cleat#4539: the Python SDK handles an update that arrives during a wait at its own wake (host-side interruption, the Python binding)

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/cleat_sdk/host_calls.py` (and its tests), the `python (wasm/component_rewrite.go WitToEnvImport)` entry of `tests/plugin-harness/sdk_import_names_test.go`, `engine/python_wasm_e2e_test.go` (`pythonUnboundBaseline`), the host-call bullets of `LANGUAGE_SUPPORT.md` and `tiers.yaml`, and the files the contract names. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It must not run beside another task that edits `python-sdk/`.**

## For this task

**Deliverable: one PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **After it, a Python workflow that waits through the Python SDK's wait API is interrupted at its own wake and handles the update then — the same behaviour the Go, Rust and Java halves gave their SDKs.**

**What part 1 (merged, cleat#4737, commit `5a499358`) already is, READ at your head and confirm:** `ABI.md` section 2.61 defines the import `cleat_wait_for_event_resumable` (the eight parameters of `cleat_wait_for_event` plus `timeout_ms`, `deadline_ms`, `start_attempt`, `out_ptr`, `out_max_len`; READ the section IN FULL — do not restate it from this text). The Rust and Java halves are the models: `crates/cleat-sdk/` and `crates/cleat-java/` use it, and their baseline entries are gone. **READ the Rust half's implementation and its tests (merged) before writing anything.**

## The Python side as it is, and the scope (SETTLED by the maintainer, 2026-12-04)

- `python-sdk/cleat_sdk/host_calls.py` has `dispatch_updates` and the dispatch points; **it has no `wait_for_event` binding at all** (`grep -n 'wait_for_event' python-sdk/cleat_sdk/*.py` prints nothing). The harness test's python entry lists BOTH `cleat_wait_for_event` and `cleat_wait_for_event_resumable` as reached by nothing, and its comment says the two move together (`engine/python_wasm_e2e_test.go`'s `pythonUnboundBaseline` records the same fact from the other source).
- So this half **adds the Python SDK's wait API**: the bind-line `cleat_wait_for_event` AND the resumable form (the harness comment says they move together), with the resumable fields (deadline/attempt) and the interrupted outcome; the `python` entry and `pythonUnboundBaseline` move together in this commit. **THE MAINTAINER HAS ANSWERED (2026-12-04, recorded here so you do not have to guess): the absence is NOT deliberate — the Python half is in 0.7.0 on purpose, and prior-auth is a Python app, so a Python SDK without a wait makes the feature unusable from Python. BUILD IT.** Keep one guard: if your READ finds a design note or comment that says the absence IS deliberate, STOP at plan review and quote it — it would contradict this decision and a maintainer must settle it.

## What to build (the Rust/Java halves are the template; follow their shape)

1. **The binding**: the resumable import and its outcomes (including call-error code 9, the interrupted outcome — READ ABI §2.61 for the codes); the imported wait where the SDK still needs it.
2. **The Python API** (name it after the SDK's own conventions; READ `host_calls.py`'s public methods): a wait that, on an interrupted outcome, returns to the guest so the dispatch loop runs and the update is handled, then resumes the same wait with the DEADLINE and attempt count carried (the ABI's `deadline_ms`/`start_attempt`), never restarting the full timeout.
3. **The tests and their mutants**, mirroring the Rust half's: the interrupted outcome is surfaced and handled without losing the remaining deadline; the resumable call's replay is stable; a mutant that restarts the timeout on resume goes red; a mutant that swallows the interrupted outcome goes red. Tests run under the Python SDK's own suite (its Makefile target), quoted.
4. **The guard entries**: delete `cleat_wait_for_event_resumable` (and `cleat_wait_for_event` if and only if you bound it) from the `python (wasm/component_rewrite.go WitToEnvImport)` map in `tests/plugin-harness/sdk_import_names_test.go`, and the same names from `pythonUnboundBaseline` in `engine/python_wasm_e2e_test.go`; quote both tests before and after. **The map is shrink-only: delete entries, never relabel.**
5. **`LANGUAGE_SUPPORT.md` and `tiers.yaml`** host-call bullets, as the Rust/Java halves edited theirs. One `changelog.d/` fragment.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
