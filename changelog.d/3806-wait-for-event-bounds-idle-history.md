---
section: fixed
---
- **Long idle `WaitForEvent` calls stop growing their event count and compaction state (cleat#3806).** After the seven backoff slices, the wait parks for the rest of its budget and still wakes on a matching signal. It makes a final claim at expiry. The event-triggers reconciler retries failed signal delivery during the parked wait. For a claim plugin without delivery repair, a lost wake after the backoff can defer the next claim until expiry. A cooperative cancel (preemptive false) is likewise read by a guest polling PollCancellation at the wait's expiry rather than within 300 s; pre-emptive cancel is unaffected.
