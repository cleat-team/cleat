# Contract: cleat#4935 — declared wire types on the developer routes

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/` (the declared types, the handlers that write them, the OpenAPI components), `engine/egress_redaction.go` and `engine/plugin_deps_check.go`'s tags, `cleat/backendkit` if the types are shared, their tests, one changelog fragment.
- **Not** route paths, the engine store's struct definitions (a field is not removed), `migrations/`, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Serial hold — binding

- **This task owns `cmd/cleat-worker`'s response types and the OpenAPI components while it runs.** No other task may edit them beside it.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer diffs each route's before/after field set from the tests and reads the non-contract comments; labels anything unsettled UNMEASURED.

## Other

- **`Closes #4935`**, **`Refs #4930`**, **`Refs #4877`** on their own lines. READY, not a draft.
- The body carries: the per-route before/after field tables; the sharing decision with backendkit; the MissingPlugin key change and its consumer check; each wire test's red-before; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
