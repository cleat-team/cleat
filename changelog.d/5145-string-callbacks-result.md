---
section: upgrade
---
- **Breaking: `durable-poll-update` and `set-scope` return `result<string, call-failure>` on the component path; rebuild Python and C# workflows built before 0.8.0, and drain runs in flight, before upgrading a worker (cleat#5145).**
  Both WIT imports were `-> string`, which had no case for a stop or a failure: a poll or a set-scope refused in a defer segment
  arrived as the empty string, which a poll reads as "nothing pending" and a set-scope as "no previous scope", so the guest ran on
  past a call the host had refused. A component built against the old signature is refused at the call, by name, before the host
  runs. This reaches more workflows than `durable-poll-update` itself: the 0.7.1 Python and C# SDKs call `durable-poll-update`
  before every sleep and await (six dispatch points in the Python SDK; C# `Sleep`, `AwaitPromise`, `AwaitChild` and
  `AwaitSignals`), so any Python or C# workflow built before 0.8.0 that sleeps or awaits — not only one that calls `poll_update`
  or `set_scope` directly — is refused at its first wait. That includes a run in flight whose old module bytes replay on an
  upgraded worker: rebuild the workflow with the 0.8.0 SDK or later, and let in-flight runs finish (or drain them) before
  upgrading the workers that run them. In Python, `poll_update` and `set_scope` now raise `SuspendSentinel` for a stop and
  `CleatCallError` (a `CleatCallPermanentError` for a bad name) for a refusal; `set_scope` leaves its local scope prefix alone
  when it raises. A `set_scope` store failure or replay divergence used to return `""` or the divergence text as the previous
  scope and now raises; the run still suspends on a store failure. In C#, `PollUpdate` and `SetScope` throw
  `CleatSuspendException` and `CleatCallException` instead of leaking a raw `WitException`. The core ABI, and the Go, Rust,
  Java and TypeScript SDKs, are unchanged. `set-scope`'s previous scope is the host's own `vo:{type}:{key}:` spelling; the
  WIT comment that called it JSON was wrong.
