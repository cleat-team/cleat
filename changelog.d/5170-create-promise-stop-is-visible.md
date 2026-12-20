---
section: changed
---
- **A defer-segment refusal of `create_promise` now raises instead of returning an empty id, and a promise create is a
  stop point (cleat#5170).** Typed `-> string`, the import carried a stop as `""`, which a Python guest could not tell
  from a reply and ran on past; it now arrives as `err(call-failure.suspended)`, so `create_promise` raises
  `SuspendSentinel` and the guest unwinds — `send_signal_and_wait_ms` no longer sends an empty reply id after a refused
  create. A host refusal or a replay divergence is `err(call-failure.failed)` and raises the SDK's call-error class.
  Because a component guest can now receive the refusal, `create_promise` (`EventTypeCreatePromise`) is a
  defer-segment stop point, so a killed run whose last effect was a create cuts its defer segment at that call rather
  than at an earlier one. The pre-upgrade query
  `scripts/find-histories-with-a-call-after-a-pending-await.sql` lists `create_promise` too (cleat#4285): a create
  recorded after a pending child await is now refused at replay, and that query is how an operator finds those
  workflows before upgrading.
