---
section: added
---
- **Workflow definitions store a per-version guest-memory request (cleat#4202).** PostgreSQL, SQL Server, and MySQL store the request in MiB. Zero selects the operator default, including for existing definitions.
