---
section: upgrade
---
- **A MySQL deployment that creates tenant databases needs `SUPER` for its migration account, or `log_bin_trust_function_creators = 1`, before migration 018 is applied (cleat#4553).** MySQL 8.4 has the binary log on by default and refuses `CREATE TRIGGER` with error 1419 for an account without `SUPER`; the change feed's three row triggers need it. It is not only the first upgrade: every worker re-runs this migration on each tenant database it creates, so the requirement applies to every deployment that creates one.
