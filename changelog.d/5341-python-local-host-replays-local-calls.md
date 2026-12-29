---
section: fixed
---
- **The Python SDK's `LocalHostCalls` consumes its recorded local calls on replay (cleat#5341).** `now`, `random`, `current_workflow_id`, `current_run_id`, `version` and `min_version` were recorded but had no replay branch, so a recorded workflow that read the clock either side of a `sleep_ms` failed its replay with `Replay mismatch at cursor 0: expected 'sleep_ms', got 'now'`, and `uuid` left its `current_workflow_id` entry unconsumed the same way. Replay now returns the recorded value for each. A replay that reads one of them where the log has no such entry now raises a replay mismatch; it used to return the replay host's own value.
