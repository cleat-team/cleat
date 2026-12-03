---
section: fixed
---
- **An update that arrived while a Java workflow was inside `waitForEvent`/`waitForEventMs` was not handled until the wait returned (cleat#4539, the Java half).** The SDK
  now handles it at the wake that follows the update, and the wait goes on to its **original deadline**: an interrupted wait is not extended. An update that is pending at
  the moment a slice expires, before the next wait is recorded, is still handled only when the wait returns (cleat#4539 stays open for that). The held-run exception that the
  Go entry names does not arise for Java, because the worker does not hold Java runs in memory. The Python SDK is unchanged by it; each other SDK's half is its own entry.
