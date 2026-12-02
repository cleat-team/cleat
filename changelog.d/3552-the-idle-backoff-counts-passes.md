---
section: changed
---
- **An idle worker that claims across tenants now sleeps only after a completed empty pass over every tenant it claims for, and from the sixth such pass on sleeps `--idle-pass-period`, 30 s by default (cleat#3552).** It used to sleep after every chunk of `--claim-tenants-per-tick` tenants, so one pass over many tenants took minutes of sleeping and a lone busy tenant was starved. The rule covers the worker's own tenant and a deployment with one tenant: with no wake (SQL Server, or PostgreSQL without its NOTIFY listener) an idle worker now notices a new run within up to 30 s rather than 3 s. `--idle-pass-period` applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant. `0` restores the per-tick backoff.
