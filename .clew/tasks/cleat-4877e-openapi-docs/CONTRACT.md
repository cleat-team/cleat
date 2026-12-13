# Contract: cleat#4877e — the OpenAPI reference page

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/reference/openapi.md` (new), `docs/operations/admin-api.md`, any doc corrected under item 3, one changelog policy line.
- **Not** code, tests, `docs/design/` beyond a date correction, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- Docs only; `curl` a local read of the document is allowed, nothing is run against the box. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the page's claims against `cmd/cleat-worker/openapi*.go` and the admin page's remaining prose against the document's paths; labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4877`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the page's outline; what was retired from admin-api.md with a one-line reason each; the claims checked; Deviations (or "none"); Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
