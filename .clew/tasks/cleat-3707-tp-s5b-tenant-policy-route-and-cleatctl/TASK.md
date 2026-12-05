cleat#4543 / #3707 slice S5 (part B): a tenant sets its own read-logging level and retention windows through a tenant-key route, within the operator's bounds, and `cleatctl` writes the bounds

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/app.go` (the route registration lines only, about 45-52), a new `cmd/cleat-worker/api_tenant_policy.go` and its test, a new file in `cmd/cleatctl/` for the bounds writer, `cmd/cleatctl/main.go` (the one `case` beside `set-tenant-setting`, about line 190) and `cmd/cleatctl/ported.go` (one map entry, about line 159), the page that documents `/api/keys` (`docs/operations/admin-api.md`) and, if you add one, a new page under `docs/operations/` with its `docs/index.md` link, the OpenAPI document and client-check files the route needs (READ `cmd/cleat-worker/openapi_test.go` and `openapi_client_check_document_test.go`), `scripts/skip-ledger.d/` fragments and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after cleat-3707-tp-s5a-tenant-policy-storage (S5 part A) has merged: if that is not on your base, stop and say so: the task was started too early.**

## Why this task exists

`docs/design/tenant-policy-audit-and-retention.md` (merged as cleat#4736; **read it IN FULL first: its section 1 question table, sections 4 to 9, and its own list of what is UNMEASURED in section 10**) is the design; this is the second half of its slice **S5**. Part A (merged) stores a tenant's values (`audit_read_logging`, the three retention windows with a "keep forever" representation) and the operator's database-wide bounds on three dialects and the sharded store, behind a `TenantPolicyReader`/`TenantPolicyWriter` pair and a bounds reader and writer. **No tenant key can write a tenant setting today and no `cleatctl` command writes the bounds** (the design's section 2.2: the only writer of a tenant setting is `cleatctl set-tenant-setting`, which goes straight to the database). This task adds both, so a tenant sets its value "within the bounds" and the operator sets the bounds. **After this PR the values are still read by nothing** (S4 reads the level, S6 the windows): the documents say so plainly.

**The maintainer's answers to the design's questions (2026-12-03; binding; where this task and the design disagree on a row the answer below wins, and the PR says where):** rows 1 to 8 as the design recommends (one table with a `stream` column; per-filter default stream; `/audit/verify` walks both chains; `/audit/export` one chain per call; the cursor carries its stream; old `workflow:record_event` rows stay in the access chain; `run_id` column filled from `cc.RunID`); rows 12 to 17 as written (read-logging level is `all` or `writes_only`, **the default is `all`**, the operator floor is seeded `writes_only`, an operator's request is always recorded); rows 20, 23 and 24 as written (retention model: floor and ceiling for three windows, a non-zero retention flag is the default ceiling); **retention is PER TENANT ONLY in 0.7.0: rows 21 and 22 (per definition) are deferred, so build nothing per definition**; row 28: a per-(tenant, arm) cutoff record, **not tamper-evident, and the documents say so plainly**; row 9: the domain stream's own retention is the plugin-wide `domain_retention_days`, **default 90 days**.

**Row 8 is SHARED with the attested-actor design and is NOT built here:** there is no `actor` column on any audit table until the attested-actor slice S2 (cleat#4514) has merged, `user_id` keeps `cc.WorkflowID`, and #4550's plaintext `details` is not copied, moved or re-hashed by this task (the stream is not part of what is encrypted, and `metadata` is hashed exactly as today). If a step seems to need an `actor`, stop and say so under "Not done".

## Background (READ at `develop`; part A must be merged on your base; confirm each place and say in the PR what differs)

- **The tenant-plane route to copy:** `cmd/cleat-worker/api_keys.go` (`keyCaller` about lines 78-94: a store nil is 501, **authentication off is 403** because with `--require-auth=false` the tenant in the context is not proved by anything, no tenant in the context is 401; `handleKeys` 96-106: method switch, `Allow` header) and its registration in `app.go` (about 48-49, with the comment "Tenant plane: an operator credential cannot reach these"). READ which key scope `POST /api/keys` requires and use **the same one** for `PUT`, and the lowest scope that mints nothing for `GET` (say which and why).
- **The operator-plane routes** use `api.adminAPIOnly(...)` (`app.go` about 45-47): this route is NOT one of them; the bounds are written by `cleatctl` with the database credential, as `set-tenant-setting` is (`cmd/cleatctl/settenantsetting.go`).
- `cmd/cleatctl/main.go` (about line 190: `case "set-tenant-setting"`), `ported.go` (a map from subcommand to the dialects it was exercised on, about 150-170: **a new command lists only the dialects you ran or CI runs**: READ the comment above the map), `args.go` (the shared argument parsing; its header says `drop-tenant` and `set-tenant-setting` hand-roll theirs: use the shared one).
- **The design's rules for the write (its sections 5.2 and 6.2, rows 15, 20, 23):** the effective read-logging level is the more logging of the floor and the tenant's value (`all` above `writes_only`); **a tenant write below the floor is REFUSED, not clamped**, so the tenant learns its setting did not take; a retention value outside a written floor/ceiling is refused; **0 / "keep forever" is refused at write time only against a written ceiling** and is otherwise accepted (capped at sweep time by a non-zero flag, row 23: the route does not see the flags, and must not pretend to). The bounds are seeded: floor `writes_only`, no retention bounds.
- The route is **recorded by the audit middleware like any write**: nothing to add.

**The dialect rule.** The audit tables exist on PostgreSQL, MySQL and SQL Server (READ `plugins/auditlog/migrations.go`: each version has `Up`, `UpMySQL` and `UpMSSQL`), so every change is made and tested on all three. **Locally you run PostgreSQL only (one container); the MySQL and SQL Server tests are run by the pull request's CI jobs: the PR body says which dialects you ran and that the other two are UNMEASURED by you until CI is green and you have read its result.** **Before pushing any test over `registeredBackends` or a single dialect: run it once per dialect with ONLY that dialect's DSN set, read the skip names, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit** (CLAUDE.md rule 1; this has recurred six times). Run `scripts/check-skips.sh` and the pinned lint before the first push.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4543` and `Refs #3707` on lines of their own, whose body says "Closes nothing."** (Never write "does not close #4543" or "#3707".) **Container: ONE PostgreSQL; MySQL and SQL Server are CI's.**

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**Write each test, then falsify it: apply the stated mutant to your working tree, run only that test with a short `-timeout`, watch it go red, read WHY (a red for an unrelated reason proves nothing), and restore.** The PR body has the mutant table with the red test names.

**What to build, in this order (commit and PUSH after each item):**
1. **The tenant route** (proposed path `/api/tenant/policy`; say the one you chose and why it matches the existing naming): `GET` returns the tenant's stored values and **the operator's bounds read-only** (so a tenant can see what is allowed), and says plainly in the body or the schema that **the values have no effect yet** until the readers ship (the field's description, not prose in a document alone); `PUT` writes the values with the part A writer and its revision (decide in the plan how the caller presents the revision: an `ETag`/`If-Match` pair or a field; **a stale write is a 409**, not a silent merge), with absent keys keeping their value and an explicit `null` clearing it (say which you chose). It accepts **no bounds field** (a body that carries one is a 400). Refusals are 400 with a message that names the bound that refused it and its value (below the floor, above the ceiling, "forever" against a written ceiling, an unknown level). **The route refuses when authentication is off (403) and is unreachable with an operator credential**, exactly as `/api/keys`. Tests: (a) *a tenant reads and writes its own policy and never another's* (**cross-tenant known-positive**: B's key sees B's values and not A's, and the same read as A shows A's, so the refusal is not a broken fixture); (b) *an operator credential cannot reach it* (**mutant: register it through `adminAPIOnly` or accept the operator: red**); (c) *authentication off is 403* (**mutant: drop the check: red**); (d) *a level below the floor is refused and the stored value is unchanged* (**mutant: clamp silently: red**; raise the floor to `all` through the bounds writer first); (e) *retention inside the bounds is accepted, outside is refused, and "forever" is refused only when a ceiling is written* (**mutant: ignore the ceiling: red**); (f) *a stale revision is a 409* (**mutant: drop the revision check: red**); (g) *a PUT carrying a bounds field is a 400* (**mutant: accept it: red**).
2. **`cleatctl` writes the bounds** (proposed `set-policy-bounds`; `--show` prints the row; flags `--audit-read-floor all|writes_only` and a floor and a ceiling for each of the three arms; a flag for each field to clear it): it **refuses** a floor above its ceiling, a non-positive bound, and an unknown level, with exit status 2 and a message; it writes the singleton row part A made; it **never lowers a tenant's stored value** (raising the floor above a tenant's value takes effect through the combine, the design's section 5.2: say so in the usage text); it prints, for a changed bound, that **no worker reads the values yet** until S4 and S6 (so an operator is not misled). Register it in `ported.go` for the dialects you ran or CI runs. Tests: (h) *it writes and shows the bounds; the row stays one row* (**mutant: insert a second row instead of updating: red**); (i) *floor above ceiling is refused with status 2 and the row unchanged* (**mutant: skip the comparison: red**); (j) *raising the floor to `all` does not rewrite a tenant's stored `writes_only`, and the tenant's next `PUT` of `writes_only` is refused* (**mutant: rewrite the tenant's row: red**).
3. **Documents.** The route and the command, documented where `/api/keys` is (`docs/operations/admin-api.md`) or in one new operations page you link from `docs/index.md`: the values, the bounds and who sets each, the refusals, **that nothing reads the values yet** (every claim READ, MEASURED or UNMEASURED), and **that the bounds row's seed leaves today's behaviour unchanged**. **The OpenAPI document and the client-check test** that cover tenant routes gain the new route: READ how `/api/keys` is covered and do the same; `scripts/check-doc-consistency.sh` must pass.
4. **One changelog fragment** and the skip-ledger fragments for each per-dialect test.

**Not for this task:** storage (part A); the audit plugin's reading of the level (S4); the sweep's use of the windows, the admin sweep route's `older_than` check and the preview (S6); the cutoff record (S7); per-definition retention (deferred); a route for another tenant's policy; a tenant-readable record of deletion (the design's row 29).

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
