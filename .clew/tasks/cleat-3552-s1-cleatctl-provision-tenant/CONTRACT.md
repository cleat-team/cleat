# Contract: cleat#3552 S1 — cleatctl provision-tenant and confirm-tenant over HTTP

The base is current `develop`. The PR targets `develop`. This slice is S1 of `docs/design/tenant-provisioning-api.md` §10; §2 ("The cleatctl verbs") and §8 are the behavioural specification.

## Scope

- Add `cleatctl provision-tenant` and `cleatctl confirm-tenant` as HTTP clients of the existing worker routes. They are dispatched after `flag.Parse` and before the `--db`/`CLEAT_DB_URL` open/ping, so they need no DSN.
- Worker URL `--worker-url` defaults to `$CLEAT_URL`; client follows the design's HTTP rules (absolute http/https, no userinfo/query, no redirects, operator key from its env/file precedence as the design states).
- Flags: `--tenant-id` (required), `--name`, `--display-name`, exactly one of `--org-id`/`--org-name`, `--key-description`, `--key-out` (required for provision); `confirm-tenant` takes `--key-file` and `--tenant-id`. Every flag/URL/UUID check runs before any request or file creation.
- Implement the design §2 key-file protocol exactly: reserve `O_WRONLY|O_CREAT|O_EXCL 0600` before sending; existing path exits 2 with complete-vs-incomplete messages; no-key reply exit 0 prints nothing written; 4xx or 501 exit 1 printing status/reason; no reply or non-501 5xx removes only the same inode/size-0 reservation, prints the rerun revokes/reissues message and exits 4; key reply writes `{tenant_id,key_id,secret}`, fsyncs file and directory, closes, and only then announces tenant id/key id/outcome/confirm command; write/fsync/close failure exits 3 with the "key was issued but NOT saved; do not confirm; lapses in 15 minutes; run the same command again" stderr message and same-inode partial removal. The secret is never printed to stdout or stderr and never passed in argv.
- Confirm reads the key id from the saved file, checks `--tenant-id` against the file, refuses an incomplete file, and surfaces `409 no_provisional_key` with the design's explanation.

## Files

- `cmd/cleatctl/` (new verb files and tests; the `main.go` dispatch before the DSN check), `docs/reference/cli.md` only for the new verbs' text, `changelog.d/3552-s1-*.md`.
- **Not:** worker routes (`cmd/cleat-worker/**`) or their auth, `cleat/backendkit/**`, `docs/design/tenant-provisioning-api.md`, any other slice of the design.

## Acceptance and tests

- Done-when: both verbs run against a fake worker with no DSN, and the key never appears in argv, stdout or stderr.
- Tests with a fake worker cover all exit/reply cases (0, 1 for 4xx and 501, 3 on failed write, 4 on no reply/non-501 5xx, 2 on usage with no file created), complete vs incomplete existing key file, same-inode removal guard, fsync-before-announce ordering, secret never printed, URL/auth refusal before transport, confirm refusing incomplete or tenant-mismatched files, and 409 no_provisional_key.
- Run the affected suites and tree-scanning guards plus `git diff --check`. No test may skip; if any does, add the skip-ledger fragment and name it.

## Safety and review

- Shared machine: never run `go clean -cache`/`-modcache`, never delete files this task did not create, never print or copy a credential; tests use temp paths only and never touch a real key file.
- Reviewers read the dry-run of each exit path; check reservation-before-send, inode check, fsync order, secret handling, flag validation before the reservation, and that no worker route changed.

## Other

- `Refs #3552` on its own line; READY, not draft; PR body with flag list, exit-code table, reservation summary, Deviations (or none), Not done; changelog fragment `changelog.d/3552-s1-*.md`. Public wording per CLAUDE.md; commits end with trailers contiguous and last; merge is by the agent.
