---
section: added
---
- **Added an operator retention cutoff record (cleat#3707).** READ (`engine/*retention_sweep.go`,
  `cmd/cleat-worker/retention_policy.go`):
  `workflow_retention_sweeps` records each tenant and arm before deletion on
  PostgreSQL, MySQL and SQL Server, retaining the maximum cutoff and best-effort
  counts. A failed record write stops that arm. The record is not tamper-evident;
  no tenant-facing reader was added. Apply migrations before upgrading workers.
