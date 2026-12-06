cleat#4518 S6: the documentation slice — the storage host functions, their caps, retention, quota and rate as they SHIPPED, in the plugin docs, the SDK reference and each SDK's README

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/how-to/use-plugins.md`, `docs/explanation/plugin-system.md`, `docs/contributor/plugins/plugin-contract.md`, the SDK reference page under `docs/reference/` that names plugin wrappers, `python-sdk/README.md`, `crates/cleat-sdk/README.md`, `crates/cleat-java/README.md`, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4518 S2 (the tenant helper and the kvstore reads) AND cleat#4518 S3 (the kvstore dedup table and writes) AND cleat#4518 S4 (the eventstore read and append) AND cleat#4518 S5 (the other SDK wrappers and census) have merged: if that is not on your base, stop and say so: the task was started too early.** **This slice documents what the merged code DOES, not what the design proposed: read each function at your head and describe it.**

## The design, and what shipped

**`docs/design/workflow-callable-storage.md` (merged, cleat#4762; READ the owner's answers of 2026-12-04 in rows 5, 5a, 5b, 5c, 7, 7a, 7c, 8a, 11, 12, 13, 14, 14a and section 11's S6 row) and the merged slices' PRs (#4781 S2, #4791 S3, #4798 S4, and S5).** **Every NEWLY WRITTEN claim about behaviour in your PR body carries READ / MEASURED / UNMEASURED, and the same discipline applies to what you write INTO the docs: a statement a reader will rely on must be one the code at your head supports, and where a slice shipped less than the design proposed, the docs say what shipped and mark the rest as not implemented.**

**Known deltas to verify and state (READ at your head — this list is a START, not the whole audit):** S3 cut the kvstore quota and write rate (its PR's "Not done"), S4 built both for `append`; `kvstore` still has no quota or rate; S3's sweep is 30 days; S4's read page budget is 24 KiB under the 32 KiB cap; `kvstore` has no TTL; the HTTP routes are unchanged and have neither dedup nor quota; `eventstore` keeps its global `RetentionDays`. **If you find a delta this list misses, that is the most valuable thing in the PR — name it.**

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** (The umbrella issue closes when this slice merges.) **Estimate the total in the plan.** This is a docs slice: no test changes, no code.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to write, in this order (commit and PUSH after each item):**
1. **`docs/how-to/use-plugins.md` — the user-facing page.** A workflow can now keep small durable state: `kvstore.get|list|put|delete` and `eventstore.read|append`, with the Python/Rust/Java wrapper names. State per function: what it does, the tenant boundary, and the typed outcomes (`found`, `too_large`, `conflict`, `deleted`, `next`, `sequence`). State the limits a user will hit: **the 32 KiB encoded cap on a request and a response** (and that a value over it is unreadable from a workflow but still readable over HTTP — the product limit the design names), **255 UTF-8 bytes** for keys and stream ids, `list`/`read` pages of at most **100 entries**, and the **100,000 / 256 MiB per-tenant quota** where it exists. State the replay semantics: reads serve the recorded answer on replay; writes are recorded steps and are NOT re-issued by a replay; a write re-executed after a crash is deduplicated by a token derived from the step, and a `CallContext` with no `RunID` gets no dedup.
2. **`docs/explanation/plugin-system.md`** — one section on the storage plugins: tenant isolation per dialect (row 9/10), the dedup token and its 30-day retention, and the plaintext-versus-sealed contrast (row 14a): a plugin's stored values are plaintext even when a run's history is sealed, and no separate audit row is written.
3. **`docs/contributor/plugins/plugin-contract.md`** — the host-function contract additions: `Idempotent`/`SameValueOnReplay` per storage function, the token rule with its non-writing-outcome rollback, and one sentence saying a new storage function with a write must follow it.
4. **The SDK reference page and the three SDK READMEs**: the wrapper names and signatures per language (Python, Rust, Java; TypeScript and C# have only the generic call — say so), each with its one-line semantics, so a reader can find the call without reading the source.
5. **Run and report the doc guards:** `bash scripts/check-doc-consistency.sh`, the doc-comment guard, and any README link check the repo has; quote each output. Fix what they find in the files you own; if a guard wants a change outside your files, name it under "Deviations" rather than widening the slice.
6. **A changelog fragment.**

**What this slice does NOT do:** change code, tests, `ABI.md` (no import is added by S1-S5), `tiers.yaml`, the design document's decisions, or the HTTP/API reference pages beyond the wrapper names above. Say so under "Not done".

**Time.** The implementation phase has a hard limit of 150 minutes: **estimate in the plan and CUT in this order**: (4)'s READMEs; then (2) to a shorter section. **Never cut:** (1) — the user-facing page is the slice — or the guard runs.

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
