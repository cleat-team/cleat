# Contract: cleat#5034 — runner-smoke workflow

The base is current `develop`. The PR targets `develop`.

## Files

- `.github/workflows/runner-smoke.yml` only.
- **Not**: any existing workflow, `tiers.yaml`, required checks, or branch protection.

## Triggers

- `workflow_dispatch` only (with a `runner` input). A guard that requires `merge_group` on a workflow must not apply to a dispatch-only one — verify with the repo's guard scripts, do not assume.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- The compose step creates and removes its own project directory under `$RUNNER_TEMP`; leave nothing behind.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the triggers, the pins (any image by digest), and that the job cannot be made required.

## Other

- **`Closes #5034`** on its own line. READY, not a draft.
- **Time:** 60-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
