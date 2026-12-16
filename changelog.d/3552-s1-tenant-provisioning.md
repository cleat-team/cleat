---
section: added
---
- **Provision and confirm tenants with `cleatctl` (cleat#3552).** The new `provision-tenant` and `confirm-tenant` commands use the worker HTTP API without a database connection.
  Provision saves the one-time secret to a new private file before printing the confirmation command.
