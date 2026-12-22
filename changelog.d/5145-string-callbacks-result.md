---
section: changed
---
- **Breaking: `durable-poll-update` and `set-scope` return `result<string, call-failure>` on the component path, and Python and C# components built before 0.8.0 are refused at those calls (cleat#5145).**
  Both WIT imports were `-> string`, which had no case for a stop or a failure: a poll or a set-scope refused in a defer segment
  arrived as the empty string, which a poll reads as "nothing pending" and a set-scope as "no previous scope", so the guest ran on
  past a call the host had refused. A component built against the old signature is refused at the call, by name, before the host
  runs; rebuild the workflow with the 0.8.0 SDK or later. In Python, `poll_update` and `set_scope` now raise `SuspendSentinel` for a
  stop and `CleatCallError` (a `CleatCallPermanentError` for a bad name) for a refusal; `set_scope` leaves its local scope prefix
  alone when it raises. A `set_scope` store failure or replay divergence used to return `""` or the divergence text as the previous
  scope and now raises; the run still suspends on a store failure. In C#, `PollUpdate` and `SetScope` throw `CleatSuspendException`
  and `CleatCallException` instead of leaking a raw `WitException`. The core ABI, and the Go, Rust, Java and TypeScript SDKs, are
  unchanged. `set-scope`'s previous scope is the host's own `vo:{type}:{key}:` spelling; the WIT comment that called it JSON was wrong.
