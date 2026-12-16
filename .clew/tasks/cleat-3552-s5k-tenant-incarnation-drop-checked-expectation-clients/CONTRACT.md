**Parent:** cleat-3552-s5k-tenant-incarnation-drop-checked

Target develop. S5k in docs/design/tenant-provisioning-api.md (§6 Q5, §9 D-E, §10 cases and mutations) governs the interface and outcomes. Use Refs #3552 on its own line, READY PR, contiguous final commit trailers, and agent merge. Record test, red-before and applicable mutation results, Deviations and Not done in the PR body. Keep any skip-ledger entries specific to this child's tests.

## Interface

Create internal/auditexpect with Expectation{Schemas []Schema, UnchainedLoss string}, Schema{Schema string, Streams []Stream}, Stream{Stream string, Seq int64, Hash string, Events int64, Unchained int64}. JSON uses the exact §10 keys. Export DecodeHeader(string) (Expectation, error), EncodeHeader(Expectation) (string, error), FromExports(map[string]io.Reader) (Expectation, error), and Expectation.AcceptUnchainedLoss() Expectation. Export a comparison helper EqualCoverage(expected, observed Expectation) bool for exact schema/stream sets and head/count values, ignoring only the acceptance flag. Canonicalize input order with deterministic schema/stream ordering, seq 0 as no chain and an empty valid expectation. Validate schema and stream uniqueness, known streams, hex hash and nonnegative/count constraints, acceptance value, unpadded URL-safe base64 and 16 KiB encoded limit. Reject unknown fields, trailing values and malformed or ambiguous input. Read all checkpoint lines from each kept JSONL (including both streams in one file); use checkpoint head_seq, head_hash, events and unchained from plugins/auditlog/export.go. Handle export-sized event lines and incomplete exports. Checkpoint extraction serves verified kept exports and makes no content-verification claim. Keep imports dependency-neutral.

In backendkit expose AuditExpectation (through the shared representation), AuditExpectationFromExports(map[string]io.Reader), ExpectAudit(e AuditExpectation, plan TenantDropPlan) AuditDisposition and AuditDisposition.ForPlan(plan TenantDropPlan) AuditDisposition for AcceptAuditLoss. Add Incarnation *int64 to plan/reply for pre-S5k and legacy NULL/missing compatibility; decode audit_chains, audit_expectation and audit_unchained_loss. Checked calls send one POST to the checked tail with X-Confirm, positive decimal X-Tenant-Incarnation and exactly one disposition. Missing/nonpositive plan incarnation returns ErrCheckedDropUnavailable before network use. Zero disposition still returns ErrNoAuditDisposition. AcceptAuditLoss alone keeps DELETE and its current headers. Distinguish checked 404 reason tenant_not_found, absent reason and other reason as ErrTenantNotFound, ErrCheckedDropUnavailable and ErrUnexpectedNotFound. Map 403 to the existing forbidden error, and 409 incarnation_moved to ErrIncarnationMoved. Preserve other HTTP errors and no retry or fallback. Use the exact design text for ErrCheckedDropUnavailable. Use the same wire keys the integration contract lists.

Implement cleatctl audit expect --file schema=path with repeatable files and --accept-unchained-loss. Intercept before DSN checks/connection setup in the command dispatcher. Emit one header line on stdout. Keep prior verify/export commands. Cover malformed/oversized headers, zero schemas, two checkpoints in one file, unchained acceptance, CLI offline dispatch, old/malformed plans, all HTTP mappings and one POST/no DELETE round-trip. Test local k8 zero disposition and k11 client mapping legs against fake responses, then the integration child runs k7/k8/k9/k11 across the actual worker and the old-worker stand-in. The CLI and SDK may merge before the server since no checked request can delete through the old route table. Publish operator route instructions in the worker integration PR.

## Files

- internal/auditexpect/
- cleat/backendkit/tenant_lifecycle.go, tenant_lifecycle_wire_test.go and new expectation/client files and fixtures
- cmd/cleatctl/main.go, cmd/cleatctl/audit.go, new audit_expect*.go and their tests
- changelog.d/3552-s5k-expectation-clients*.md if required for this PR

## Coupling

- cleat-3552-s5k-tenant-incarnation-drop-checked-audit-primitives: LOOSE. Independent code and tests.
- cleat-3552-s5k-tenant-incarnation-drop-checked-worker-integration: TIGHT. Worker consumes the shared codec and comparison, and integrates the client contract.