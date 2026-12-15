# Contract: cleat#4878 S5 — direct deployment on MySQL and SQL Server

The base is current `develop` (includes S1 #5052 and S3 #5051). The PR targets `develop`.

## Files

- `cmd/cleat/` (dialect detection, `openDialectDB`, the direct target implementations for MySQL and SQL Server, selection/validation, tests including the AST guard), `engine/` (`CarryForwardOnConflict` and the three store upsert conflict arms, plugin registry dialect use if needed, their tests), `tiers.yaml` (CLI `cli_dialects` and the narrow-the-claim comment), a skip-ledger fragment if needed, `changelog.d/4878-s5-*.md`, and `docs/reference/cli.md` only if an option's text changes (S7 owns the full docs pass).
- **Not**: `cmd/cleat-worker/**` (S2 runs there), the worker target (S4), the verification campaign (S6), `migrations/**`, `.github/workflows/**`, `deploy/**`, the pin, `docs/design/deploy-targets.md`.

## Behaviour (design §5, §7, §10 S5)

- `cleat deploy --db` accepts PostgreSQL, MySQL (native DSN form; `mysql://` refused with the supported-form message) and SQL Server DSNs; other commands keep their PostgreSQL-only restriction through the shared helper.
- Direct deployment uses the store path, scoped to the resolved tenant on PostgreSQL and SQL Server; MySQL refuses a `--tenant` other than the database's.
- Plugin admission uses the detected dialect's registry; the replacement check receives `ReplaceUnderOpenRuns` as the store path does.
- `WorkflowDef.CarryForwardOnConflict` (`json:"-"`) set by the direct caller makes each dialect's conflict arm keep the matched row's `exposure`, `disabled_at`, `gc_eligible` and `input_validation_disabled` as they are at write time; zero-value callers keep today's store policy.
- Error classes, stages and messages follow design §7; credentials never appear in output.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each direct path against design §5/§7, the carry-forward SQL on all three dialects, error classes and credential scrubbing, the dialect confinement, and that no S2/S4/S6 work slipped in.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the dialect matrix; the carry-forward rule; the error class table; binary size change; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment under `changelog.d/4878-s5-*.md`, `section: Added` or `Changed`, naming cleat#4878.
