# Contract: cleat#4878 S3 — the deploy target interface

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat/` (the deploy path and its tests); `docs/reference/cli.md` only if a printed message would otherwise go stale (it should not change).
- **Not**: the HTTP target (`--worker-url`/`CLEAT_API`), MySQL/SQL Server store paths, `engine/**`, `cmd/cleat-worker/**`, `protocol/**`, migrations, workflows.

## Behaviour

- Today's `cleat deploy --db` behaviour, messages and exit codes are unchanged; existing tests stay green and the rendered text is pinned by a test.
- The extracted types are the interface S4/S5 use; no path that changes behaviour.
- Selection and validation refusals follow §5/§6 and name the offending option or value.

## Safety

- Shared machine: no prune, no `go clean -cache`/`-modcache`; never touch the dogfood box or containers not this task's; never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing.** A reviewer checks that today's deploy output is unchanged, the seam matches the design, and no S4/S5 scope crept in.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: types/seam; selection/validation tests and red-before; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: `no-changelog: refactor, no behaviour change`.
