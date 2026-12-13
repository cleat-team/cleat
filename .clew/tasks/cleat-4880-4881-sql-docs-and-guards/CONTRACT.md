# Contract: cleat#4880 + #4881 — operator-doc SQL, classified and guarded

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/operations/*`, `docs/reference/workflow-lifecycle.md` and any other non-contributor doc carrying a statement against an engine-owned table; the two guard tests (in the repo's documentation-guard idiom) and their allowlist/baseline files; one changelog fragment or the policy line.
- **Not** engine behaviour, `plugin/` type definitions (guard 2 reads them), `migrations/`, `.github/workflows/` unless a guard genuinely needs a path entry (say so), `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create. Tests start their own processes only.
- Never touch the dogfood box or any container. Never read, print or copy a credential.
- The classification edits prose; it runs no SQL against any database.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the classification table against the guard patterns — every labelled block the guard accepts, every unlabelled one it rejects — and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4880`** and **`Closes #4881`** on their own lines. READY, not a draft.
- The body carries: the classification (site → class → action); the label's exact text; guard 1's and guard 2's red-before and final green; the allowlist's initial contents and shrink-only rule; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
