---
section: added
---
- **The worker advertises its tier capability set at `GET /api/admin/capabilities` (cleat#4946).** The body is a declared JSON wire type listing
  the capability ids this process serves now (`capabilities`), the ones implemented but turned off here (`disabled`, naming the flag or database
  setting), and the ones the database tier does not grant for this process's dialect or sharding (`unavailable`). The route is on the same
  `--enable-admin-api` gate as `/api/admin/health`, and the change feed's state is read per request, so an administrator flipping its switch is
  reflected without a restart. The developer-contract registry it is judged against ships as `contract/capabilities.yaml` (one `call.*` row per
  engine export, two `guarantee.*` rows), and the database tier's claims ship as `deploy/capabilities/database.yaml`. A new Lint guard,
  `scripts/check-capabilities.py`, keeps the registry equal to the exports and the component WIT, resolves every `spec:` anchor, and reports any
  id a deployment shape does not claim against a shrink-only baseline.
