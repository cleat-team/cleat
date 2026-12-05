---
section: added
---

- **Tenant policy route and operator bounds command (READ: `cmd/cleat-worker/api_tenant_policy.go`, `cmd/cleatctl/setpolicybounds.go`).** A tenant can read and set its own audit read-logging level and three retention windows through `/api/tenant/policy`, within the operator's read-only bounds, with a revision guarding stale writes. Operators set the bounds with `cleatctl set-policy-bounds`. No worker reads these values yet: audit logging waits for S4 and retention waits for S6. READ (part A's bounds migrations): the seeded `writes_only` floor and absent retention bounds leave today's behaviour unchanged.
