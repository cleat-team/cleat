---
section: fixed
---
- **An update that arrived while a Java workflow was inside `waitForEvent`/`waitForEventMs` was not handled until the wait returned (cleat#4539, the Java half).** The SDK
  now handles it at the wake that follows the update, and the wait goes on to its **original deadline**: an interrupted wait is not extended. An update that is pending at
  the moment a slice expires is handled at that wake too on a worker of this release (see the entry for cleat#4539, part 2; the engine's check F, MEASURED in cleat#4746 with a Go and a cgo guest; READ, not measured, for Java: cleat#4745 has no test of it). The held-run exception that the
  Go entry names does not arise for Java, because the worker does not hold Java runs in memory. The Python SDK is unchanged by it; each other SDK's half is its own entry.
