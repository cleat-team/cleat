# Contract: cleat#4882 — the engine's no-stability statement

The base is current `develop`. The PR targets `develop`.

## Files

- `engine/doc.go` (new) or the package's existing doc comment; `CONTRIBUTING.md` or `README.md` (one of them — say which); `docs/reference/sdk-api.md` and/or `ARCHITECTURE.md` only where they present the engine as a library; optionally one generated list file.
- **Not** any `.go` file that changes behaviour or the exported set, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md` (beyond the one fragment policy line if the repo requires it).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the three statements against each other and against `ABI.md`/the SDK docs, and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4882`** on its own line; `Refs #4930`. READY, not a draft.
- The body carries: the files changed and which doc was chosen with the reason; the generated-list method (if any); the changelog decision; Deviations (or "none"); Not done.
- **Time:** 60-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
