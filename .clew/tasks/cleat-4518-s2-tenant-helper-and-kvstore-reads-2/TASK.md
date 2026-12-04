cleat#4518 S2 (second attempt after a plan-review impasse): the tenant helper and the `kvstore` reads (`get`, `list`), with the four plan-review corrections as requirements

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/kvstore/host_functions.go` (new), `plugins/kvstore/plugin.go` (the registration only), new tests in `plugins/kvstore/`, `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (two lines, see item 7), `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat#4518 S1 (the Python audit wrapper and the census) has merged: the census test and its baseline are not on your base, stop and say so: the task was started too early.** **It must not run beside another task that edits `plugins/kvstore/`; none is in flight today.**

## The design and the owner's answers

**`docs/design/workflow-callable-storage.md` (merged; READ section 3 "The call", section 6 "Tenant", section 11's S2 row, and rows 2, 4, 5, 5a, 5b, 5c, 6, 9 and 10 of section 1 IN FULL).** **The owner answered the table on 2026-12-04 (binding):** row 5 a **32 KiB** cap on the ENCODED response (after `json.Marshal`); 5a an over-cap `get` returns `found: true, too_large: true, size: N, version: V` with NO value (never a truncated prefix); 5b `list` pages at most **100 items AND a byte budget below the cap**, whichever comes first, with a `next` cursor, and an entry whose own encoded size exceeds the budget comes back `too_large` + `size`; 5c keys at most **255 UTF-8 bytes**, refused before any statement; row 9 one private tenant helper per storage plugin, no new public `plugin` API; row 10 one cross-tenant known-positive per dialect; rows 2/4/6 as recommended (typed response fields; `Idempotent: true, SameValueOnReplay: false`).

## The plan-review impasse that preceded this task — the four corrections are REQUIREMENTS

**A first attempt, `cleat-4518-s2-tenant-helper-and-kvstore-reads`, reached a plan-review impasse (one reviewer ended BLOCKER, the other ended no-BLOCKER with the same gaps). This text re-dispatches the same slice with the corrections made binding. The plan says where each is implemented and the tests cover each; do not weaken any to fit a time cut.**

1. **The `list` cursor's length is measured EXACTLY — `len(nextCursor) + 11` (the envelope) — never a reserve constant derived from a key-length premise.** The premise "a stored key is ≤255 bytes" is FALSE and the plan must not rely on it: the 255-byte bound is THIS function's refusal for a key it is given (row 5c), not a property of rows already stored — the HTTP `PUT` path stores keys with no length check (`plugins/kvstore/routes.go` about :95) and PostgreSQL's `key` column is `TEXT`, unbounded (`plugins/kvstore/migrations.go` about :14). Derive the page's byte budget from the ACTUAL cursor and the actual entries. **Test:** a long stored key (e.g. ~290 control characters, and a ~1.7 KB plain key) does not push an encoded page over the 32 KiB cap; with a reserve constant it would (mutant: restore the constant: red).
2. **The first-entry admission case is decided and stated.** A single long-key entry can exceed the page's byte budget (and, uncut, the encoded response) — decide the behaviour with the owner's row 5b reading: **"an entry whose own encoded size exceeds the budget is returned as an entry with `too_large` + `size`"** — and state it in the plan, with the test for the long first entry (it must not silently overflow the page or the cap, and the caller sees `too_large` + `size`).
3. **Cut 3 keeps the encoded-page test and its mutant.** If the plan takes the time cut, the test that proves the page stops on the ENCODED size (`TestKvstoreListStopsOnTheEncodedPage` by its plan name) and its mutant stay in the PR; if they are genuinely cut, the PR body carries them as a NAMED finding (the review gate's rule 6) and the plan says so. The only bound on a `list` response cannot go untested.
4. **Correct the premise sentence.** Remove/replace every sentence that treats 255 bytes as a property of stored keys (the plan's §11 and D2 both did); the plan's own statement of the HTTP PUT path and the PG `key TEXT` column is the truth to keep. The time table's arithmetic (155 vs ~170) is corrected too.

## What exists today (READ at your head; say in the PR what differs)

- `plugins/kvstore/`: `plugin.go` (Name `kvstore`, Version `0.1.0`), `queries.go` (the store), `migrations.go` (Version 1 creates `kv_store (tenant_id UUID, key TEXT, value JSONB, version INTEGER, created_at, updated_at, PRIMARY KEY (tenant_id, key))` on the three dialects; MySQL's key is `VARCHAR(255)`; Version 3 adds a MySQL `JSON_VALID` check), `routes.go` (the HTTP API). **There is NO `host_functions.go`**: `ls plugins/kvstore/` and `grep -rn 'RegisterHostFunctions' plugins/kvstore/` are the check.
- The registration and refusal precedent: `plugins/auditlog/host_functions.go` registers ONE function through `plugin.RegisterTyped(scope, plugin.FuncOptions{Name: "record_event"}, p.recordEvent)` and refuses a missing or unparseable tenant inline with `record_event: no tenant context` and `record_event: tenant %q is not a UUID` (about :155-166). **READ it before writing yours** — this slice moves that refusal into the storage plugin's private helper (row 9) and must keep the words.
- The census S1 added: `cmd/cleat-worker/a_python_plugin_wrapper_names_a_plugin_and_function_the_worker_registers_test.go` plus `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` (a shrink-only list, one `plugin/function` per line).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4518` on a line of its own, whose body says "Closes nothing."** (The umbrella issue closes when the series' docs slice lands.) **Estimate the total in the plan.** This slice is two reads: over 150 minutes, stop at plan review and say what you would cut — never the tenant helper or the cross-tenant known-positive.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to build, in this order (commit and PUSH after each item):**
1. **The tenant helper (row 9).** One private helper in `plugins/kvstore/` that reads `CallContext.TenantID`, parses it as a UUID and returns an error naming the plugin — messages in the auditlog's shape — BEFORE any statement, on every dialect. No new public `plugin` API.
2. **`get`.** `RegisterTyped` `FuncOptions{Name: "get"}`, `Idempotent: true, SameValueOnReplay: false`. Input: the key. Refuse a key over 255 UTF-8 bytes before any statement (5c). Read through the store's existing query path. Response: `found: false` for a missing key; else `found: true` with `value` (the JSON value, not its text), `version`, and size facts; **when the ENCODED response would exceed the 32 KiB cap (5), return `found:true, too_large:true, size, version` and NO value** (5a) — measured after marshalling, never with a truncated value.
3. **`list`.** Input: a prefix (and a cursor, opaque to the caller, for continuation). `Idempotent: true, SameValueOnReplay: false`. Entries carry key, version and size, **never values** (row 2); the page stops at 100 items or when the next entry would cross the byte budget below the cap (5b), whichever comes first, and returns `next`; an entry whose own encoded size exceeds the budget is returned as an entry with `too_large` + `size` rather than dropped silently or overflowing the page.
4. **The typed distinctions (row 4):** missing (`found: false`), oversize (`too_large: true` with `size`), and a page boundary are RESPONSE FIELDS; a missing/unparseable tenant, a refused key and any store error are ERRORS. Tests pin each.
5. **Dialects and isolation (rows 9, 10).** PostgreSQL locally (ONE container, ephemeral port, `docker rm -f -v`, the PR says what you created and that it is gone); MySQL and SQL Server through the PR's CI (DSN-gated). **One cross-tenant known-positive per dialect:** a row of ANOTHER tenant is never read (get and list), with the mutation path unchanged (S2 writes nothing). **Before pushing any dialect-gated test run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (the rule that recurs); run `scripts/check-skips.sh` and the pinned lint before the first push.
6. **What this slice does NOT add:** `put`, `delete`, the dedup table or any migration (S3), `eventstore` (S4), SDK wrappers (S5), docs beyond the changelog and whatever the plugin's own README needs (S6). Say so under "Not done".
7. **THE CENSUS COUPLING.** Registering `get` and `list` makes two registered pairs with no Python wrapper, so the S1 census fails unless the baseline lists them: **add `kvstore/get` and `kvstore/list` to `cmd/cleat-worker/plugin_wrapper_census_baseline_python.txt` in the same commit** (S5 deletes these lines when the wrappers land) and quote `go test ./cmd/cleat-worker -run 'TestEveryPluginWrapper'` going green. A pair you register and forget to baseline is a red tree — the test names it.
8. **A changelog fragment**; the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green.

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
