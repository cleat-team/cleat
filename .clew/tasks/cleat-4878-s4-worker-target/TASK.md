cleat#4878 S4: the worker target for cleat deploy (--worker-url and CLEAT_API)

## Why this task exists

Slice S4 of `docs/design/deploy-targets.md` §10 — the HTTP worker target for `cleat deploy`, the remaining medium slice of #4878. S1 (#5052), S2 (#5057), S3 (#5051) and S5 (#5064) are merged; the target interface already exists and `cleat deploy` reaches PostgreSQL directly. S4 lets `cleat deploy` write to a running worker's `/api/definitions` instead of a database DSN. S6 (verification) and S7 (docs pass) depend on it.

## For this task (design §5, §6, §11, §10 S4)

1. **Target selection and flags.** Add `--worker-url` (absolute http or https URL with host and optional proxy path prefix; reject userinfo, queries and fragments; redirects are errors; verified HTTPS for network deployments) and its `CLEAT_API` environment fallback. Keep the existing `--db` direct target and its messages/exit codes unchanged. Option and target validation happens before any transport.
2. **Authentication.** Read `CLEAT_API_KEY_FILE` first when configured, otherwise `CLEAT_API_KEY`; trim whitespace; send `Authorization: Bearer`. A missing or empty key, or an unreadable configured key file, is `errTargetAuthRefused` before any request. Diagnostics omit credentials and credential-file paths.
3. **Compatibility check (design §11).** Before an upload, fetch `GET /api/openapi.json` on the same base URL with the same tenant credential and redirect policy; require the `CreateDefRequest` component and every field this CLI will emit. A missing component or field is `errDeployRefused` asking for a worker with S2. A dry run skips the schema check.
4. **Request and response.** POST `/api/definitions` with the readable stamp, plugin metadata, `task_queue`, `max_history_length`, `entry_point_schemas` and plugin/capability override bits from the existing CLI flags. Map every response condition to the named errors and CLI details in design §6's table (unreachable, auth refused, unsupported flag, conflict, deploy refused, too large, rate limited, server fault; bounded client deadline sized for tens-of-MiB uploads; no automatic retries; interrupted-upload diagnostics name the worker's default 64 MiB body limit and 30 s read timeout). Success uses the returned version and outcome and surfaces an unmeasured `capability_check` when present.
5. **Tests.** Target selection; URL and auth local refusals before any transport (including key-file/none); every row of the §6 status table against fake workers; redirect refusal; older worker schemas missing the component or a field (`errDeployRefused`); credential scrubbing from every diagnostic; dry-run summary and schema-check skip; request-body field coverage for every emitted field and override bit; the direct target unchanged.

Files: `cmd/cleat/` (the worker target implementation and tests), `docs/reference/cli.md` only for the new options' text, `changelog.d/4878-s4-*.md`. Not: `cmd/cleat-worker/**`, `migrations/**`, `docs/design/deploy-targets.md`, S6's live verification campaign, S7's full docs pass.

## Acceptance

- `Refs #4878`, `Refs #4930` on their own lines; READY PR against `develop`; tests and tree-scanning guards green; each new assertion has its red-before; unrun mutations listed as UNMEASURED with reason.
- PR body: target/option matrix; error mapping; the schema-check rule; credential redaction; Deviations (or none); Not done.
- Changelog fragment under `changelog.d/4878-s4-*.md`.
- CONTRACT.md is binding and wins where this file and it disagree.
