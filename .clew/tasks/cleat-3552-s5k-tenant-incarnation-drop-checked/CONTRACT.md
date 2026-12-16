# Contract: cleat#3552 S5k — tenant incarnation and drop-checked

The base is current `develop` (includes S1, S2, S3, S4, S4a, S5a, S5b, S5p, S5s, S7). The PR targets `develop`. Slice S5k of `docs/design/tenant-provisioning-api.md` §6 Q5, §9 D-E and §10 is the specification; read the whole S5k row and its §6/§9 dependencies before planning.

## Scope

Deliver S5k only, as the design's S5k row specifies (the row is long and binding — follow every clause):
- Tenant incarnation: sequence, column, tombstone column, `drop-plan`'s field, seeded at 1.
- `POST /api/admin/tenants/{id}/drop-checked` in `provisionMayReach`: requires `X-Tenant-Incarnation` and exactly one of `X-Audit-Expect` and `X-Audit-Loss: accepted`; under the tenant-row lock compares incarnation, then serialises the registry, takes the writer's head locks in every registered audit schema (ensure, then lock), counts the tenant's audit rows under them with each read bound to the relation it compared (PostgreSQL `pg_locks` after each statement; SQL Server one-row pin held to commit), refuses with nothing deleted unless equal to the expectation, refuses `409 audit_unchained` over any row with no `seq` unless the expectation accepts their loss, and after deleting rolls back unless every audit relation locked for deletion was one it compared and every compared `audit_events` was locked for deletion (PostgreSQL `pg_locks`) and the relation set is unchanged.
- Plain `DELETE`: requires `X-Audit-Loss: accepted`, refuses `X-Tenant-Incarnation`, stays bound to the id; every existing sender of the plain DELETE in the tree gains `X-Audit-Loss: accepted` in the same PR and stays green (find them with the design's `git grep -l 'X-Confirm' -- '*_test.go' | xargs grep -l 'MethodDelete'` command, not a hand list; check the chaos/crash helpers that set X-Confirm).
- `cleatctl audit expect`; backendkit `ExpectAudit` and `.ForPlan` on `drop-checked`; reply's `audit_chains`, `audit_expectation`, `incarnation`; `tenantdrop.RunBound` shared with S5t; the five seams; the drift guard.
- §2.10 Quiescence wording updated as the row says; docs the design names.

Done when: (k1)-(k15) green on PostgreSQL and SQL Server under the runtime role with the design's dialect qualifiers ((k10)(ii),(iv),(v),(vii),(viii),(ix) PostgreSQL only; (vi) both; (k14) SQL Server only; (k12) dialect-free); skip-ledger fragments for every skipping test; the listed mutants ((k-m0)... etc. per the row) each turn their named case red and the restored tree runs green (CLAUDE.md rule 6); all existing plain-DELETE senders updated and green.

## Files

- Per design §10 S5k: migrations for each dialect the row names, `auth/` tenant drop/audit lock code, `cmd/cleat-worker/api_admin_drop.go` and provision/tombstone routes, `tenantdrop` package, `cleat/backendkit`, `cmd/cleatctl` (audit expect), tests across PostgreSQL/SQL Server, `scripts/skip-ledger.d/*.tsv`, reference/design docs the row names, `changelog.d/3552-s5k-*.md`.
- **Not:** S5t (tombstone route, compare-deleted), S5c/S5d/S5e guarded drain (gated on D-I), `docs/design/tenant-provisioning-api.md`.

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments for every skipping test. Record each new assertion's red-before and all listed mutants; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL/SQL Server containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: incarnation binding and drop-checked preconditions, head-lock/count/refusal logic per dialect, rollback conditions, unchained-row rule, plain DELETE changes and all existing sender updates, cleatctl/backendkit/reply fields, RunBound seams, and that S5t/guarded drain are absent.

## Other

- `Refs #3552` on its own line; READY PR; body with case/mutant matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
