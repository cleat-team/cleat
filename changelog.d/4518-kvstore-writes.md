---
section: added
---
- **`kvstore.put` and `kvstore.delete` are callable from a workflow (cleat#4518).** A workflow can
  write and remove JSON values through the key-value store without the HTTP API. A re-execution of
  the same step returns the answer the first execution recorded instead of writing twice, because
  each write inserts a dedup token and the value in one transaction. Dedup tokens are kept for 30
  days and swept by the plugin's own background job. The value is stored in PLAINTEXT: unlike a
  run's history, the key-value store is not sealed. No separate audit row is written for a write in
  v1, and there is no per-tenant key/size quota and no write rate limit yet — a caller that needs
  one of those should not assume it is enforced.
