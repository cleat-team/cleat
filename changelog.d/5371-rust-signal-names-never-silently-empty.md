---
section: fixed
---
- **The Rust SDK's `await_signals`, `wait_for_event` and `wait_for_event_resumable` (and the coded twins the JS plugin bridge calls) no longer carry a fallback that waited on no signals (cleat#5371).** Five call sites encoded the caller's signal names with `serde_json::to_string(..)` and, on a serialization error, wrote a warning to guest stderr and waited on `[]` instead of the caller's list. The error could not occur for `&[&str]`, so no behaviour changed on the wire; the names are now encoded by one function with no failure path, which `signal_names_tests` pins byte for byte against `serde_json` (quotes, backslashes, control characters and non-ASCII).
