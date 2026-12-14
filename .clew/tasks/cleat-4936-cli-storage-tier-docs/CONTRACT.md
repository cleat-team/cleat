# Contract: cleat#4936 — operator-only commands declared storage-tier-only; library publish routed

The base is current `develop`. The PR targets `develop`.

## Files

- `docs/reference/cli.md` (the storage-tier-only section and the rule line).
- If the route ships: the admin route handler beside its siblings, its wire types, the generated OpenAPI component (`make openapi` or the repo's generator), its tests, and the guard the acceptance asks for.
- **Not**: any behaviour change to an existing command, `cmd/cleat` (#4937's file set), the `cleatctl` connection/policy code, or the plugin/library model.

## The rule, stated once

A command a workflow author needs to ship a workflow must work on every tier; a command that only administers the deployment database is storage-tier-only and documented as such. `library publish` is author-facing.

## Guard

A test that reads the cli.md storage-tier-only list and checks every named command exists in `cmd/cleatctl` (parse subcommands from the dispatch table in `cmd/cleatctl/main.go`). Keep it a plain Go test or extend an existing docs guard; a new script needs a self-test.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks every claim the cli.md section makes against the tree (the command exists; the description matches what it does), and that no route was half-shipped.

## Other

- **`Refs #4936`** on its own line. READY, not a draft.
- The body carries: the rule in one sentence; the command list; the route's shape and its tests if shipped; red-before for the guard; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
