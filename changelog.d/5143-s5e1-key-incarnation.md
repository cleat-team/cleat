---
section: added
---
- **`GET /api/keys` names the tenant incarnation the key authenticated as, and the database gained a lock function for it (cleat#3552, cleat#5143).** On PostgreSQL and SQL Server
  the key's resolution statement now joins the tenant row, so the reply carries `X-Cleat-Tenant-Incarnation`, the incarnation read in that same statement. It stays the first
  incarnation for a request held while the tenant is dropped and recreated. The header is absent on MySQL and on an older worker. `admin.lock_tenant_incarnation()`
  (PostgreSQL migration 036, SQL Server 051) takes no tenant argument and locks the session tenant's row with the drop's lock, for the guarded routes that follow. No
  route uses it yet, and no key that authenticated before stops authenticating (the join is a `LEFT JOIN`).
