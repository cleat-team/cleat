# Contract: #4995 fix — one `jsonRequestBody`

The base is `feature/cleat-4877c3-core-admin-wire` merged with current `develop`. The PR is the existing **#4995**; do not open another.

## Files

- `cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/routes_workflows.go` and only the c3 files whose call sites need the surviving signature; the merge of `develop` into the branch.
- **Not** other source, `.github/workflows/`, `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the merged-tree diff and confirms by reading that one decl survives and every call compiles against it; labels anything unsettled UNMEASURED.

## Other

- **`Refs #4995`, `Refs #4877`** on their own lines; no `Closes` (the parent tracker stays open).
- The body carries: the collision, the surviving helper and why, the call-site count changed, the merged-tree `go build`/`go vet` output, Deviations (or "none"); the changelog line.
- **Time:** 60-minute limit. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
