---
section: added
---
- **`--encryption-key-file-retired` keeps rows sealed under keys retired by earlier rotations readable (cleat#4843).** Before this, a worker held the current payload key and at most one previous key, so two rotations inside `domain_retention_days` left the oldest sealed rows unreadable, including audit-log `record_event` details, which are never re-sealed. The flag names a manifest of `<version> <key-file>` lines; every key in it is open-only (it opens what it sealed and never seals), is validated at start with an error naming the manifest line, and is re-read on SIGHUP. Unset, behaviour is unchanged. See `docs/how-to/rotate-payload-encryption-key.md`.
