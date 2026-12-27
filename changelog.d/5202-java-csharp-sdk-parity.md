---
section: upgrade
---
- **Java and C# SDK parity follow-ups from the conformance suite (cleat#5202, #5203, #5204, #5205, #5208, #5209, #5210, #5232).**
  C# `HostCalls.Defer` returned `void` and now returns the id the host minted as a `string` (`defer-<step>`); this is binary-incompatible, and a
  method-group conversion of `Defer` to `Action` no longer compiles. C# `ContinueAsNew` never returned and now returns once the host accepts it,
  as Go and Python do, so code after the call runs until the next host call that starts new work (which the host refuses with the stop word) or the workflow's return.
  C# `CallWithHeartbeat` and `RetryPolicy` no longer refuse a heartbeat interval below 1 ms or `MaxAttempts < 1` in the SDK: the host answers
  with its code-4 refusal, surfaced as a `CleatCallException`. A negative retry interval or a negative or non-finite coefficient is still
  refused in the SDK. C# gains `WaitForEvent` and `WaitForEventMs`. Java `CleatResult` carries the host's call-error code (`getErrorCode()`,
  `isRetryable()`), and `equals` now compares it. Java gains `cleatCallWithRetry(service, operation, requestJSON, policy)`, which sends the
  request text as given, `pollCancellationWithReason()`, and `interruptRequested()`.
