---
section: fixed
---
- **An update that arrived while a TypeScript workflow was inside `ctx.waitForEvent` was not handled until the wait returned (cleat#4539, the TypeScript half).** The SDK now handles it at the
  wake that follows the update, and the wait goes on to its **original deadline**: an interrupted wait is not extended. The resumed wait is made only after the update's handler has returned, so
  that a further update can interrupt it too (MEASURED by the TypeScript end-to-end tests). Three limits, each stated in the method's documentation: a wait resumed after a handler that itself
  suspends on a durable call (`sleep`, a promise) is made after that handler finishes, so its duration can pass its deadline (UNMEASURED; the timeout is still reported); two waits outstanding at
  once take turns, so the second ends when the first returns if its own deadline is earlier; and a wait started by code that is not inside an update handler, while that handler's update is still
  open, is not interrupted and the next update is handled when it returns. On a worker of this release, an update that is pending at the moment a slice expires, or that is pending when a wait
  starts, is handled at that wake too (the engine's check, cleat#4746; MEASURED with this SDK for a wait started inside a running update drain, by the TypeScript end-to-end test; READ, not measured, for slice expiry). **Upgrade workers before deploying
  workflows built with this SDK:** the runtime plugin now imports `cleat_wait_for_event_resumable`, and a worker that lacks it fails to instantiate the module. A TypeScript workflow built before this
  release keeps the old behaviour on a worker of this release. The Python SDK is unchanged by it; each other SDK's half is its own entry.
