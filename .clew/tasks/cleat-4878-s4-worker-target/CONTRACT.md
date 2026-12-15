# Contract: cleat#4878 S4 — the worker target for cleat deploy

The base is current `develop` (includes S1 #5052, S2 #5057, S3 #5051 and S5 #5064). The PR targets `develop`.

## Scope (design `docs/design/deploy-targets.md` §5, §6, §11, §10 S4)

Implement the HTTP worker target for `cleat deploy`:

- `--worker-url` (env fallback `CLEAT_API`): absolute http/https URL with a host and optional proxy path prefix; reject userinfo, query and fragment; redirects refused; verified HTTPS endpoint required for network deployments (design §6). Option/target validation fails before any transport with `errTargetUnsupportedFlag`.
- Credential precedence: `CLEAT_API_KEY_FILE` first when configured, else `CLEAT_API_KEY`; trim whitespace; send `Authorization: Bearer <key>`. Missing/empty key or unreadable configured key file -> `errTargetAuthRefused` before any request, even with auth-disabled dev workers. Diagnostics never include the credential or the credential-file path.
- Schema check before upload: GET `/api/openapi.json` on the same base URL with the same tenant credential and redirect policy; require the `CreateDefRequest` component and every field this CLI emits. Missing component or field -> `errDeployRefused` asking for a worker with S2. A dry run skips this check.
- Upload: POST `/api/definitions` carrying the readable stamp, plugin metadata, `task_queue`, `max_history_length`, `entry_point_schemas`, and the existing plugin and capability override bits from the CLI flags. Success (200 unchanged or 201 upsert with a valid body) uses the returned version and outcome and surfaces an unmeasured `capability_check` when present.
- Status mapping exactly per design §6: every condition in the table maps to its named CLI error and detail (DNS/connection/TLS/timeout/redirect -> `errTargetUnreachable`; proxy 502/504 -> `errTargetUnreachable`; missing key or 401/403 -> `errTargetAuthRefused`; invalid URL/flags -> `errTargetUnsupportedFlag`; 409 -> `errTargetConflict`; 400/404/405/422/501 -> `errDeployRefused`; 413 -> `errTargetTooLarge`; 429 -> `errTargetRateLimited`; 500/503 and unexpected success/malformed success body -> `errTargetServerFault`; other 4xx -> `errDeployRefused`, other 5xx -> `errTargetServerFault`). Preserve worker error details where the design says; surface `Retry-After` and `X-Request-Id` where named. Bounded client deadline sized for tens-of-MiB uploads; no automatic retries. Every failure exits nonzero.
- Keep the direct `--db` target's behaviour, messages and exit codes unchanged. The `cleat deploy` target interface from S3 is the seam.

## Files

- `cmd/cleat/` worker target implementation and tests (e.g. `deploy_target_http.go` and tests under `cmd/cleat/`), `docs/reference/cli.md` only for the new option text, `changelog.d/4878-s4-*.md`.
- **Not:** `cmd/cleat-worker/**`, `migrations/**`, `.github/workflows/**`, `deploy/**`, `docs/design/deploy-targets.md`, S6's live verification tests, S7's docs rewrite.

## Tests and gates

- Fake-HTTP-worker tests covering target selection, URL validation (scheme/host/userinfo/query/fragment/path prefix), credential precedence and local refusals before transport, every status row of §6, redirect refusal, missing OpenAPI component or emitted field, malformed/unexpected success body, interrupted upload message (64 MiB body limit, 30 s read timeout), dry-run summary and schema-check skip, request field coverage including override bits, and unchanged direct target behaviour.
- Credential redaction test: no diagnostic contains the key or key-file path.
- Run affected Go suites and tree-scanning guards (no `sql.Open` outside the allowed opener, etc.) plus `git diff --check`. No dialect-gated tests are added by this slice unless a test needs a live worker; if any skips, add the skip-ledger fragment.

## Safety and review

- Shared machine: never run `go clean -cache`/`-modcache`, never delete files this task did not create; any ephemeral worker/DB containers on loopback ephemeral ports only, removed on exit; never print or copy a credential.
- Reviewers read and reason; they check the §6 status mapping row by row, credential precedence and redaction, schema check on the same base/credential, request field/override coverage, redirect and URL validation, dry-run rule, and that direct target and worker files stay untouched.

## Other

- `Refs #4878`, `Refs #4930` on their own lines; READY, not draft; PR body: target/option matrix, error mapping, schema-check rule, credential redaction, Deviations (or none), Not done. Changelog fragment `changelog.d/4878-s4-*.md`, section Added/Changed, naming cleat#4878. Public wording per CLAUDE.md; commits end with trailers contiguous and last; merge is by the agent.
