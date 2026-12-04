---
section: fixed
---
- **An update that arrived while a Go workflow was inside `WaitForEvent` was not handled until the wait returned (cleat#4539, part 1).** The wait is a host loop of
  claim and slice, and the SDK's update poll sat in front of the first claim, so on a worker an update sent during a wait of minutes or days waited for the whole
  wait. At the wake that follows the update the host now tells the SDK that an update is pending, the SDK handles it (the handler runs and the caller's promise
  resolves), and the wait goes on to its **original deadline**: an interrupted wait is not extended. This is for Go guests only; the Python SDK is unchanged by it (each other SDK's half is its own entry). One pending when a slice expires is handled at that wake too (see the entry for cleat#4539, part 2); on a run the worker holds in memory, one that arrives during a held slice used to be handled only at that slice's end, up to one slice late (MEASURED, cleat#4749); that is fixed (cleat#4750, see that entry).
