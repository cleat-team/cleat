---
section: added
---
- **A notifications webhook delivery signed only its body, so a captured delivery stayed valid forever; it now also carries the time of the attempt and a signature over it (clew#1356 F-4).** Every delivery attempt, retries and redeliveries included, now sends `X-Webhook-Timestamp` (Unix seconds) and `X-Webhook-Signature-V2`, the HMAC-SHA256 of `<timestamp>.<body>`, so a receiver can refuse a replay with a freshness window. `X-Webhook-Signature` is unchanged and existing receivers keep working; see "Refuse replays" in `docs/how-to/use-plugins.md`.
