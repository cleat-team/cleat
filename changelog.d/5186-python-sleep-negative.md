---
section: fixed
---
- **Python `sleep(-1)` and `sleep_ms(-5000)` completed at once instead of trapping (cleat#5186).** `HostCalls.sleep_ms` handed a negative duration to the WIT `u64` `durable-sleep` import unchanged, where componentize-py raised an uncatchable `OverflowError` that ended the whole run (read from the issue's measurement, not re-measured). The duration is now clamped to 0 at the one place the SDK hands it to the host, as the waits already did, and the host completes a 0-ms sleep at once.
