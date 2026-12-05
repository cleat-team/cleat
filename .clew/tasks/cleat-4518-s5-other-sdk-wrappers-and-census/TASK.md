cleat#4518 S5: the storage host functions' typed wrappers in the Python, Rust and Java SDKs, and the wrapper census extended to Rust and Java with shrink-only baselines

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/cleat_sdk/plugins.py` (the six new storage wrappers), `crates/cleat-sdk/src/plugins.rs` (seven), `crates/cleat-java/src/main/java/cleat/Plugins.java` (seven), `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` (the census is EXTENDED here, so unlike S2-S4 you DO edit it), `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (deletions only), two new `cmd/cleat-worker/plugin_wrapper_census_baseline_rust.txt` / `_java.txt`, each SDK's own test file, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4518 S2 (the tenant helper and the kvstore reads) AND cleat#4518 S3 (the kvstore dedup table and writes) AND cleat#4518 S4 (the eventstore read and append) have merged: if that is not on your base, stop and say so: the task was started too early.** **All six pairs must already be REGISTERED and merged — the census compares against the worker's registration table, so a pair this slice wraps but the worker does not register is a red tree.**

## The design

**`docs/design/workflow-callable-storage.md` (merged, cleat#4762; READ row 15, row 16 and section 11's S5 row IN FULL, plus section 9 on what a wrapper is for).** Row 15 is binding: the census runs in the **existing cleat#3789 Go test** (not a new script), **fails on a registered `(plugin, function)` with no wrapper unless the pair is in a shrink-only baseline, and fails when a listed pair gains a wrapper**; Python, Rust and Java get typed wrappers; **TypeScript and C# have only a generic call and get no census until they have typed wrappers**; generation for the hand-written SDKs is priced and deferred, so these wrappers are hand-written. Row 16: `audit-log/record_event` keeps its present input.

## What exists today (READ at your head; say in the PR what differs)

- `python-sdk/cleat_sdk/plugins.py`: a `Plugins` class with one `_call` helper and typed methods (`blobstore_put`, `pgvector_search`, `audit_record_event` from S1, …). The Python wrappers for the six storage pairs DO NOT exist yet — the pipeline baselines list them (`plugin_wrapper_census_baseline_python.txt` carries `kvstore/get|list|put|delete` and (from S4's merge) `eventstore/read|append`), so **adding the wrappers and DELETING those six lines is one commit**; the census test prints "delete this line" for each pair that gains a wrapper, and its file header says there is deliberately no `--update` flag.
- `crates/cleat-sdk/src/plugins.rs`: `Plugins<'a>` over `HostCalls` with typed `Result` structs (`BlobPutResult`, `LlmChatResult`, …) and methods that call the host and decode JSON.
- `crates/cleat-java/src/main/java/cleat/Plugins.java`: nested result classes with `fromJson(String)`, one method per host function.
- `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go`: the census. READ it and the worker's registration table it reads; today it extracts **Python** wrapper names only. **Your extension is the slice's risk** — read the test's own comments about how it extracts names and what its "both directions" contract is.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** **Estimate the total in the plan.** Wrappers first, census second: a baseline written before the wrappers exist would absorb the very gap the census exists to catch.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (commit and PUSH after each item):**
1. **The Python wrappers (six).** `kvstore_get`, `kvstore_list`, `kvstore_put`, `kvstore_delete`, `eventstore_read`, `eventstore_append`, each `Idempotent` policies stated in its docstring exactly as the host function registers them (reads `Idempotent: true, SameValueOnReplay: false`; `put`, `delete` and `append` NOT idempotent, with the one-sentence reason the design gives), inputs and outputs typed to the registered request/response fields (32 KiB cap, `too_large`, `found`, `conflict`, `deleted`, `next`, `sequence` — READ the host functions' input/output structs). **In the same commit delete the six lines from `plugin_wrapper_census_baseline_python.txt`** and quote the census going green with them gone.
2. **The Rust wrappers (seven: the six plus `auditlog_record_event`).** Same names-and-fields discipline in `plugins.rs`'s existing style (typed result structs, the host call, JSON decode). If `audit-log/record_event` already has a wrapper, say so and skip it; if it does not, add it — S1 added the Python one and the census is per-SDK.
3. **The Java wrappers (seven).** Same, in `Plugins.java`'s existing style (nested result classes with `fromJson`).
4. **The census extension — both directions, per SDK.** Extend the cleat#3789 test to extract Rust and Java wrapper names the way it extracts Python's (a source scan with the same "a named function must exist in the wrapper source" discipline; **if the extractor cannot see a wrapper, that is a finding, not a reason to loosen the test**). Add `plugin_wrapper_census_baseline_rust.txt` and `plugin_wrapper_census_baseline_java.txt` — shrink-only, one `plugin/function` per line, sorted, each line a pair this slice does not wrap — and make each new SDK's check fail on **any** registered pair that is neither wrapped nor listed, and on a listed pair that gains a wrapper. **A baseline that lists nothing must be a real result, not an empty file nobody read:** quote the check's output for each new SDK in the PR body.
5. **Known-positive (the census is a checker, so it gets one).** For each new SDK: a temporary edit that renames one wrapper's function (or deletes its method) must make the census fail naming that pair; revert it and show the green run. This is the same rule the repo applies to every guard, and it is the only evidence the Rust/Java extractors see anything at all.
6. **Each SDK's own tests**: one round-trip per wrapper against a fake host in Python and Rust where such fakes exist, and Java's existing test style; state what is UNMEASURED (no real workflow calls these yet — S6's docs and the next release do).
7. **What this does NOT do:** TypeScript and C# (no typed layer — row 15), code generation (deferred), any host-function or engine change, `ABI.md` (no import is added), the docs slice (S6). Say so under "Not done".
8. **A changelog fragment**; the PR body says which SDK tests ran, with commands and summary lines.

**Time.** The implementation phase has a hard limit of 180 minutes: **estimate in the plan and CUT in this order**: (6)'s round-trip tests; then (2) and (3) to half the pairs each with the rest named UNMEASURED. **Never cut:** the Python wrappers and the six baseline deletions, the census extension, or the known-positives per SDK — those are what "S5" means.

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
