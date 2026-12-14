# Contract: cleat#4183 — the defer-suspension rule, decided once and pinned

The base is current `develop`. The PR targets `develop`.

## Files

- `packages/cleat-ts/DIVERGENCES.md`, the SDK contract text that states defer semantics, the TypeScript bindings' `guarded()` path or its equivalent, and one fixture run across the SDKs (its home directory is a decision — say which and why).
- **Not**: D1's poll path (#4182), `tiers.yaml`, the workflow engine's defer scheduling unless the decision requires it (then say so and keep it minimal).

## The decision

- Every SDK named, with what it does today measured by fixture, not read from prose. The rule stated normatively in the docs.
- The fixture suspends inside a defer body and asserts the chosen behaviour; it runs wherever each SDK's tests already run.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each SDK's "today" claim against its fixture output and the rule's text against the fixtures that pin it.

## Other

- **`Refs #4183`** on its own line. READY, not a draft.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
