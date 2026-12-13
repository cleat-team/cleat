# Contract: cleat#4941 — the engine surface classification

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/reference/engine-surface.md` (new), the page that carries #4882's statement (a link line), one changelog policy line.
- **Not** any `.go` file that changes an exported symbol, tests, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- Read the tree; run only `go doc`, `go list` and `grep`. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer re-runs the page's own commands for one bucket and checks ten classifications against the code; labels anything unsettled UNMEASURED.

## Other

- **`Closes #4941`**, **`Refs #4930`**, **`Refs #4882`** on their own lines. READY, not a draft.
- The body carries: the three buckets and their sizes; the commands and their output totals; where the page is linked from; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
