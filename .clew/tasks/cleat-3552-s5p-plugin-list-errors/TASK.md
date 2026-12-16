cleat#3552 S5p: plugin schedule listing fails closed on scan errors; never-marks legs

## Why this task exists

Slice S5p of `docs/design/tenant-provisioning-api.md` §Q5, §10. The plugin's schedule `handleList` currently continues past a row it cannot scan and can answer a partial 200; a partial listing must be a 500 error instead. The slice also adds the never-marks legs that assert neither listing route ever sets the schedules-guarded header before guarded drains exist.

## For this task (design §10 S5p and the never-marks legs in S5e's entry)

1. The plugin `handleList` answers `500 {"error":"failed to list schedules"}` on a scan error and on `rows.Err()` instead of a partial 200, on every dialect for every caller (replace the `continue` on scan error; add the `rows.Err()` check).
2. Add the never-marks legs exactly as the design's "Never-marks legs (S5p; real handlers)" lists: each leg that opens a database connects as the worker's runtime role (`cleat_app` on PostgreSQL; on SQL Server a login whose user is in `cleat_app_role` and nothing else), hand-SQL setup says so, each test that skips without a DSN adds one `scripts/skip-ledger.d/<test-name>.tsv` fragment naming only its dialect. Legs: PostgreSQL never marks (`cleat_app`); second active plugin database; SQL Server inspected worker beside an unverified peer; mixed-version legacy sharded worker on B. Every leg reads the reply header directly with a known-positive wrapper adding `X-Cleat-Schedules-Guarded: true`; both core and plugin listings answer 200 with no header. Partial-enumeration legs (no database, rows double): (i) a scan error -> 500 `{"error":"failed to list schedules"}`; (ii) `Err()` set after zero rows -> the same 500.
3. Mutations: (n1) core `handleScheduleList` writes the header on a complete 200 -> the four never-marks legs red on the core route only; (n2) plugin `handleList` writes it on a complete 200 -> the same legs red on the plugin route only; (c4) restore the plugin list's `continue` -> partial (i) red as a 200 []; (c5) drop the `rows.Err()` check -> partial (ii) red.

Files: plugin schedule listing handler (plugins/ where `handleList` lives) and tests, `cmd/cleat-worker/` listing tests/fixtures if the design's legs need them, `scripts/skip-ledger.d/` fragments for each skippable test, `changelog.d/3552-s5p-*.md`. Not: guarded drain (S5e), new routes, headers, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; per-dialect tests run with only that DSN and skips read; all four never-marks legs and both partial-enumeration legs green with their mutations red for the stated reason; PR body with Deviations (or none) and Not done; changelog fragment.
- CONTRACT.md is binding.
