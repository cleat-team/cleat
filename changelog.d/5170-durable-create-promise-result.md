---
section: upgrade
---
- **Python components built before 0.8.0 are refused at `durable-create-promise`, and a C# `CreatePromise` failure now
  raises a catchable exception (cleat#5170).** The WIT import `durable-create-promise` was
  `func(name: string, ttl-ms: u64) -> string`; it is now `-> result<string, call-failure>`, because a `string` had no
  case for a defer-segment stop or a host failure, so on the component path a refusal arrived as an `""` promise id and
  the workflow ran on, and a replay divergence arrived as the divergence message used as the id. Rebuild any Python
  workflow with the 0.8.0 SDK or later: a component built against the old signature is refused at the call, by name,
  before the host runs — its `create_promise` events are not replayed onto a host that would hand it an empty id. The
  C# SDK's `CreatePromise` now translates the failure half into `CleatCallException` (a stop into
  `CleatSuspendException`) instead of letting a raw `WitException` escape, so an existing `catch (CleatCallException)`
  around a create starts catching store refusals it used to miss. **Before upgrading, run the pre-upgrade query**
  `scripts/find-histories-with-a-call-after-a-pending-await.sql`: it now lists `create_promise` too (cleat#4285),
  because a create recorded after a pending child await is refused at replay, and that query is how an operator finds
  those workflows before upgrading.
