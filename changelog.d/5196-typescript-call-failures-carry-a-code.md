---
section: fixed
---
- **A failed TypeScript `ctx.call`, `ctx.callRaw`, `ctx.callHeartbeat` or `ctx.callRetry` carried only message text (cleat#5196).** The JS plugin's envelope held the failure's message and nothing else, so `CleatError` had no `code` and no `retryable`, where Go and Python expose both. The plugin now answers `{"err":...,"code":<n>}` for those three bindings, `CleatError` has `code` (the host's call-error code, 0 included) and `retryable` (true for codes 1 and 2, as in Go and Python), and a failure that has no host code (every other binding's) is exactly the text-only error it was. The cleat-sdk crate gained three `#[doc(hidden)]` functions the plugin uses to keep the code; the Rust SDK's own methods are unchanged.
