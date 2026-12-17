# Contract: cleat#3552 S5t — the reservation (tombstone route audit check, disposal compare-deleted)

The base is current `develop` **after S5k has merged** (S5k adds the incarnation, `drop-checked`, the audit locks/counts, `tenantdrop.RunBound`, the five seams and the plain-DELETE `X-Audit-Loss` rule). The PR targets `develop`. Slice S5t of `docs/design/tenant-provisioning-api.md` §6 Q5, §9 D-E and §10 is the specification; read the whole S5t row and its §6 Q5 detail (including the disposal statements, the reservation, the compare-deleted paragraph and the t-cases) before planning.

## Scope

Deliver S5t only, as the design specifies:
- `TenantStore.DeleteTombstone`: delete-first row lock, inventory+lock (no ensure), tenant-scoped counts under the locks, bound statements through S5k's `tenantdrop.RunBound` with the design's per-dialect lock/count checks, `409 audit_rows_remain` with counts, SQL Server by-name re-inventory with `409 audit_moved phase: release_inventory`, identity-check failure `409 audit_moved phase: comparison_identity`; every refusal rolls the tombstone delete back.
- The published disposal text run by `runDisposal(t, db, res, rec, files)`: pre-transaction verifier on each kept file (`--require-full --expect-unchained 0`, python3 skip + skip-ledger fragment), then one transaction with reservation (schema-aware, `dropped_at`/`incarnation`/`no_column` arms), head lock + pin, identity check bound to `rec`, heads check, bound events DELETE to a temp file + `compare-deleted`, heads DELETE; never delete the tombstone; roll back on any error.
- `compare-deleted` in `plugins/auditlog/testdata/audit_chain_reference.py` with its three rules (`unchained`, `own_hash`, `set`), exit 0/1/2, and its self-test in `plugins/auditlog/chain_export_test.go`.
- Seams `afterReleaseInventory` and `beforeTombstoneDelete`, nil in production, at the design's exact points; SQL Server helper `stageAuditPairMSSQL` shared with S5k's (k10)(vi); named errors and replies per the design.

Done when: (t1)(i)-(v) green on PostgreSQL and SQL Server under the runtime role; (t2)(a) on PostgreSQL; (t2)(b) and (t4) on SQL Server; (t3)(a)-(d) and (t5)(a)-(e) on both; each leg asserts its error and its phase, arm or rule; `compare-deleted` self-test; mutants (t-m1)-(t-m15), (t-m10a), (t-m10b) each turn their named leg red for the stated reason and the restored tree runs green (CLAUDE.md rule 6); skip-ledger fragments for every skipping test (verifier's python3 skip included).

## Files

Per design §10 S5t: `auth/tenant_tombstone_delete.go`, `auth/` drop/audit lock code, `internal/tenantdrop` (disposal, seams, RunBound reuse), `cmd/cleat-worker` tombstone route, `plugins/auditlog/testdata/audit_chain_reference.py`, `plugins/auditlog/chain_export_test.go`, tests across PostgreSQL/SQL Server, `scripts/skip-ledger.d/*.tsv`, reference/design docs the row names, `changelog.d/3552-s5t-*.md`.
- **Not:** S6 quota routes (owner D-C), S5c/S5d/S5e guarded drain (gated on D-I), `docs/design/tenant-provisioning-api.md`.

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments for every skipping test. Record each new assertion's red-before and all listed mutants; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL/SQL Server containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: delete-first reservation and rollback on every refusal, bound-statement lock/count/identity rules per dialect, SQL Server re-inventory and pin, disposal order and each error's phase/arm/rule, compare-deleted's three rules and self-test, seams, and that nothing deletes the tombstone.

## Other

- `Refs #3552` on its own line; READY PR; body with case/mutant matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
