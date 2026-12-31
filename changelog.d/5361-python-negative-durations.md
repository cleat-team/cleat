---
section: fixed
---
- **The Python SDK's remaining duration arguments no longer trap on a negative value (cleat#5361).** `sleep_ms` was fixed in cleat#5186; six more
  values still reached a WIT `u64` import unclamped, and componentize-py ends the whole run with an uncatchable `OverflowError` on a negative int there.
  `RetryPolicy.initial_interval_ms`, `schedule_invoke`'s `delay_ms` and the `timeout_ms` of `HostCalls.call` (both interval slots) now reach the host as 0
  for a negative value, which the host retries at its 1 ms floor, sends at once, and treats as a single attempt, respectively.
  `call_with_heartbeat`'s `heartbeat_interval_ms` is passed as 0, which the host refuses as a catchable `CleatCallPermanentError` with nothing recorded, the
  same ending 0 already had. `create_promise`'s `ttl_ms` is passed as 0; the host does not act on a TTL, and the docstring that said it garbage-collected the
  promise was corrected. `RetryPolicy.max_interval_ms` raises `ValueError` for a negative value before anything reaches the host, because 0 means "no
  maximum" there and clamping would have removed the cap.
