cleat#4936: declare the operator-only cleatctl commands storage-tier-only, and route library publish

**Scope, first line: documentation plus at most one route; no behaviour changes to existing commands.**

## The owner's rule (2026-12-13, recorded on the issue)

The operator contract is tier-aware; the workflow-author surface is not. For each command: would a workflow author, on a tier with no SQL DSN, need it to ship their workflow? Yes → it must work on every tier. No → one line in `docs/reference/cli.md` saying it is storage-tier-only.

## For this task

1. In `docs/reference/cli.md`, add one line per **storage-tier-only** command, applying the rule to the issue's list: `quota`, `set-tenant-trial`, `set-policy-bounds`, `set-tenant-setting`, `egress-allow`, `service-grant`, `oauth-allow`, `allow-public-exposure`/`revoke-public-exposure`, `operator-key`, `set-secret`, `retire-secret`, the deployment-secret and `reseal-*` commands, `queue`, `change-feed`, `slack`, `backup`, `revoke-api-key` (already partial via `DELETE /api/keys/{id}`). State the rule once, then the lines; do not repeat the reasoning per command.
2. `library publish` is the one exception (author-facing): add an `/api/admin/*` route for it — handler, wire type, generated OpenAPI component, tests — following the shape of an existing admin route. If the route for a library publish does more than this task can carry safely, STOP at the docs plus the route's design in the PR body, and file the route as a follow-up issue naming one filer; do not ship a half-route.
3. Verify the cli.md claim sound: every command you name must exist in `cmd/cleatctl` (grep), and every one you route must have a working HTTP path.

## Not for this task

- Changing what any command does for the storage tier.
- The `cleat` CLI's own commands (#4937).

## Acceptance

- `Refs #4936` on its own line. `no-changelog: documentation and one admin route` or a changelog fragment if the route ships.
- The body carries: the rule restated in one sentence, the per-command list, the route's shape and tests if shipped, Deviations (or "none"), Not done.
- A guard exists or is extended that fails when a cli.md storage-tier-only claim names a command that does not exist (a small script test is enough).

CONTRACT.md is binding and wins where this file and it disagree.
