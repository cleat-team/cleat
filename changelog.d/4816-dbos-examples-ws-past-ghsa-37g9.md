---
section: fixed
---
- **The two DBOS example ports locked `ws` 8.22.0, inside GHSA-37g9-w4hg-h9qr's range (cleat#4816).** `examples/integration-hub-dbos-port` and
  `examples/order-lifecycle-dbos-port` moved to `ws` 8.23.1, past the advisory; `ws` came in through `@dbos-inc/dbos-sdk`, so only the lockfiles changed.
