---
section: fixed
---
- **A Go guest refused on a send, a scheduled invocation or a signal now unwinds instead of running on (cleat#4193).** `DurableSend`,
  `ScheduleInvoke` and `SignalWorkflow` decoded the host's result without testing bit 31 first, so the engine's suspend sentinel arrived as
  `errCode 0x80000000`, the guest reported an ordinary error and carried on to do the work the defer segment exists to prevent. All three now
  prefix the sentinel test through `withSuspendCheck`, as `ResolvePromise`, `RejectPromise` and `RunDetached` already did.
