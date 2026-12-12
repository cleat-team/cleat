# Contract: cleat#4965 — the capability guard's source validation and extractor vacuity

The base is current `develop`. The PR targets `develop`.

## Files

- `contract/contract.go` and its tests; `scripts/check-capabilities.py` and its self-test fixtures.
- **Not** `.github/workflows/`, no new capability ids, no change to the design document, no engine code.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create; check the DISK-LOW flag before heavy work.
- Never touch the dogfood box or any container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and the mutation evidence and labels what it could not settle as UNMEASURED.

## Other

- **`Closes #4965`** on a line of its own. READY, not a draft.
- The body carries: each defect with its before/after; each mutation's red and green; the changelog decision; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- The branch is fixed by clew-agent from the task path. **Merge is by the agent.**
