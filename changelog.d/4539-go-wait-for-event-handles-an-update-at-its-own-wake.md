---
section: fixed
---
- **An update that arrived while a Go workflow was inside `WaitForEvent` was not handled until the wait returned (cleat#4539, part 1).** The wait is a host loop of
  claim and slice, and the SDK's update poll sat in front of the first claim, so on a worker an update sent during a wait of minutes or days waited for the whole
  wait. At the wake that follows the update the host now tells the SDK that an update is pending, the SDK handles it (the handler runs and the caller's promise
  resolves), and the wait goes on to its **original deadline**: an interrupted wait is not extended. This is for Go guests only; the Java, TypeScript and
  Python SDKs are unchanged by it (the Rust SDK's half is its own entry). An update that is pending at the moment a slice expires, before the next wait is recorded, is still handled only when the wait
  returns, and so is one for a run the worker holds in memory (cleat#4539 stays open for both).
