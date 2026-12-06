cleat#4696 part 2: the app-design guide and skill say what the 0.7.0 APIs that merged since part 1 now do, each claim with its status

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/how-to/design-an-application-on-cleat.md`, `skills/cleat-app-design/SKILL.md`, `skills/cleat-app-design/templates/README.md`, and (only if a finding needs it) `scripts/check-app-design-docs.py`. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4758 (the shared documents for cleat#4539, which rewrite the guide's exceptions list) AND cleat#4757 (the held-slots measurement, whose benchmark document the guide cites) has merged: if that is not on your base, stop and say so: the task was started too early.** Another task that edits the guide or the skill must not run beside this one: the guide's change-feed passage is also named by the change-feed `wait` task (cleat-4553-s4-wait-2): if that task has merged when you start, document its `wait` as the operations page says; **if it has not, the guide documents NOTHING about `wait` beyond the one sentence the reference page already carries** ("serves the read without `wait`; a consumer polls", READ at your head): do not describe, promise or schedule long-poll or server-sent events.

## Why this task exists

Part 1 (cleat#4715, merged 2026-12-02) wrote the guide, a thin skill over it, two starter templates and a check script. It said, in its own words, that the change feed "is a design, and not a feature of this release" and kept a stub. Since then: the change feed was built on PostgreSQL (slices 1a, 1b, 2, 3a, 3b: cleat#4697, #4703, #4716, #4739, #4748); a single promise can be long-polled (cleat#4751); an update to a finished run is refused with a stable code and the run's status (cleat#4729); an update during `WaitForEvent` is handled at its own wake in Go, Rust, Java and TypeScript (cleat#4737 to #4756; the shared documents are cleat#4758); a held run no longer occupies a concurrency slot (cleat#4702) and cleat#4757 measures that. The guide and the skill are wrong or stale on each. **The issue's own rule stands: every claim of a cost or a limit cites a test, a benchmark or an issue, and every test name or issue named exists.**

## What is NOT in this task (the owner's sequence)

The guide and skill are **not** re-evaluated here: the prior-auth re-run and the second design exercise are separate, run by a maintainer, and are a report, not a gate. **No new template** (Go and Python stay the only two: `tiers.yaml` lists those two as tier 1; whether to add Rust, Java, TypeScript or C# is the owner's question, not yours). **No invented upgrading pattern** (section 6 stays "not yet documented" unless a merged page now documents one: READ `docs/how-to/model-a-long-lived-entity.md` and `docs/explanation/workflow-versioning.md` at your head, and cite it if so). **Nothing from the design documents that are not features** (`docs/design/attested-actor.md`, `declared-services.md`, `tenant-policy-audit-and-retention.md`: proposals the maintainers have not answered): the guide may say they exist as proposals, never as behaviour.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4696` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4696": the Closing Reference Check reads it as closing the issue.) No `CHANGELOG.md`, no `ABI.md`.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**READ before you write** (each at your head; say in the PR what differs from this text): the guide and the skill in full; `docs/reference/change-feed.md` and `docs/operations/change-feed.md`; `docs/how-to/call-an-update.md` and `docs/how-to/find-a-run.md` (the guide links into them); the PR bodies of cleat#4716, #4739, #4748, #4751, #4729, #4702, #4757 and #4758 (they hold the statuses each claim was merged with: a claim that was READ there stays READ here unless you measure it); `docs/benchmarks/held-runs-and-concurrency.md` (cleat#4757's document, if it has merged: it must have); `scripts/check-app-design-docs.py`'s docstring.

**What to change, item by item (change only what is false, stale or missing; keep the page's voice and its rule/why/where shape; each cost keeps the test, benchmark or issue it comes from):**
1. **Section 2, "The change feed (not available in this release)"** becomes what is true: a PostgreSQL-only, **off-by-default** feed (`GET /api/workflows/changes`; MySQL, SQL Server and a sharded worker answer `501`: READ the reference page), what an application may rely on (the consumer rule on `change_seq`, a `410` and the resync, the retention default of 7 days **which the reference page itself calls a proposal not derived from a measurement**: keep that wording and its status), and what it does not give yet (`wait` and server-sent events: say which, from the reference page at your head). The anchor of this heading is linked from the skill and from the guide's own preamble: **change the links with it**, and let `scripts/check-app-design-docs.py` prove none is broken. Say who switches the feed on (a database administrator: READ the operations page), because an application author cannot.
2. **Section 2, lists:** keep the "#4647, open" statement only if it is still open at your head (READ the issue); say what the list endpoint's order options are today from `docs/how-to/find-a-run.md`, not from memory.
3. **Section 3, "Waiting for an update's result":** add the single-promise long-poll (`GET /api/workflows/:id/promises/:promiseId?wait=`, cleat#4751): READ its PR body for what was measured and what its cap and grace guesses are (UNMEASURED there: say so here).
4. **Section 4, time (the exceptions list):** after cleat#4758 merged, exception 2 says what is true for `WaitForEvent`; **read it and make the rest of the section agree**, with its statuses; do **not** rewrite what cleat#4758 wrote. The paragraph "A held wait no longer takes a concurrency slot" cites cleat#4684's issue figures (one run per scenario, a worker built from develop); **replace its UNMEASURED line** ("whether the model page's own loop of 30 s to 300 s slices is held at the default flags is UNMEASURED") **with what cleat#4757's benchmark document measured, in its own words and with its conditions, or keep UNMEASURED and say why** (READ the document before you choose).
5. **Section 5, failure:** add the stable refusal codes for an update to a finished run (cleat#4729; READ its PR for the code names and the test names), in one short rule: a caller can tell "the run is done" from "the update was refused".
6. **Section 7, anti-patterns:** add a row only for a measured cost with a source you READ (the held-run limit if cleat#4757's document gives one; the held `WaitForEvent` late-update limit: cleat#4749 and #4750); **no row without a source**. Remove or reword a row that a merged change made false (READ each: the list-after-start and the plain-text-result rows are the ones to check).
7. **The skill (`SKILL.md`):** the same changes as rules, patterns, anti-patterns and checklist lines, **each linking into the guide, none holding a fact the guide does not** (the skill's own rule); the "do not design around the change feed" rule and its checklist line change with item 1; the **cleat version:** line stays the one rule (d) accepts (READ how the script reads `python-sdk/pyproject.toml`); `templates/README.md` only if a sentence in it is false after item 1-6.
8. **The check:** run `python3 scripts/check-app-design-docs.py`, `--self-test` and `--mutation-test` (they use the standard library only, Python 3.9+; say the version) and `scripts/check-doc-consistency.sh`. **If a finding shows the script rejects something true or accepts something false, change the script only then, add a self-test fixture for it, and show the mutation test red-then-green**; otherwise leave the script untouched and say so.

**Tests:** this task adds no code, so the evidence is the check script's three modes and a **mutation of the docs**: for two claims you changed, change the cited test or file name to one that does not exist and show the check fails (rule c or b), then restore. **A document claim a script cannot check** (a figure, a status) is judged by review: the PR body lists every figure you wrote with its source.

**Not for this task:** any code, SDK, ABI or workflow change; `docs/how-to/call-an-update.md` and the other pages the guide links into (the shared-docs task owns those); the change-feed pages themselves (another task owns them); new templates; the re-run exercise.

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
