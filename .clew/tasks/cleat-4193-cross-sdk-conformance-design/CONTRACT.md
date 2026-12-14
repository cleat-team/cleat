# Contract: cleat#4193 — the cross-SDK conformance suite design

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/cross-sdk-conformance.md` (new), and only that doc.
- **Not**: code, tests, SDKs, `.github/workflows/**`, `tests/csharp/**` (read only), other design docs.

## Safety

- Read the tree; run nothing heavy. Never read, print or copy a credential; never touch the dogfood box or others' containers.

## Review phases

**Review phases read and think; they run nothing.** A reviewer checks each cited `file:line`, that the case model covers the host-call contract's dimensions, and that the slice table is executable.

## Other

- **`Refs #4193`, `Refs #4185`** on their own lines. READY, not a draft.
- The body carries: the summary; what was read/measured; Deviations (or "none"); Not done. `no-changelog: docs only`.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
