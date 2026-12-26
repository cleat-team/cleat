---
section: added
---
- **`CLEAT_DEBUG_TIMING` now reports how long the worker's history load took (cleat#5172).** The `loaded history events` line carried only the event count;
  it now also carries `elapsed_ms`, the time of the one `LoadEventHistory` call, as a float in milliseconds at microsecond resolution (the store read is
  sub-millisecond for short histories, so an integer would have logged 0). With the flag off the worker does the same work as before and reads no clock.
