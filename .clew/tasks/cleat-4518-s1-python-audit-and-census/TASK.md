cleat#4518 S1: the Python `audit_record_event` wrapper and the Python plugin-wrapper census, against a shrink-only baseline

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/cleat_sdk/plugins.py`, the census test `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` and the new `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` file beside it (the Rust and Java SDK files are READ by the existing forward check, never edited). It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4518's design (`docs/design/workflow-callable-storage.md`, merged as cleat#4762) has merged: if `docs/design/workflow-callable-storage.md` is not on your base, stop and say so: the task was started too early.** **It must also not run beside the attested-actor Python accessor (cleat#4514 slice S2, which edits a different method of the same `python-sdk/cleat_sdk/plugins.py`): that task is not dispatched; if you find it open, stop and say so.**

## The issue and the design

**cleat#4518.** The specification is `docs/design/workflow-callable-storage.md` (merged as cleat#4762; a Proposal whose row statuses are its own): READ section 9 (9.2 to 9.5, the census and its tests), section 11's **S1 row**, and rows 1, 15, 16 and 18 of section 1. **The owner answered the question table on 2026-12-04 (binding; posted on the issue):** every recommendation accepted with these (owner) rows — row 5 a 32 KiB encoded cap, row 5a-5c pages of at most 100 items and a byte budget below the cap, keys/stream ids <= 255 UTF-8 bytes refused before any statement, row 8a dedup rows kept 30 days, row 11 a per-tenant quota of 100,000 keys and 256 MiB, row 12 no `kvstore` TTL in v1, row 13 50 writes/s per tenant, row 14a no sealing of stored values in v1. **The slice order is row 18's, owner-accepted in full: S1 is the Python `audit_record_event` plus the PYTHON census; the other SDKs' wrappers and censuses are S5 and are NOT in this slice (list them under "Not done").** None of this slice's behaviour depends on the storage functions; it must not register, add or call any `kvstore`/`eventstore` function.

## What exists today (READ at `develop` `11db2922`; confirm each place at your head and say in the PR what differs)

- `python-sdk/cleat_sdk/plugins.py` (1066 lines): the `Plugins` class (about :335) wraps a `HostCalls` instance; `_call(host, plugin, function, inp, result_type)` (about :356) is the one call path, and every wrapper is a typed method that names the plugin and function as LITERAL STRINGS (`blobstore_put` calls `self._call(self._h, "blobstore", "put", ...)`; about :403-1060, 13 such calls). **There is no audit wrapper** (`grep -n 'record_event' python-sdk/cleat_sdk/plugins.py` prints nothing).
- `plugins/auditlog`: the plugin's registered name is **`"audit-log"`** (`plugins/auditlog/plugin.go` about :20), NOT "auditlog"; it registers ONE function, `record_event`, through `plugin.RegisterTyped` (`plugins/auditlog/host_functions.go` about :76). Its input is `RecordEventInput{EventType, Details, EventID}` (about :85) and its output is `RecordEventOutput{Recorded bool}` (about :96). **READ the input's doc comment for the exact JSON names and which are optional.** `record_event` needs a database and a tenant context at call time; the wrapper changes neither.
- `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` (146 lines, cleat#3789): builds the registry the worker itself builds (`plugin.Discover` + each plugin's `RegisterHostFunctions` into a recording registry), then reads two SDK files with a regexp that extracts the **call arguments** `("plugin", "function")` (`pluginWrapperSources`, Python `minCalls` 13 at about :91, Java 12 at about :95), has a known-positive control (`registered["webhook-ingest"]["await_webhook"]` must be true), an extractor floor (`minCalls`), and ONE grant `notLinkedOnPurpose` (`pgvector`, with its reason). **It checks only the forward direction** (a wrapper names something the worker registers); it does not ask whether a registered pair HAS a wrapper, and it does not read Rust.
- The Rust SDK (`crates/cleat-sdk/src/plugins.rs`) and Java SDK (`crates/cleat-java/src/main/java/cleat/Plugins.java`) call the host the same way (the Java one is already in the existing test's forward check). **Both are S5's census, not this slice's: do not add them; the check you build must only be shaped so S5 can.**
- The model for a shrink-only list is `scripts/plan-references-baseline.txt` (a list, no `--update` flag, and the test fails when a listed entry starts resolving). `scripts/sdk-host-call-coverage-baseline.json` is the COUNTEREXAMPLE (counts per SDK, not a list): do not follow it.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4518" or any negated closing reference; a maintainer closes it.) **Estimate the total in the plan.** This slice is small (one Python method + one Go test extension + baseline files): **if your plan estimates more than 150 minutes, cut in this order: the wrapper's wrong-name test, the baseline-size note in the body, then the optional result round-trip test — never the inverse-direction check or its falsification.**

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (READ each place at your head first; commit and PUSH after each item; falsify each new test as item 4 says):**

1. **The Python wrapper.** `Plugins.audit_record_event(self, event_type: str, details: dict, event_id: str | None = None) -> AuditRecordEventResult` in `python-sdk/cleat_sdk/plugins.py`, calling `self._call(self._h, "audit-log", "record_event", {"event_type": event_type, "details": details, ...}, AuditRecordEventResult)`. **The plugin name is `"audit-log"`, with the hyphen: the registry says so and a wrapper that says "auditlog" is exactly the cleat#3789 defect.** Add the result dataclass beside the other `*Result` classes, following the file's conventions (a dataclass with every field documented, as `BlobPutResult` is). Pass `event_id` only when it is not None (READ how the other optional fields are passed). Do NOT change `record_event`'s input (no `actor`: that is cleat#4514's decision) and do not touch `plugins/auditlog/`.
2. **The census, both directions, per SDK.**
   - Keep the existing test's forward checks, known-positive control, extractor floors and the `pgvector` grant unchanged.
   - Add the **inverse direction**: for each SDK source, the set of registered `(plugin, function)` pairs that no wrapper call names is compared with that SDK's baseline file: **a missing pair that is not listed is a failure**, and **a listed pair that a wrapper now names is a failure** (the line must be deleted: the baseline shrinks, it never grows). **The pairs are read from the call arguments, as the #3789 extractor already does, NOT from the method name** — record in the PR that this differs from the design's "by the method name" wording (section 9.3) and why (the call argument IS the mapping; a method name is a second, unstated convention).
   - **The baseline file** (beside the test, `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt`): one `plugin/function` per line, `#` comments allowed, sorted, no update flag. Generate it ONCE by running the census and recording today's Python gaps, then commit it — the test is green on your head, and **the PR says how many pairs it holds and names the audit pair's line you deleted**.
   - **Shape the check per SDK, not hard-wired to Python**: the sources table and the baseline lookup must take an SDK name, so the S5 slice adds Rust and Java with their own sources and baselines and no redesign. **Do NOT add Rust or Java now** (design row 18: they are S5).
   - **Go is NOT in this slice** either: the design's Go census (only `RegisterTyped` against `CLIENTS`) is later work; say so in the PR's "Not done", together with "Rust and Java censuses: S5".
3. **Remove `audit-log/record_event` from the Python baseline** now that the wrapper exists (the stale-entry check is what proves it had to go).
4. **The tests of the census itself (write them, then FALSIFY each):**
   - **Known-positive:** in a test fixture (a fake registry, not a real plugin), register a scratch `(plugin, function)` pair the wrappers do not name; the census names it in its failure list.
   - **Mutant — a missing wrapper:** delete one wrapper method whose pair is NOT in the baseline; the census goes red naming that pair; restore.
   - **Stale entry:** add a temporary line for a pair that HAS a wrapper; the census fails asking for the line's deletion. **Mutant: remove the stale-entry check; a scratch grant that covers nothing is no longer reported, so the test asking for it goes red** — say which test and why.
   - Run them with `go test ./cmd/cleat-worker -run 'TestEveryPluginWrapper'` with a short `-timeout`; quote the result line.
5. **The Python SDK's own tests** (`python-sdk/tests/`, its Makefile target): the wrapper's call shape (a fake host that records `plugin_call`), the optional `event_id`, and a result round trip. Run them and quote the summary line.

**Hostile/robustness discipline:** a wrapper that passes the wrong plugin name or a non-object `details` must fail where the existing wrappers fail (a `RuntimeError` from `_call`); test the wrong-name path in Python, since the registry check is about presence, not shape. **A test that asserts only an error message proves nothing about the call: assert the recorded `plugin_call` arguments.**

**Refs for the PR body:** `Refs #4518`; the design doc and the owner's comment are the authority; the PR body's "Deviations" section must name (a) the call-argument read instead of the design's method-name wording, and (b) any baseline size that surprises you.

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
