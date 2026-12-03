# Contract: cleat#4539: the TypeScript SDK handles an update that arrives during waitForEvent at its own wake (host-side interruption, the TypeScript half)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **TypeScript SDK:** `packages/cleat-ts/groups/plugins.ts`, `packages/cleat-ts/host-calls.d/plugins.json`, `packages/cleat-ts/host-calls.json` only if its guard needs it, the SDK's documentation that states the wait's behaviour.
- **JS plugin:** `crates/cleat-js-plugin/src/groups/plugins.rs` (the new binding) and, only if needed, `crates/cleat-js-plugin/src/groups/updates.rs`.
- **Inventory documents:** `LANGUAGE_SUPPORT.md` (the host-call bullet only) and `tiers.yaml` (the host-call bindings line only).
- **Tests and guard data:** new TypeScript-guest e2e test file(s), `tests/plugin-harness/sdk_import_names_test.go` (the TypeScript entry only, if it names the import).
- **One new `changelog.d/` fragment, and the sentences about this SDK's coverage in the FOUR existing fragments** `changelog.d/4539-a-rust-or-typescript-guest-built-with-this-sdk-needs-a-worker-of-this-release.md`, `changelog.d/4539-an-update-pending-when-a-wait-for-event-slice-expires-is-handled-then.md`, `changelog.d/4539-go-wait-for-event-handles-an-update-at-its-own-wake.md` and `changelog.d/4539-java-wait-for-event-handles-an-update-at-its-own-wake.md` (the first attempt edited all four without listing them: edit ONLY the sentences that say the TypeScript SDK is unchanged or that an update is handled only when the wait returns, list each edit by file under "Files" in the PR body, and **label the claim that an update pending at a slice's expiry is handled at that wake: it is the ENGINE's check F, measured with a Go guest and a real cgo guest (cleat#4746), and READ, not measured, for this SDK unless your test measures it**). `docs/tutorials/typescript-quick-start.md`: only the sentence that states the wait's behaviour, if it is false after your change (the first attempt changed one line). `tiers.yaml`: the host-call bindings line and the count lines it forces, each changed line listed in the body.
- **Not** `crates/cleat-sdk/` (the Rust half's), `crates/cleat-java/`, `cleat/`, `wasm/`, any other engine source, `docs/how-to/*`, `docs/reference/sdk-api.md`, `ABI.md`, `CHANGELOG.md`, `.github/workflows/`, `go.mod` / `go.sum`.
- **No second binary over a few hundred KiB is committed.**
- **Acceptance's "each new test is shown red before and green after" is met by the mutants named in the task.** CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Prefer tests with no database.** The engine's end-to-end tests that build a guest need no database container (READ them). **If a test you add needs a real store, say so in the plan first, then start one PostgreSQL container at a time, named `cleat-cleat-4539-h-ts-half-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container**; if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (do not stop one that is not yours).
- **Disk gate for a container or a toolchain build: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`).**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- A test that waits for an update or a wake has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- **A mutant of a loop or a wait can make a guest or a test allocate without bound (one such run, a stop-bit mutant of a wait loop with no short timeout, filled this machine's swap to 28 GiB). Run every such mutant with `-run` naming only that test, a SHORT `-timeout` (two minutes, not ten), and a memory bound where the tool allows one (for example `GOMEMLIMIT` on the test binary, or `ulimit -v` in the shell that runs it); if a mutant run reaches its timeout, say so in the PR body with what it cost (peak swap or memory if you can read it), and do not repeat it.**
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4539`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4539" or any negated closing reference.
- **The branch is `feature/cleat-4539-h-ts-half-2`** and nothing else (NOT `feature/cleat-4539-h-ts-half`: that is #4754's, abandoned): do not push a branch with another prefix (an extra branch opens a second pull request for one task).
- **Public wording:** the PR, its commits, the tests, the docs and the branches follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another SDK's half, the engine's part 2 (unless this IS part 2), design P, or a workaround: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
- **Time:** the implementation phase has a hard limit of 180 minutes. Estimate the total in the plan; reproduce the blocker first (item 1), fix it (item 2), the test and mutants (item 3), then the SHOULD_FIXes and the body. Cut from the end and mark it UNMEASURED; never cut the red-then-green of the new test.
- **Memory bound for the new mutant (a wait loop):** run it with `-run` naming only that test, `-timeout 2m`, and `GOMEMLIMIT`; `ulimit -v` is no bound on darwin. The real bounds on a runaway are the 2-minute timeout and the test driver's wake cap (`tsMaxWakes`); **quote the peak memory of each mutant run from `/usr/bin/time -l`** (the first attempt promised this in its plan and its PR did not say it).
