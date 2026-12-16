---
section: added
---
- Worker metrics now expose `cleat_state_version_waiters_in_flight` for active `min_state_version` waits and `cleat_state_version_waiter_refusals_total` for HTTP 429 responses caused by the waiter cap (cleat#4679).
