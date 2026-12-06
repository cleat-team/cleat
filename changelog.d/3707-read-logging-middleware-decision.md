---
section: changed
---
- **Successful reads began following the tenant's audit read-logging policy (cleat#4543).** READ
  (`plugins/auditlog/middleware.go`): `writes_only` skips eligible authenticated GET and HEAD
  responses after the handler. Operators, refusals, unauthenticated requests reaching the
  middleware and writes remain recorded. Unset policies still resolve to `all`. Skips spend
  no queue slot and discard handler metadata; no skip counter is exposed. The chosen
  30-second cache TTL remains UNMEASURED as a performance and staleness measurement.
