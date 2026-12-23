---
section: fixed
---
- **TypeScript `ctx.callHeartbeat` and `ctx.callRetry` refused invalid arguments before the host was asked (cleat#5216).** A zero or negative heartbeat interval threw a `TypeError`, and `maxAttempts` below 1 threw one too (and the plugin refused a negative retry interval or count of its own), where the host answers code 4 and dispatches nothing. The SDK and the plugin no longer check those numbers: `maxAttempts` below 1 and a non-positive heartbeat interval now reject with a `CleatError` carrying code 4. A negative retry interval is now accepted and its backoff is floored to 1 ms, as in Go and Python (the plugin used to refuse it with a text-only error). A non-finite heartbeat interval is still a `TypeError`, because it has no integer form to send.
