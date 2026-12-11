---
section: fixed
---
- **The adaptive flusher's batch writes now run in a transaction that sets the tenant first, so they succeed under row-level security (cleat#4919).** Above the
  batch-mode enter rate (500 steps/s by default) the flusher wrote events with one statement that carried the tenant in a `WITH … set_config(…)` CTE. Once its
  `ON CONFLICT … WHERE NOT EXISTS (… update_received)` subquery was part of that statement, the row-level security policy on the subquery's scan of
  `event_history` ran without the tenant, so on a database role that does not bypass row-level security every batch write failed with `cleat.tenant_id is not set`.
  Both the first attempt and its retry now begin a transaction, set the tenant, insert and commit, as the fence check and the per-step path already did. Present
  since v0.7.0; a deployment whose database role bypasses row-level security was not affected.
