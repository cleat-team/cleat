---
section: fixed
---
- **`wait_for_event` reports a replay divergence as the divergence (cleat#4368).** A workflow whose history no longer matched its code, replayed through a wait, was told the awaited function's output was "not claim-shaped", with the divergence behind that sentence; and a divergence at the wait itself was not reported at all, the loop read it as an expired wait and went round again, so the next claim was served from whatever record came next. Both now return the divergence (`replay divergence at step N: ...`) as the call's error, as every other durable call does. A replayed wake no longer logs a `host call output truncated needed=13 capacity=0` warning.
