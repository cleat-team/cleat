# Contract: cleat#5050 — carry a WaitForEvent's remaining deadline across the event-cap continue-as-new

The base is current `develop`. The PR targets `develop`.

## Files

- `engine/` (the continue-as-new input path in `engine/durablecalls.go`, the wait's timeout handling, their tests), a skip-ledger fragment if a new dialect-gated test needs one, a changelog fragment, and the docs that state how a wait's timeout is counted if they change (`docs/reference/` only).
- **Not**: `migrations/**` (unless a schema change is unavoidable and then it is named in the PR and stays inside `engine/`-owned migrations), `.github/workflows/**`, `deploy/**`, the pin, `testdata/wait-event-compaction/**`.

## Behaviour

- A `WaitForEvent` whose timeout spans one or more event-cap continue-as-new runs still times out at its original deadline (the successor resumes the remaining time, not a fresh full timeout).
- A wait whose timeout ends before the cap is unchanged.
- A run with no carried deadline behaves as today.
- No change to compaction, re-check cap, or quota counting of a held wait.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path; never touch another session's container; never read, print or copy a credential.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks: the deadline is carried by the successor input and not by a timing guess; the red-before holds; the boundary and no-deadline cases; the dialect paths share the change; no compaction or quota change slipped in.

## Other

- **`Refs #5050`, `Refs #3806`** on their own lines. READY, not a draft.
- The body carries: the representation and why; tests and red-before; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if operator-visible, else `no-changelog: <reason>`.
