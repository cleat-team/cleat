---
section: fixed
---
- **TypeScript `ctx.callHeartbeat` and `ctx.callRetry` refused invalid arguments before the host was asked (cleat#5216).** A zero or negative heartbeat interval threw a `TypeError`, and `maxAttempts` below 1 threw one too (and the plugin refused a negative interval or count of its own), where the host answers code 4 and dispatches nothing. The SDK and the plugin no longer check those numbers: the call rejects with a `CleatError` carrying code 4. A non-finite heartbeat interval is still a `TypeError`, because it has no integer form to send.
