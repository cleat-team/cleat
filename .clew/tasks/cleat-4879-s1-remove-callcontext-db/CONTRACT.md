# Contract: cleat#4879 S1 — remove the raw plugin DB field

The base is current `develop`. The PR targets `develop`.

## Files

- `plugin/host_helpers.go`, `engine/plugin_call_context.go`, `engine/engine.go` (comment only), the `CallContext` literals in `plugins/notifications/**` and `plugins/webhookingest/**` tests, one changelog fragment.
- **Not** `cmd/cleat-worker/` (S2 owns the flags), `plugin/plugin.go`'s `PluginDB` type, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against §2 of the design (its READ and DERIVED rows), and independently greps `plugins/` for `.DB` readers; label anything unsettled UNMEASURED.

## Other

- **`Refs #4879`, `Refs #4930`** (the design issue's slices stay open until the feature releases). READY, not a draft.
- The body carries: the field and every reference removed; the reader search and its empty result; the comment text; the changelog fragment; Deviations (or "none"); Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
