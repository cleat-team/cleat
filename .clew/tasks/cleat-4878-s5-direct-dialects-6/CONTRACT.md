# Contract: cleat#4878 S5 — direct deployment on MySQL and SQL Server

The base is current `develop` (includes S1 #5052 and S3 #5051). The PR targets `develop`. Sixth run after the redrafted `cleat-4878-s5-direct-dialects`, `-2`, `-3`, `-4` and `-5`.

## Contract revision (coordinator, 2026-12-15, round 7)

Made after the plan_review impasse on run 1ece9b1f (reviewer 1 PASS with 3 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Mixed-zone ADO override inside the MySQL verbatim region.** An ADO server key before the MySQL password can select SQL Server while the chosen MySQL parser consumes a second `server=` from the password/verbatim region (e.g. `server=first;database=d;uid=u;pwd=SqlPass;app=probe:MySQLPass;server=h;tag=x@tcp(m)/d`). Extend the ambiguity refusal to an ADO destination assignment in the MySQL verbatim region that the chosen parser would consume; cover that example through both entry points and the open recorder; keep the genuine ADO control whose verbatim region contains credentials only.
- **F10 parse-failure recorder row expects its own stage and cause.** F10 must record zero opens and return the fixed MySQL parse message at `stageConnect`; give that row its own expected stage and cause. Keep `stageSelect` with the ambiguity cause for F8a rows.

## Contract revision (coordinator, 2026-12-15, round 6)

Made after the plan_review impasse on run dc3e00e4 (reviewer 1 PASS with 3 NITs; reviewer 2 BLOCKER):

- **F8 does not read ADO keys out of a native MySQL database name.** For a native MySQL DSN such as `u:p@tcp(m)/d;server=h;database=d;uid=u;pwd=p` (and the `unix(...)`/other native forms), the MySQL driver reads the entire suffix after the last `/` as the database name on `m`; ADO tokens after that slash are data, not SQL Server settings. Make both entry points reject or correctly classify the native shape before opening a database; add a regression asserting no wrong-dialect open; keep the existing PostgreSQL collision rows and genuine ADO controls.

## Contract revision (coordinator, 2026-12-15, round 5)

Made after the plan_review impasse on run 400799d6 (reviewer 1 PASS with 1 SHOULD_FIX; reviewer 2 BLOCKER):

- **F9 covers the bare MySQL network prefix forms.** The pinned MySQL driver accepts `tcp/db` and `unix/db` (userinfo and address optional); they must not fall through F9 to PostgreSQL or to `openPostgresDB`'s PostgreSQL path. Extend F9 to cover bare `tcp/` and `unix/` prefixes after the PostgreSQL keyword checks, add regression rows through both entry points (`cleat deploy` and the PostgreSQL-only opener), and keep the existing PostgreSQL collision rows.
- **The AST guard keeps its recursive scope.** Keep `filepath.Walk(".")` over all of `cmd/cleat/` (including `cmd/cleat/templates/**`); do not narrow to `os.ReadDir(".")`. Add an in-memory known-positive for a `sql.Open` in a nested directory. If the templates must be excluded, name the exclusion in the guard's doc comment and in the PR body, and add a known-positive for a file in a sibling directory that is not excluded. Do not call the guard "unchanged" when its scope changes.

## Contract revision (coordinator, 2026-12-15, round 4)

Made after the plan_review impasse on run ed6139b1 (reviewer 1 PASS with 6 NITs; reviewer 2 BLOCKER + SHOULD_FIX):

- **Embedded password spellings are scrubbed or withheld.** Match configured password spellings even when adjacent to word bytes in driver-controlled text (e.g. a reported user or database name `app_Q7xZk9_user` containing password `Q7xZk9`), or withhold any cause containing such a match when retaining the diagnostic is unsafe. Add a rendered canary with the password embedded in a reported user or database name; the isolated-token and key-anchored canaries are not enough.
- **ADO TLS assertion reads the selected DSN.** The required Tier 1 ADO TLS assertion checks the DSN actually selected for the Tier 1 live case with a fail-only assertion, reporting only unexpected parameter names; a hard-coded URL is not sufficient. Local DSNs retain the general conversion check.

## Contract revision (coordinator, 2026-12-15, round 3)

Made after the plan_review impasse on run d04a5f35 (reviewer 1 PASS with 1 SHOULD_FIX; reviewer 2 BLOCKER + 2 SHOULD_FIX):

- **Credential redaction masks the whole span.** Use the form-aware tokenizer to match and mask the entire credential span in a diagnostic; a partial quoted-value regex must not run first and expose a suffix (e.g. `password='abc\'def'`, or doubled quotes in ADO values). When the span cannot be established, withhold the driver cause. Add a rendered canary that fails if any suffix survives the substitution.
- **DSN dispatch collisions.** A valid PostgreSQL keyword DSN such as `host=h user=u password=p@unix(sock)/db` must not be misrouted to MySQL or refused by `openPostgresDB`; cover the collision through both entry points. Support the valid MySQL default-network form `u:a=b@/db`, which must not fall to lib/pq. Add both to the dispatch table/tests.
- **Queue reporting within the write path.** Do not sample the queue before the write lock and report it as the resulting queue; the success line must report only what the write path can establish (e.g. the written value or a read after commit within the write path). Rolling back an optional query does not preserve behaviour for a role lacking SELECT on `task_queue` because the upsert itself reads that column: do not claim column-grant compatibility without a live-role test, and verify any such claim with a live role.
- **CI reach and Tier 1 skips.** Re-derive which CI jobs run `cmd/cleat` with MySQL and SQL Server DSNs: `tiers.yaml` tier 1 lists `./cmd/...` and `tier1-rest` shards run with the services and `CLEAT_TEST_MYSQL`/`CLEAT_TEST_MSSQL` set; tier 1 forbids skips. Do not write a false "skips in CI" claim into `tiers.yaml`, the ledger or the PR. Make both planned skips no-skip shapes: make the database name an input of the precheck so live (a) can use a scratch name; assert the CI SQL Server DSN has no TLS parameters so it is expressible in ADO and do not skip. Design messages/assertions around ordinary-word password redaction (CI passwords are `cleat`): assert on text the redactor cannot touch (stage, class, tenant database name `cleat_<digits>`), and give live (h) a high-entropy scratch user/password. State that a Tier 1 rest shard is where the live tests first meet shared services.

## Files

- `cmd/cleat/` (dialect detection, `openDialectDB`, the direct target implementations for MySQL and SQL Server, selection/validation, tests including the AST guard), `engine/` (`CarryForwardOnConflict` and the three store upsert conflict arms, plugin registry dialect use if needed, their tests), `tiers.yaml` (CLI `cli_dialects` and the narrow-the-claim comment), a skip-ledger fragment if needed, `changelog.d/4878-s5-*.md`, and `docs/reference/cli.md` only if an option's text changes (S7 owns the full docs pass).
- **Not**: `cmd/cleat-worker/**` (S2 runs there), the worker target (S4), the verification campaign (S6), `migrations/**`, `.github/workflows/**`, `deploy/**`, the pin, `docs/design/deploy-targets.md`.

## Behaviour (design §5, §7, §10 S5)

- `cleat deploy --db` accepts PostgreSQL, MySQL (native DSN form; `mysql://` refused with the supported-form message) and SQL Server DSNs; other commands keep their PostgreSQL-only restriction through the shared helper.
- Direct deployment uses the store path, scoped to the resolved tenant on PostgreSQL and SQL Server; MySQL refuses a `--tenant` other than the database's.
- Plugin admission uses the detected dialect's registry; the replacement check receives `ReplaceUnderOpenRuns` as the store path does.
- `WorkflowDef.CarryForwardOnConflict` (`json:"-"`) set by the direct caller makes each dialect's conflict arm keep the matched row's `exposure`, `disabled_at`, `gc_eligible` and `input_validation_disabled` as they are at write time; zero-value callers keep today's store policy.
- Error classes, stages and messages follow design §7; credentials never appear in output, including no suffix after masking.
- Live tests for MySQL and SQL Server are no-skip shapes in Tier 1 (scratch database name input; ADO TLS assertion).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each direct path against design §5/§7, the carry-forward SQL on all three dialects, error classes and credential scrubbing (whole-span masking, canary), the DSN form dispatch collisions including bare `tcp/`/`unix/` and ADO-looking text after the last slash of a native MySQL DSN, the dialect confinement, the AST guard's recursive scope, the Tier 1 no-skip shapes and CI reach, and that no S2/S4/S6 work slipped in.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the dialect matrix; the carry-forward rule; the error class table; CI reach; the binary size change; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment under `changelog.d/4878-s5-*.md`, `section: Added` or `Changed`, naming cleat#4878.
