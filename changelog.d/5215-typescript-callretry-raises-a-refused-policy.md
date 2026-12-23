---
section: changed
---
- **TypeScript `ctx.callRetry` no longer runs a retry policy the host refused (cleat#5215).** When the host declined a policy as too long for the tenant's host-retry budget (call-error 6), the binding fell back to a loop of its own, one attempt per segment, so a call the host had refused ended `ok`, and a refusal that stopped the run was answered to the workflow as an error rather than a suspension. It now rejects with a `CleatError` whose `code` is 6, dispatches nothing, and treats a stop as a suspension, as Go's `DurableCallWithRetry` and Python's `call_with_retry` do. A workflow that relied on a long policy running in the SDK writes the loop with `ctx.sleep` between `ctx.call`s.
