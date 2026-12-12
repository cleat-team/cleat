# Contract: cleat#4877 — the whole-API OpenAPI document

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/openapi.go`, the route enumeration it is generated from (in `cmd/cleat-worker/`), `docs/` where the document is described, tests, `.github/workflows/openapi-client.yml` (to exercise one non-start route), and one changelog fragment.
- **Not** any route's behaviour or response, `migrations/`, `deploy/`, the cleat pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Tests start their own processes only. Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against the issue's list and the router, and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4877`** on its own line; `Refs #4930`, `Refs #4883`.
- The body carries: the route inventory (count, and how it was derived from the router); the admin-route decision with its reason; the drift guard's red-before; the generated-client run against a non-start route; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
