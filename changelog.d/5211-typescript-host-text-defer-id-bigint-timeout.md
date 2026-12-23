---
section: fixed
---
- **The TypeScript SDK (unsupported, `tiers.yaml`) returned only decoded values where Go and Python return the host's text, resolved `ctx.defer` with nothing, and clamped a wait to 2^53-1 ms (cleat#5211, cleat#5213, cleat#5214).** `waitForSignal`, `awaitPromise`, `awaitAll`, `awaitAny`, `pollChild` and `listCrons` now also give the host's text byte for byte beside the decoded value (`payloadText`, `valueText`, `inputText`), and `setScope` resolves with the previous scope's `text`; each decoded field is unchanged. `ctx.defer` resolves with the host's id (`defer-<step>`). `waitForSignal` and `awaitPromise` accept a `bigint` timeout, so the host's largest (`9223372036854775807n`) can be stated; a `number` above 2^53-1 is still sent as 2^53-1.
