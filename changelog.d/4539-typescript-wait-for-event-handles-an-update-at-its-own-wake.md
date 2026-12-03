---
section: fixed
---
- **An update that arrived while a TypeScript workflow was inside `ctx.waitForEvent` was not handled until the wait returned (cleat#4539, the TypeScript half).** The SDK now handles it at the
  wake that follows the update, and the wait goes on to its **original deadline**: an interrupted wait is not extended. On a worker of this release, an update that is pending at the moment a slice
  expires, or that becomes pending between the entry poll and the first claim, is handled at that wake too (see the entry for cleat#4539, part 2). The held-run exception that the Go entry names does not arise for
  TypeScript, because the worker does not hold JavaScript runs in memory. **Upgrade workers before deploying workflows built with this SDK:** the runtime plugin now imports
  `cleat_wait_for_event_resumable`, and a worker that lacks it fails to instantiate the module. A TypeScript workflow built before this release keeps the old behaviour on a worker of this release.
  The Python SDK is unchanged by it; each other SDK's half is its own entry.
