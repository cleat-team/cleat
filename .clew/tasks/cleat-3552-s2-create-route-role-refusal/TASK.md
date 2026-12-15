cleat#3552 S2: refuse the tenant create route under --tenant-isolation=role

## Why this task exists

Slice S2 of `docs/design/tenant-provisioning-api.md` §2 and §10. Under `--tenant-isolation=role` the engine pool fails closed because roles are not provisioned; the tenant create route must fail the same way with a named reason instead of creating a tenant it cannot serve. S2b later provisions the role through a privileged connection.

## For this task (design §2 recommendation for Q1, §8 named errors, §10 S2)

- When the worker runs with `--tenant-isolation=role`, the API tenant create route (`POST /api/admin/tenants`) refuses with HTTP 501 and the design's named reason, before creating any tenant row, key or audit record.
- Under the other isolation modes it keeps its current behaviour unchanged; a post-only route stays post-only; refusal text follows the design's named error and names the limitation without leaking credentials.
- Test through the worker's HTTP harness: role mode returns 501 with the named reason and leaves no tenant/key/audit row; non-role mode still creates as before.

Files: `cmd/cleat-worker/` tenant create handler and route wiring plus focused tests, `changelog.d/3552-s2-*.md` (or `no-changelog:` if the change is not operator-visible — it is operator-visible, so use a fragment). Not: role provisioning (S2b), cleatctl verbs (S1), backendkit (S5a), docs/design.

## Acceptance

- `Refs #3552` on its own line; READY; targeted suites and guards green; red-before for the role-mode test; PR body with Deviations (or none) and Not done.
- CONTRACT.md is binding.
