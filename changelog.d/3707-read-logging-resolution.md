---
section: added
---

- **The worker supplies an audit read-level resolver (READ: `plugin.Environment.ReadAuditLevels`, `cmd/cleat-worker/main.go`, `plugins/auditlog/read_level.go`).** It combines the tenant's stored level with the operator's floor, choosing the more logging of the two; unreadable or unknown values resolve to `all`. **No request is skipped yet because of this policy** (READ: `plugins/auditlog/middleware.go`); S4b will connect the middleware. The proposed 30-second cache TTL and its request-path cost are UNMEASURED (design section 5.4; S4b's benchmark will measure cost).
