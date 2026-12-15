# Contract: cleat#4647 — ordering a listing by a published state key (design)

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/design/order-by-state-key.md` (new), and only that doc.
- **Not** code, tests, migrations, `docs/reference/cli.md`, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Scope

- Design only: the `order_by=state.<key>` contract, the indexable-sort options priced against the issue's measurements, the four open questions, one recommendation, and slices. No implementation.
- This machine is shared: read the tree; if a measurement is needed, use only containers this task starts (loopback ephemeral ports, `docker rm -f -v` on every exit path), never touch another session's container, never run `go clean -cache`/`-modcache` or any prune. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the cited `file:line`, that every "today" claim is read from the tree, that the issue's numbers are attributed, and that the recommendation answers the four questions and the two correctness findings.

## Other

- **`Refs #4647`, `Refs #4541`** on their own lines (both stay open). READY, not a draft.
- The body carries: the contract, options table, recommendation, slice table, `no-changelog: docs only`, Deviations (or "none"), Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
