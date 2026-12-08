---
section: fixed
---
- **A virtual-object scope cleared by the first call after a workflow resumed was never released (cleat#4704).** While a resumed run was
  still replaying, `SetScope("", "")` forgot the held concurrency key without releasing it, so another workflow wanting the same object
  waited until the run ended or the key's 24-hour TTL expired. A clear at the replay frontier now releases the key; a clear behind it still
  only forgets, since the segment that recorded it already released it.
