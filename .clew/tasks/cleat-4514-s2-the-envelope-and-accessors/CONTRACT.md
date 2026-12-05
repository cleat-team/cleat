# Contract: cleat-4514-s2-the-envelope-and-accessors-HELD: the update envelope carries the caller, with the Go and Python accessors (S2, HELD on S0+S1)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0 is the maintainer's to set. Nothing touches `release/*`. **HELD: do not start until the pull request of `cleat-4514-s0-s1-record-the-caller` has merged.**

## Files

- `engine/updater.go` (the `updateDelivery` struct and the two places that fill it), `cleat/runtime_updates.go`, `python-sdk/cleat_sdk/host_calls.py`, `python-sdk/cleat_sdk/local_host.py`, `cleat/cleattest/cleattest.go`, `python-sdk/wit/cleat.wit` and `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_handlers.py` (comments only), a test (not a source line) in `crates/cleat-sdk/src/updates.rs`, `ABI.md` (section 2.26a and one row of section 5), `docs/reference/sdk-api.md` and `docs/how-to/call-an-update.md` (one passage each), their tests, one `changelog.d/` fragment.
- **Not** `engine/imports.go`, `engine/wasmtime_hostfuncs*.go`, `wasm/` (expected unchanged), `plugins/`, `auth/`, the store files and migrations (the S0+S1 task's), `crates/cleat-java/`, `crates/cleat-js-plugin/`, `packages/`, `LANGUAGE_SUPPORT.md`, `tiers.yaml` (unless a guard requires, and then say so), `CHANGELOG.md`, `CHANGELOG.md`, `ABI.md` (unless the task names it), `.github/workflows/`, `go.mod` / `go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED**; a claim you cannot place stays out.

## Safety

- **This machine is shared, and up to eight tasks run on it at once.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, and never delete files this task didn't create (CLAUDE.md).
- Never read, print or copy any credential, a sealed state or a key, including the agent's own.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle". An open transaction a test holds is closed on every exit path.
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- **Run `make wasmtime-archive` once in your worktree before any `go` command** (a fresh develop worktree needs it), and use a `git worktree` of your own: never check out in a shared tree.
- Before the FIRST push run, in your worktree: `gofmt -l`, `go vet` on the packages you touched, the whole-package guards of those packages (the tree-scanning ones: `scripts/check-skips.sh`, the doc-comment guard, the `cmd/cleat` fixture test) and the pinned lint if it is installed. A guard you did not run is UNMEASURED in the PR body.
- **This task needs no container. Start none.** The PR body states, with the command that shows it (`docker ps -a` before and after), that you created none. If a command you want needs one, say so in the plan: do not start it.
- **A mutant of a loop, a wait or a retry can make a test allocate without bound** (one such run filled a shared machine's swap to 28 GiB). Run every mutant with `-run` naming only that test and a SHORT `-timeout` (two minutes), say so if one reaches it, and quote the peak memory of any `go test` or build you run (`/usr/bin/time -l`) or say "not measured".

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4514`** on a line of its own, and says **"Closes nothing."** (Never write "does not close #4514" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails. A maintainer closes it.) It is created READY, not as a draft. PR bodies use `Closes #N` / `Refs #N`, never `cleat#N`.
- **The body must carry:** the per-test mutant list with the red test names (a mutant that goes red for an unrelated reason proves nothing), each command with the Go version it ran with and its result line, the per-claim status (READ / MEASURED / UNMEASURED) with its place or command, a **"Deviations"** section (or "none"), a **"Not done"** section, and a statement of the containers created. A body without them is a defect the reviewers will name.
- **Time:** the implementation phase has a hard limit of 180 minutes; **estimate the total in the plan and CUT to fit 150 minutes** in this order: items 1, 3, 4 (with their tests), then 6, then 7, then 2 (mark the buffer case UNMEASURED and say it is the first thing to measure), then 5's Rust test; never cut item 1(c) or item 3's cleared-between-updates test.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4514-s2-the-envelope-and-accessors-HELD`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
