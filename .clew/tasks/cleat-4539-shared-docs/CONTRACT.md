# Contract: cleat-4539-shared-docs: the shared documents for cleat#4539

The base is current `develop`. The PR targets `develop`, milestone 0.7.0 is the maintainer's to set. Nothing touches `release/*`.

## Files

- **Documents:** `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md`, `docs/how-to/design-an-application-on-cleat.md` (only the update-during-wait passage, about 152-168), `docs/operations/upgrading.md` (one passage: "Worker binary upgrade (rolling restart)"), `crates/cleat-sdk/README.md` and `crates/cleat-java/README.md` (only the sentences about the wait's frontier check and the held run named in the task).
- **Comments only:** `cleat/runtime_signals.go` (lines about 316-324), `crates/cleat-sdk/src/host_calls.rs` (the one sentence about part 2 at about 884-890), `crates/cleat-java/src/main/java/cleat/HostCalls.java` (the javadoc sentence at about 1314-1319). **No code line changes, no line is moved or reflowed beyond the sentence.**
- **Changelog fragments:** `changelog.d/4539-go-wait-for-event-handles-an-update-at-its-own-wake.md`, `changelog.d/4539-an-update-pending-when-a-wait-for-event-slice-expires-is-handled-then.md` (items 6), `changelog.d/4539-java-wait-for-event-handles-an-update-at-its-own-wake.md` (item 7). **Not** a new fragment unless a repository guard requires one for the comment edits (READ the guard; say which).
- **Not** `ABI.md`, `CHANGELOG.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml`, the TypeScript fragment (read-only), any source line of code, `engine/`, `cmd/`, `.github/workflows/`, `go.mod` / `go.sum`, the app guide and skill pages, the Python SDK.
- **Every claim about behaviour in a changed document carries one of the four statuses of the task**; the PR body lists each changed claim, its status and its place or command. A claim you cannot place stays out.

## Safety

- **This machine is shared, and up to eight tasks run on it at once.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, and never delete files this task didn't create (CLAUDE.md).
- Never read, print or copy any credential, including the agent's own.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **This task needs no PostgreSQL and no container. Start none.** If a command you want to run needs one, say so in the plan: do not start it. The PR body states, with the command that shows it (`docker ps -a` output), that you started none.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **A runaway test or build can fill a shared machine's memory** (one wait-loop mutant filled the swap to 28 GiB). This task has no mutant and runs no loop; run every go/cargo/java check you do run with a SHORT timeout (`-timeout 5m` for `go test`, a bounded command for the others) and say if one reaches it. Quote the peak memory of any `go test` or build you run (`/usr/bin/time -l`) or say "not measured".

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4539` and `Refs #4750`** on lines of their own, and says **"Closes nothing."** It is created READY, not as a draft.
- **The body must carry:** the per-claim table (the changed claim, its status, its place or command); the list of files changed with the reason for each; the commands run with their Go/cargo/Java versions and result lines; what differs from the task text (the line numbers); **a "Deviations" section (or "none") and a "Not done" section** (including the dispatch-point table rows if you left them, and any generated comment you left). A body without them is a defect the reviewers will name.
- **Time:** the implementation phase has a hard limit of 180 minutes; this task is documents: **estimate the total in the plan and CUT to fit 90 minutes** in this order: items 1, 2, 3, 9, then 6, 7, 4, 8; say what you cut and mark it UNMEASURED.
- **Public wording** follows CLAUDE.md rule 4.
- **The branch is `feature/cleat-4539-shared-docs`** and nothing else.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
