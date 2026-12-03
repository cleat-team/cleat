# Contract: cleat#4539: an update that arrives while a run waits in WaitForEvent is handled at its own wake, inside a slice (host-side interruption, part 1: the engine and the Go SDK)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **Engine (non-test):** `engine/wait_for_event.go`, a new `engine/wait_for_event_interrupt.go`, `engine/an_update_interrupts_a_wait.go`, `engine/types.go`, `engine/callerrors.go`, `engine/imports.go`, `engine/backend_wasmtime.go`, `engine/wasmtime_hostfuncs_workflow.go`; a step spec for the call (where the guards want it).
- **Go SDK and generator:** `cleat/runtime.go`, `cleat/runtime_signals.go`, `cleat/cleattest/` (the unwired-map entry), `wasm/generator.go`, `wasm/adapter_metadata.go`, `wasm/usage.go`.
- **Tests and fixtures:** the engine's tests for this change, the guard tables named in the task (test data only), `cmd/cleat/generated_adapter_compiles_test.go`, one small old-import guest for the old-guest test, `scripts/skip-ledger.d/` fragments if a dialect-specific test is added.
- **Docs:** `ABI.md`, `docs/reference/sdk-api.md`, `docs/how-to/wait-for-a-webhook.md`, `docs/how-to/call-an-update.md`, one `changelog.d/` fragment.
- **Not** `engine/updater.go`, `engine/signaller.go`, `engine/replayer.go`, `engine/step_dispatcher*.go` except for the smallest change the history-based decision needs (say which under "Deviations"), any store file or migration, **`crates/` (Rust), the Java, TypeScript, C# and Python SDK sources**, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`, the spike's document, the release notes on `release/v0.6.1`. **The prototype branch is never merged or cherry-picked.**
- **No second binary over a few hundred KiB is committed** (the prototype's 4.9 MB `updatewaitforevent_develop.wasm` is the example of what not to commit).
- **Acceptance's "each new test is shown red before and green after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **No database is needed for this task** (the held-run case, the one thing the spike could not show without a store, is part 2). **If a test you add needs a real store anyway, say so in the plan first, then start one PostgreSQL container at a time, named `cleat-cleat-4539-h-engine-go-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- A test that waits for an update or a wake has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4539`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4539" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests, the docs and the branches follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another SDK's half, design P, or a workaround: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
