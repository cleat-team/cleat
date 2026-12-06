---
section: added
---
- **Added typed storage plugin wrappers to the Python, Rust and Java SDKs (cleat#4518).**
  READ (`python-sdk/cleat_sdk/plugins.py`, `crates/cleat-sdk/src/plugins.rs`,
  `crates/cleat-java/src/main/java/cleat/Plugins.java`): the wrappers cover key-value
  get/list/put/delete and event read/append, including pagination, oversized-response
  metadata and conditional-write results. Rust and Java also gained an audit-event wrapper.
  READ (the plugin-wrapper census in `cmd/cleat-worker`): all three SDKs are checked
  against registered plugin functions in both directions with shrink-only baselines.
