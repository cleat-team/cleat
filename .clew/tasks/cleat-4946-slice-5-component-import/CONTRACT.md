# Contract: cleat#4946 slice 5 — the component reader and the wit: mapping

The base is current `develop`. The PR targets `develop`.

## Files

- `wasm/` (the component import reader), `contract/` (the registry's `wit:` field and the R8/R8b guards' tests), the registry data file slice 1 added, `python-sdk/wit/cleat.wit` only if a mapping shows the source is wrong (say so), one changelog fragment.
- **Not** the admission path, the pool record, the claim-time check, `migrations/`, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the reader's refusals against `StrictImportList`'s, and the R8/R8b guards against a deliberately broken WIT copy; labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4946`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the reader's grammar and refusals; the `wit:` table (measured, with the measurement command); each guard's red-before; what remains underivable; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
