---
section: fixed
---
- **The Go SDK's `WaitForEvent` did not handle an update that was already pending when the workflow called it (cleat#4539, partly fixed).**
  `WaitForEvent`, and `PluginFunc.WaitFor` and the webhook wait that go through it, did not dispatch updates before the call,
  so an update sent before the call was not handled until the wait returned. It is now handled before the claim, as
  `AwaitSignals` already did.
  On a worker, an update that arrives while the run is inside `WaitForEvent` is still handled only when the wait returns, and cleat#4539 stays open for that.
