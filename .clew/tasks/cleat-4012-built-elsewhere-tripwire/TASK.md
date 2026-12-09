cleat#4012: `build-documented-examples.sh`'s "BUILT ELSEWHERE" skip gets a tripwire for when the other place stops building the example

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/build-documented-examples.sh` (the `KNOWN_BROKEN` skip mechanism, its per-entry text and the summary it prints) and its tests or self-test if one exists; one `changelog.d/` fragment only if the repo's rules count a script change (say which). It must not run beside another task or pull request changing that script: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4012. **READ, verified at `develop`:** the script's `KNOWN_BROKEN` list carries entries such as *"BUILT ELSEWHERE, NOT BROKEN: the command works, and `typescript-tier2.yml` runs it via `examples/ts-workflow/workflow.test.ts` on every PR that touches the example"* and the rust-workflow entry naming `TestRustExampleEntryPointResolutionLive`. A skip that asserts "the other place builds it" is a **claim with no tripwire**: if that workflow or test is deleted, disabled, or silently stops building, this script keeps reporting the same green.

**READ at your head, and quote what you find:** the skip mechanism and `KNOWN_BROKEN`'s format; what the summary line counts (`examined/built/failed/skipped`); whether any test or CI step pins the other-place commands (the workflow files and test names the entries cite); and what this job can actually verify (it installs only Go/Python/Java, by design).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4012` on a line of its own, whose body says "Closes nothing."**

1. **Give each "BUILT ELSEWHERE" entry a checkable claim and a tripwire.** Decide the honest mechanism (for example: the entry names the workflow file/step or test function, and the script verifies that it exists and is able to run — a file/test presence check it can do without the other toolchain; or a per-entry precondition command). **If a real build cannot be verified from this job, the skip line must say it is unverified** rather than repeating "NOT BROKEN" as an assertion.
2. **The tripwire fires:** when the named other place is missing, disabled or renamed (a test with a synthetic tree demonstrates it), the script must exit non-zero or print an explicit failure naming the entry — not silently skip.
3. **The summary stays honest:** `skipped` distinguishes verified-elsewhere from unverified, and the final line says which.
4. **Tests/self-test:** the removal/rename case fires the tripwire; the intact case skips as today; existing cases unchanged.
5. **One `changelog.d/` fragment** only if the rules count a script change; say which.

**Not for this task:** adding Node/Javy/rust toolchains to this job, changing the examples, editing the workflows it cites.

## Acceptance

- Every "BUILT ELSEWHERE" entry has a checkable claim and a named tripwire; a missing/renamed other place fails loudly with the entry named; the summary distinguishes verified from unverified; the self-test cases are named with their output; every claim is READ / MEASURED / UNMEASURED.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
