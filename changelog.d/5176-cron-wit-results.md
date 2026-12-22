---
section: upgrade
---
- **Breaking: `durable-delete-cron` returns `result<_, call-failure>` and `durable-list-crons` returns `result<string, call-failure>` on the component path; rebuild Python and C# workflows built before 0.8.0 that call `delete_cron`/`DeleteCron` or `list_crons`/`ListCrons` (cleat#5176, cleat#5177).**
  `durable-delete-cron` had no return value, so a delete the host failed or refused in a defer segment reached no guest: the call
  returned normally and the guest ran on past it. `durable-list-crons` was `-> string`, so a store failure (or no workflow store) arrived
  as a successful string holding the message. A component built against either old signature is refused at that call, by name, before
  the host runs it (unlike `durable-poll-update`, neither call is made by the SDK on the guest's behalf, so only a workflow that calls
  `delete_cron` or `list_crons` is affected); rebuild it with the 0.8.0 SDK or later, and let in-flight runs that replay such a call
  finish before upgrading the workers that run them. In Python, `delete_cron` returns `None` and now raises `SuspendSentinel` for a
  stop and `CleatCallError` for a store failure, and a delete of an id that is not a valid name raises `CleatCallPermanentError` (code
  4) where it used to trap the instance; `list_crons` raises `CleatCallError` with the host's message where it used to try to parse
  that message as JSON. In C#, `DeleteCron` and `ListCrons` throw `CleatSuspendException` and `CleatCallException` instead of leaking a
  raw `WitException`. The core ABI, and the Go, Rust, Java and TypeScript SDKs, are unchanged.
