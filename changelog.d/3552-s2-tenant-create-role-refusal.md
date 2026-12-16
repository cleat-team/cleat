---
section: changed
---
- **Tenant creation in role isolation mode.** Workers using `--tenant-isolation=role` now refuse authorized `POST /api/admin/tenants` requests with HTTP 501 and reason `role_provisioning_unsupported`. The worker cannot provision the required database role. The refusal creates no tenant, key, or access audit record.
