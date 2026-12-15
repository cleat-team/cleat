cleat#3552 S1: cleatctl provision-tenant and confirm-tenant over HTTP

## Why this task exists

Slice S1 of the tenant provisioning design (`docs/design/tenant-provisioning-api.md` §2 and §10). The worker already serves `POST /api/admin/tenants` and `/confirm`; operator provisioning still has no CLI verb. S1 adds `cleatctl provision-tenant` and `cleatctl confirm-tenant` as HTTP clients of the existing routes — no DSN, and no new worker route.

## For this task (design §2 "The cleatctl verbs", §8, §10 S1)

1. **Dispatch before the DSN check.** `provision-tenant` and `confirm-tenant` are dispatched after `flag.Parse` and before cleatctl's `--db`/`CLEAT_DB_URL` open/ping (the same area as the `library` special case), so neither needs a DSN. They use `--worker-url` (default `$CLEAT_URL`) and the HTTP client rules in design §Q1: absolute http/https URL, no userinfo/query, no redirects, key from file-variable or env-variable precedence.
2. **Provision flags and validation.** Required `--tenant-id`, one-time secret output `--key-out` (required), `--name`, `--display-name`, exactly one of `--org-id`/`--org-name` (checked before any request, mirroring the route's 400), `--key-description`. All flag checks (required flags, one-of org, UUID syntax, URL) run before reserving the key file, so a usage error (exit 2) creates no file.
3. **Reserve before sending, never overwrite, never print the secret.** Implement the complete reservation protocol in design §2:
   - `open(--key-out, O_WRONLY|O_CREAT|O_EXCL, 0600)` before sending; if the path exists exit 2 and send no request, with the two distinct messages (complete key file vs incomplete earlier run).
   - Every outcome with no key removes the reservation only when the path is still this run's empty file (same device and inode via fstat/lstat and size 0), otherwise leaves it and names the path: reply with no key -> print "tenant exists with a confirmed key; nothing written", exit 0; definitive refusal 4xx or 501 -> print status and reason, exit 1 (rerun needs no manual removal); no reply or 5xx other than 501 -> remove reservation, print the "key may have been issued" rerun message, exit 4.
   - Reply with `key`: write `{tenant_id, key_id, secret}` JSON, fsync file, fsync directory, close; only after all succeed print tenant id, key id, outcome and the confirm command. Failed write -> exit 3 with the "key was issued but NOT saved; do not confirm; lapses in 15 minutes; run the same command again" stderr message and partial-file removal only under the same-inode check. Secret never appears in argv, stdout or stderr.
4. **Confirm.** `confirm-tenant --key-file <path>` plus `--tenant-id` checked against the file's tenant; refuses an incomplete file; `409 no_provisional_key` names the replaced/lapsed key case.
5. **Tests** against a fake worker HTTP server: both verbs run with no DSN; every reply/exit case above (0, 1 with 4xx/501, 3 failed write, 4 no reply/5xx, usage exit 2 without a file); existing-file complete and incomplete messages; same-inode removal guard; order of fsyncs before announcement; secret never in output; URL/auth refusals before transport; confirm refuses incomplete/mismatched tenant; 409 no_provisional_key.

Files: `cmd/cleatctl/` new verb files and tests, the cleatctl dispatch in `cmd/cleatctl/main.go`, `docs/reference/cli.md` only for the new verbs' text, `changelog.d/3552-s1-*.md`. Not: `cmd/cleat-worker/**` routes, `cleat/backendkit/**`, `docs/design/tenant-provisioning-api.md`, any slice other than S1.

## Acceptance

- Done-when (design §10 S1): both verbs run against a fake worker with no DSN, and the key is never in argv, stdout or stderr.
- `Refs #3552` on its own line; READY PR; targeted suites and guard tests green; each new assertion has its red-before; unrun mutations listed UNMEASURED.
- PR body: flag list, exit-code table, reservation protocol summary, Deviations (or none), Not done. Changelog fragment under `changelog.d/3552-s1-*.md`.
- CONTRACT.md is binding and wins where this file and it disagree.
