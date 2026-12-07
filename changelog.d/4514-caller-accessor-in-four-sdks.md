---
section: added
---
- **The Rust, Java, TypeScript and C# SDKs can read who sent the update a handler is serving (cleat#4514).** Rust `h.update_caller()` returns `Option<(subject, document)>`, Java `h.updateCaller()` returns a `HostCalls.UpdateCaller` or `null`, TypeScript `ctx.updateCaller()` returns `{ subject, document }` or `null`, and C# `h.UpdateCaller()` returns `(Subject, Document)?`, each the same as Go's `UpdateCaller()` and Python's `update_caller()`. It is available inside the handler and its validator and is empty outside them. The subject is the name the edge attributed to the sender and is **not a verified end user**. The document is the caller's JSON text exactly as delivered, and a replay hands the handler what the original run saw. No host call or ABI change.
