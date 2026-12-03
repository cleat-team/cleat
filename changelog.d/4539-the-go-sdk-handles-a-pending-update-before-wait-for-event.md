---
section: fixed
---
- **The Go SDK's `WaitForEvent` did not handle an update that was already pending when the workflow called it (cleat#4539, partly fixed).**
  `WaitForEvent`, and `PluginFunc.WaitFor` and the webhook wait that go through it, did not dispatch updates before the call,
  so an update sent before the call was handled only at the next dispatch point after the wait (or rejected, if the run returned first). It is now handled before the claim, as
  `AwaitSignals` already did.
  An update that arrives while the run is inside `WaitForEvent`, or is pending when a slice of the wait expires, is handled at the next wake on a worker of this release. A run the worker holds in memory is not covered by this entry (cleat#4539 stays open for it).
