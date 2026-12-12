# Contract: cleat#4973 — the table-import parse

The base is current `develop`. The PR targets `develop`.

## Files

- `wasm/scan_strict.go`, `wasm/scan_strict_test.go`, and one changelog fragment under `changelog.d/`.
- **Not** any other source, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.
- `wasm-tools` may be used read-only to validate a fixture if it is installed; it is not required — the fixture bytes and their provenance are in TASK.md.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against the issue and labels what it could not settle as UNMEASURED. A reviewer does not re-derive the WASM encoding from memory; the issue's citation and the `wasm-tools` output are the evidence.

## Other

- **`Closes #4973`** on a line of its own. READY, not a draft.
- The body carries: the encoding fact with its citation, the red-before (the new tests fail at `49e2e0a5`), the fixture bytes the issue recorded, the changelog decision, Deviations (or "none"), Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
