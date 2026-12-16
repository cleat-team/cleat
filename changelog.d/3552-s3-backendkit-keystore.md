---
section: added
---
- **BackendKit can provision a tenant and settle its first API key across retries (cleat#3552).** Supply a durable `KeyStore` and a deadline to `Provisioner.EnsureAndConfirm`. The helper stores a provisional key before confirming it and reloads the record after a tenant credential is refused, so a stale replica can pick up a replacement key. The tenant key probe and retirement requests send a W3C `traceparent` when the caller supplies a trace in the context.
