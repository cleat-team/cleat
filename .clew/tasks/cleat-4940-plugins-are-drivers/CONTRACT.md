# Contract: cleat#4940 — the driver-model decision, recorded

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/contributor/plugins/plugin-developer-guide.md` (or the page carrying the plugin API), the package comment and the three type comments in `plugin/`, any other doc that calls plugins a third-party extension point, one changelog policy line.
- **Not** any code, signature or type change; `pluginapi/`; `.github/workflows/`; `deploy/`; the pin; `CHANGELOG.md`.

## Safety

- Docs and comments only; nothing is run. Never read, print or copy a credential.
- Never touch the dogfood box or any container. This machine is shared: no prunes.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the guide section against the owner's three bullets and checks no page still promises a stable plugin API; labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4940`**, **`Refs #4930`**, **`Refs #4941`**, **`Refs #4879`** on their own lines. READY, not a draft.
- The body carries: the section text; the pages corrected with a one-line reason each; the guard results; Deviations (or "none"); Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
