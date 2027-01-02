---
section: fixed
---
- **A write-ahead-intent call whose completion failed after dispatch no longer let the guest carry on (cleat#5405).** When `CompleteCallIntent`
  failed after the call had been dispatched, the guest got an error for that call and then went on to its next call with the outcome not
  durable, because only `recordEvent` set the failure that stops a session at its next fresh call (cleat#4160) and this path does not go
  through it (measured 2027-01-01 on a stub store: the next call ran, `go test ./engine -run
  TestAFailedCallIntentCompletionStopsTheGuest -count=1 -v`). It now stops the session at the next fresh call and suspends the run, and counts
  toward the worker's consecutive event-write-failure bound. A lost fence and a hard stop are not counted.
