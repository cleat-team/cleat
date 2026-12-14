# Contract: cleat#4879 S3 — plugin migrations and verification on the plugin database

The base is current `develop`. The PR targets `develop`.

## Files

- The files `docs/design/plugin-database-handle.md` §8 S3 and §4 name (plugin migration runner and verification, worker startup wiring, tests), one changelog fragment if operator-visible.
- **Not**: S4 tenant drop, S5 operator tools (`cleatctl audit/verify/export/backup/check-db`), S6 verification campaign, S7 docs beyond the slice's; the engine tables' migrations; `docs/design/plugin-database-handle.md`.

## Behaviour

- With the S2 plugin DSN flags set, a worker runs plugin migrations against the plugin database, bootstraps what §4 requires, verifies drift, and warns on adoption; nothing plugin-related runs against the engine database in that mode.
- Unset stays today's one-database behaviour.
- Grants follow §4/§5; no secret is printed; errors name the database role/target without printing the DSN.

## Safety

- Shared machine: no prune or `go clean -cache`/`-modcache`; never touch the dogfood box or any container this task did not start; ephemeral DB containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read skips, skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing.** A reviewer checks the target database per path against the design, the drift test, and that no S4/S5 work slipped in.

## Other

- **`Refs #4879`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the target matrix; bootstrap/grants; drift test and red-before; Deviations (or "none"); Not done.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: fragment for the operator-visible option (`section: Changed`), naming cleat#4879.
