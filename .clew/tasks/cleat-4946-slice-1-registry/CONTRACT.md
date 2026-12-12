# Contract: cleat#4946 slice 1 — the capability registry, loader and served route

The base is current `develop`. The PR targets `develop`.

## Files

- A new `contract/` package (YAML + Go, embedded), the admin route and its wire type in the HTTP API, `deploy/capabilities/database.yaml`, guard tests/scripts, the changelog fragment.
- **Not** `.github/workflows/` (STOP and report if a workflow edit seems required), not `engine/` behaviour, not migrations, not the pin, not `deploy/` beyond the capabilities file.

## Decisions already taken (do not re-open)

- O1 all workflow-facing ids mandatory; no `requirement` field.
- O2 limits are operator-contract data; no `limit.*` ids.
- O3 `contract/capabilities.yaml` + Go package beside it; `go:embed`.
- O4 `GET /api/admin/capabilities`, field `deployment_tier`, and the other names as the design proposes.
- O6 `unavailable` means the file form's `only` excludes this process's shape — "not granted", not "not implemented"; the change-feed variance is recorded with the shrink-only baseline and judged in #4939.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check the DISK-LOW flag before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- Start only the DB the route/store tests need, remove your own; kill by pid only.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against the design and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4946`** and **`Refs #4930`** on their own lines (this is one slice; it does not close the design issue). READY, not a draft.
- The body carries: the registry's row count and how each closure was checked; every mutation's red-before; the route's json shape; the qualifier baseline; Deviations (or "none"); Not done; a changelog fragment.
- **Time:** 240-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path. **Merge is by the agent.**
