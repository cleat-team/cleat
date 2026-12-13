cleat#4940: record the owner's decision — plugins are OS drivers; their Go API is non-contract, the host-call surface is the contract

**Scope, first line: documentation and doc comments. Record a decision; no code, no redesign.**

## The decision (owner, 2026-12-13)

- **Plugins are part of the OS, like device drivers in the Linux kernel.** The Go-level plugin API — `plugin.PluginDB` taking SQL text, `plugin.Migration`'s `Up/UpMySQL/UpMSSQL` strings, `DatabaseAccess`'s table levels, the host helpers — is **internal-by-intent and non-contract**. No stability promise; not a third-party extension point.
- **The contract is what a workflow sees:** each plugin's host-call surface (its ABI/WIT entry, arguments, durability/idempotency/error semantics) is the same in base cleat and enterprise cleat; a workflow cannot tell which driver implements `llm.generate` or `blobstore.put`.
- **Enterprise cleat:** porting drivers is an engineering compromise made then; the project expects plugin code to be small relative to user workflow code, so it is a minor issue. **No store-neutral redesign now.**

## For this task

1. **The contributor plugin guide** (`docs/contributor/plugins/plugin-developer-guide.md` or the page that carries the plugin API): a short section in the decision's own voice — the driver model, what is contract (the host-call surface, pointing at `ABI.md`/WIT), what is not (the Go API), and that plugin code is in-tree.
2. **Doc comments**: `plugin.PluginDB`, `plugin.Migration`, `DatabaseAccess` and `plugin/plugin.go`'s package comment each carry a one-line non-contract statement pointing at the guide's section.
3. **The other docs that present plugins as an extension point:** find them (`grep -rn "plugin author" docs/` and the pages #4879's design touched), and correct the audience claim to "in-tree drivers"; say which pages changed.
4. Do not change any code, type, signature or behaviour. Do not touch `pluginapi/`'s alias.

## Acceptance

- The guide section and the package/type comments say the same thing, in their own words.
- `scripts/check-doc-consistency.sh` and the doc guards green; no page still promises a stable third-party plugin API.
- `Closes #4940`, `Refs #4930`, `Refs #4941`, `Refs #4879`. `no-changelog: docs only` with the policy line.
- When the engine-surface classification (#4941) lands (or if it has), `plugin.PluginDB`/`Migration` must carry the **internal-by-intent** class there; if #4941 already merged with another class, file the one-line correction as a comment on that PR's issue — do not edit `docs/reference/engine-surface.md` in this task if #4941 is still in flight.

CONTRACT.md is binding and wins where this file and it disagree.
