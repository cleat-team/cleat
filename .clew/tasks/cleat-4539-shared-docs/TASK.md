cleat#4539: the shared documents say what is true now about an update that arrives during WaitForEvent, with each claim's status

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md`, `docs/how-to/design-an-application-on-cleat.md`, one passage of `docs/operations/upgrading.md`, the sentences named below in `crates/cleat-sdk/README.md` and `crates/cleat-java/README.md`, four COMMENTS (`cleat/runtime_signals.go`, `crates/cleat-sdk/src/host_calls.rs`, `crates/cleat-java/src/main/java/cleat/HostCalls.java`) and the `changelog.d/4539-*` fragments. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result. The application guide and the skill are NOT this task (the owner said they wait for everything); a later task that edits `design-an-application-on-cleat.md` starts after this one merges.**

## Why this task exists

cleat#4539 made a workflow that waits in `WaitForEvent` handle an update at the wake that follows it, in four steps that are all merged on `develop`: the Go SDK and the engine's part 1 (cleat#4737), part 2, the engine's frontier check (cleat#4746), the Rust (cleat#4743), Java (cleat#4745) and TypeScript (cleat#4756) halves, and cleat#4513's rewrite of the long-poll text (cleat#4751). Each of those said "the shared documents are false after this PR; a docs task follows" under "Not done". This is that task. **A held run is also now MEASURED (cleat#4749, merged): a held `WaitForEvent` takes the update only at its slice's end, up to one slice late; cleat#4750 is open for it.**

## What changed since the list for this task was made (READ each place at your head; say in the PR what differs from this text)

The list was made before #4751, #4749 and #4756 merged. Re-read at `develop` `a3a70265` (2026-12-03T19:43Z):
- `docs/how-to/call-an-update.md`: the "Known issues" `WaitForEvent` bullet is now at lines about 318-324 (the list said ~284); the dispatch-point table (about 301-302) has Python, Java and Go rows and **no Rust and no TypeScript row**; the block about 55-110 was rewritten by #4751: read it only so that nothing you write contradicts it.
- `docs/reference/sdk-api.md`: the "two exceptions" paragraph is about 802-820, and its last sentences (815-820) are false for Go (part 2), Rust, Java and TypeScript.
- `docs/how-to/design-an-application-on-cleat.md`: "Two exceptions" is about 152-168; exception 2 says "(#4539, open): ... not handled until the wait returns", and recommends a loop of `AwaitSignals` slices "the issue ... did not measure".
- `cleat/runtime_signals.go` lines about 316-324: a code COMMENT that says "NOT covered: an update that is pending when a slice EXPIRES is still handled only when the wait returns (the frontier check, the next part of cleat#4539)".
- **New since the list:** four more places say "until the engine's part 2 (the frontier check) lands": `crates/cleat-sdk/README.md` about 293-297, `crates/cleat-java/README.md` about 266-268, the doc comment at `crates/cleat-sdk/src/host_calls.rs` about 884-890 and the javadoc at `crates/cleat-java/src/main/java/cleat/HostCalls.java` about 1314-1319. The Rust README also says an update "for a run the worker holds in memory" is not covered, although the worker holds only Go, Python and C# runs (READ `cmd/cleat-worker/config.go` about line 181 and the Java README's own sentence): check and correct it.
- `docs/operations/upgrading.md` "Worker binary upgrade (rolling restart)" (line 48) is where upgrade order is explained.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4539` and `Refs #4750` on lines of their own, whose body says "Closes nothing."** (Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails. A maintainer closes #4539.) No `ABI.md`, no `CHANGELOG.md`.

**The rule for every sentence you write or keep about behaviour: it carries its status in words a reader sees, and the PR body lists each with its place or command.** Use these four, no others:
- **engine-measured:** measured with a Go guest and a real cgo guest by the engine's own tests (cleat#4746, the engine's checks I and F);
- **measured for this SDK:** measured by that SDK's own end-to-end test (name the test and the SDK);
- **read:** read in the code at a named place, not run;
- **unmeasured:** not measured (say what would measure it).
**READ before you write:** the TypeScript method's own JSDoc (`packages/cleat-ts/groups/plugins.ts`, `waitForEvent`) and the TypeScript changelog fragment `changelog.d/4539-typescript-wait-for-event-handles-an-update-at-its-own-wake.md`, the Rust doc comment (`crates/cleat-sdk/src/host_calls.rs` about 884), the Java javadoc and README, and the PR bodies of cleat#4743, #4745, #4746, #4749, #4756: they hold the statuses each claim was merged with. **Do not upgrade a status**: a claim that was `read` there stays `read` here unless you measure it (and then you name the test or command).

**What to write, item by item (READ each region first; keep the page's own voice and length; change only what is false or missing):**

1. **`docs/how-to/call-an-update.md`**: (a) the "Known issues" `WaitForEvent` bullet: say what is true per SDK now: **Go, Rust, Java and TypeScript**: an update that arrives while the run is inside a slice of the wait is handled at the wake that follows it, and the wait keeps its original deadline; an update pending at the instant a slice expires (and one already pending when the wait starts) is handled at that wake too, on a worker of this release (the engine's check F: **engine-measured** with a Go guest and a real cgo guest; **read, not measured,** for Rust, Java and TypeScript slice expiry unless the PR you read says it was measured for that SDK: say per SDK what each PR says); **Python**: unchanged, an update that arrives during the wait is handled when it returns. The cleat#4539 issue link stays until a maintainer closes it. (b) The dispatch-point table: add the Rust and TypeScript rows only if each SDK's own README states its dispatch points (copy those, with the source named); if it does not, leave the table and name it under "Not done". (c) State the **held-run limit as MEASURED**: a `WaitForEvent` that the worker holds in memory (Go; a run whose wait is due within `--resident-window-floor`) takes the update **only at the end of its slice, up to one slice late** (cleat#4749), link cleat#4750. Say which SDKs the worker holds (Go, Python, C#: **read**); a Rust, Java or TypeScript run is not held, so the limit does not arise for them (**read**, the Java README's sentence and `config.go`). Keep the existing, already-measured sentence about a held SLEEP or signal wait (8.2 s case) as it is. (d) **The limits, in plain words, as limits and not as promises** (see "The three limits" below).
2. **`docs/reference/sdk-api.md`** (about 802-820): the same facts at reference depth: rewrite the last sentences (which say the Rust, Java, TypeScript and Python SDKs "have not taken this step yet" and that an update pending at a slice's expiry is "still handled only when the wait returns") to the status per SDK above; keep the held-wait exception (measured 8.2 s) and add the held `WaitForEvent` limit with its link; the three limits.
3. **`docs/how-to/design-an-application-on-cleat.md`** (about 152-168): exception 2 ("`WaitForEvent` (#4539, open)") becomes what is true: the limit that remains for `WaitForEvent` is the **held-run case** (measured, #4749, #4750) and the three limits; **remove the recommendation of a hand-written loop of `AwaitSignals` slices as the workaround** unless you can say what status it has now (it was never measured, and the slices are subject to exception 1): if you keep it, label it `unmeasured`. **Do not touch the rest of the page** (the app guide and the skill wait; a later task edits it).
4. **`cleat/runtime_signals.go`** lines about 316-324: a COMMENT only: replace "NOT covered: an update that is pending when a slice EXPIRES ..." with what is true (covered by the engine's check F, cleat#4746; **read** for the Go SDK's own end, with the status the Go SDK PR gave it); no code change, no moved line of code; run `gofmt -l`, `go vet ./cleat/` and `go build ./...` and say so.
5. **`docs/how-to/call-an-update.md` about 55-110 (#4751's rewrite)**: **read only**: if a sentence there contradicts what you wrote in items 1-3, say so in the PR under "Deviations" and fix the minimum; otherwise leave it.
6. **The Go and part-2 changelog fragments** (`changelog.d/4539-go-wait-for-event-handles-an-update-at-its-own-wake.md`, `changelog.d/4539-an-update-pending-when-a-wait-for-event-slice-expires-is-handled-then.md`): "one for a run the worker holds in memory is not covered by this entry (UNMEASURED; cleat#4539 stays open for it)" / "A run the worker holds in memory is not covered by this entry (cleat#4539 stays open for it)": **measured since cleat#4749**: say so, in one clause each (a held `WaitForEvent` takes the update only at its slice's end, up to one slice late: measured, cleat#4750 open). **These two fragments only.**
7. **The Java fragment** (`changelog.d/4539-java-wait-for-event-handles-an-update-at-its-own-wake.md`): the sentence "an update pending the moment a slice expires is handled at that wake too on a worker of this release" must say it is the engine's check F (**engine-measured**, cleat#4746) and **read, not measured, for Java** unless the Java PR (cleat#4745) measured it (READ its body and say which). One clause. The TypeScript fragment already carries this labelling (cleat#4756): read it and leave it unless it contradicts a page you edited.
8. **NEW: the four stale "until part 2 lands" places** (`crates/cleat-sdk/README.md` about 293-297, `crates/cleat-java/README.md` about 266-268, the Rust doc comment and the Java javadoc named above): the README sentences are documentation: correct them (part 2 has merged: slice expiry is handled at that wake on a worker of this release, per the engine's check F; the Rust README's "and so is one for a run the worker holds in memory" is false for Rust: **read**, the worker holds Go, Python and C# runs only: correct it). The two code comments are COMMENTS: edit only the sentence that says "until the engine's frontier check (part 2 of cleat#4539) lands", **keep every other line of the comment**, change no code, and **if either file's doc comment is generated from another source, edit the source and say so, or leave it and name it under "Not done"** (READ the file header and `scripts/` for a generator before you edit; the Rust and Java headers I read say nothing about generation). Run the SDK's own formatter/check for each (`cargo fmt --check` and `cargo clippy` for the crate, or the Java build the repository uses: READ how its CI runs them) and say what you ran, with its Go/cargo/Java version.
9. **The old-worker line, where upgrade order is explained** (`docs/operations/upgrading.md`, "Worker binary upgrade (rolling restart)", about line 48): add the sentence, in plain words and **read** (the TypeScript plugin imports `cleat_wait_for_event_resumable`; the Rust SDK's `wait_for_event` calls it; READ `changelog.d/4539-a-rust-or-typescript-guest-built-with-this-sdk-needs-a-worker-of-this-release.md` and `crates/cleat-js-plugin/src/groups/plugins.rs`): **upgrade the workers before deploying workflows built with a Rust or TypeScript SDK of this release: a guest built with this SDK on an older worker fails to instantiate its module** (READ: say for Java whether that holds too, from the Java PR and `HostCalls.java`; if you cannot tell, say "unmeasured for Java"). A TypeScript or Rust workflow built BEFORE this release keeps the old behaviour on a worker of this release (**read**: the part-1 engine test names it; cite the test). Link the page's own pointer from `call-an-update.md` if its upgrade note needs one.

**The three limits (user docs, plain words, as limits, NOT promises; each with its status; put them where a reader of `WaitForEvent` finds them, in `call-an-update.md` and once at reference depth in `sdk-api.md`):**
- A workflow's **update handler that itself waits on a durable call** (a sleep, a promise): the TypeScript SDK resumes the interrupted `WaitForEvent` only **after that handler finishes**, so the wait can end after the deadline you passed (the timeout is still reported). **Unmeasured** (the PR says no test has a suspending handler).
- **Two `WaitForEvent` calls waiting at once** (TypeScript) take turns: the second ends when the first returns, so a second wait with an **earlier** deadline ends **late**. **Measured** for the turn-taking, by the TypeScript test assertion named in the PR (read the PR); **unmeasured** for the earlier-deadline case.
- **A handler that waits on a `WaitForEvent` that was started outside that handler, in the gap between two updates' handlers, deadlocks** (the handler waits for the wait, the wait waits for the handler's drain): **documented, not detected**; **unmeasured** (no test runs it). (The TypeScript changelog fragment states a related limit: "a wait started by code that is not inside an update handler, while that handler's update is still open, is not interrupted and the next update is handled when it returns": READ the TypeScript JSDoc and the fragment, state each limit exactly as the JSDoc does, with the JSDoc's status, and say in the PR how the JSDoc's list maps onto these three.)
If the Rust, Java or Go SDK has the same limit, **say so only if its PR or code says so** (read) and otherwise write that this section describes the TypeScript SDK.

**Not for this task:** `ABI.md`, `CHANGELOG.md`, `LANGUAGE_SUPPORT.md`, `tiers.yaml` (each half did its own); the other pages of the docs tree that do not state this behaviour; the application guide and the skill; any code change (the four comments excepted); a fix for the held-run limit (cleat#4750); a new test; the Python SDK (unchanged).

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
