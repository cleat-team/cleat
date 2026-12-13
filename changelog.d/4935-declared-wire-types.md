---
section: upgrade
---
- **Plugin dependency refusals now use snake_case keys (cleat#4935).** The
  deploy and library install HTTP 422 responses send `name`, `constraint`,
  and `declared_by` in `missing_plugins` entries. Upgrade backendkit with
  the worker so library install errors continue to populate `DeclaredBy`.
  Run, history, promise, schedule, library install and plugin discovery
  success responses use declared types with their existing fields.
