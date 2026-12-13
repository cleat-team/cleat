# Contract: cleat#4938 — the wasmtest harness's SDK types

The base is current `develop`. The PR targets `develop`.

## Files

- `cleat/wasmtest/**` (the SDK module), the SDK docs page that describes the harness, one changelog fragment; `engine/` only if an internal conversion needs a helper (say so in the PR).
- **Not** other SDK packages, `cmd/`, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the exported surface before/after (`go doc -all` output in the PR) and the one contract-pinning test; labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4938`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the before/after exported-surface diff; the new type's fields and why each; the remaining `engine.` references with their non-contract comments; the red-before; the changelog fragment; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
