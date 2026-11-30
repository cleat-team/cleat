---
section: fixed
---
- **A concurrency key can be held for more than 68 years on SQL Server (cleat#4632).** A guest picks the TTL of a concurrency key and the engine allows up to 100 years, but SQL Server added it with an `int` number of seconds, so a TTL past about 68 years made the acquire fail with `Arithmetic overflow error converting expression to data type int (8115)` (PostgreSQL and MySQL did not have the limit). The TTL is now added in days, then seconds, then microseconds, so any TTL a call can ask for is stored as asked. A key's stored expiry on MySQL is still capped at 2038-01-01 (cleat#4629).
