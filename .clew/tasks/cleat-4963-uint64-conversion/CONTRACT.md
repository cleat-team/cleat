# Contract: cleat#4963 — the 32-bit conversion

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/process_rss_linux.go`, `cmd/cleat-worker/process_rss_linux_test.go`.
- **Not** any other source, `.github/workflows/`, the pin, or `deploy/`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box or any container. Never read, print or copy a credential.
- Cross-build only (`GOOS/GOARCH`); do not start containers.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the two build outputs and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4963`** on a line of its own. READY, not a draft.
- The body carries: the type facts, the red-before (both 32-bit builds fail), the green after, `lint-go`, and the changelog line.
- **Time:** 60-minute limit. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
