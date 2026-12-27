---
section: added
---
- **A worker reports how long each held wait was held, and the history each refused or evicted run will be replayed from (cleat#5049).** Three series are added so a real-worker metrics window can be collected: `cleat_resident_hold_duration_seconds` (a histogram by `kind` and `outcome`, the labels of `cleat_resident_parks_total`, observed once per held wait), and `cleat_resident_refused_history_events_total` and `cleat_resident_evicted_history_events_total` (counters of the events in the run's history when it was claimed, by the labels of `cleat_resident_refusals_total` and `cleat_resident_evictions_total`). Admission, refusal and eviction behave as before, existing series are unchanged, and a worker with residency off exports none of them.
