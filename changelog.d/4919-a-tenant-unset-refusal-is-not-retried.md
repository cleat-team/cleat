---
section: fixed
---
- **An event flush refused because no tenant was set is no longer retried to the deadline (cleat#4919).** A refusal from the row-security
  check that a statement ran with no tenant (`cleat.tenant_id is not set`, SQLSTATE P0001) was treated as transient, so the flush retried it
  for the whole retry window (`--flush-retry-window`, 750ms by default) before failing, although no later attempt could succeed. The refusal
  is now reported after one attempt. Other P0001 errors are still retried.
