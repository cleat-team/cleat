# Contract: cleat#4883 — the black-box contract suite

The base is current `develop`. The PR targets `develop`.

## Files

- A new test package (own directory, e.g. `contractsuite/` or under `tests/` — follow the repo's naming), its fixtures and workflows (built with the SDKs), the skip-ledger additions, one changelog fragment.
- **Not** engine, worker or SDK behaviour, `migrations/`, `.github/workflows/` unless a per-dialect job genuinely needs a path entry (say so), `deploy/`, the pin, or `CHANGELOG.md`.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Databases run in this task's own containers only; never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads each scenario's assertions for observability (no table or column named) and the skip ledger for silent skips; labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4883`**, **`Refs #4930`**, **`Refs #4877`** on their own lines. READY, not a draft.
- The body carries: the scenario table (what each asserts, which dialect runs it, any ledger line); the no-engine proof; the not-covered list; Deviations (or "none"); Not done.
- **Time:** 240-minute limit (it is an L). Report at the cap if unfinished rather than overrunning.
- **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
