# Contract: cleat#4946 slice 4 — the conformance link

The base is current `develop`. The PR targets `develop`. #4883's suite package (`tests/contractsuite/`) is on develop.

## Files

- `tests/contractsuite/` — tags only (metadata beside scenarios; no assertion changes).
- The reporting tool (a `cmd/` binary or an extension of the existing capability tooling — say which and why) and its tests.
- `docs/design/tier-capabilities.md` §10 only where a decision the doc left open is taken.
- **Not**: registry ids, `tiers.yaml`, admission, the served route, the validator's rules.

## States and exit codes

| state | when | effect |
|---|---|---|
| demonstrated | a passing tagged scenario | printed |
| failed | a tagged scenario failed | exit 1 |
| unmeasured | no scenario carries the tag | printed as a table; exit 2 only under `--require-demonstrated` |

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks each tag against what its scenario actually drives, and the exit codes against §10's table.

## Other

- **`Refs #4946`** on its own line. READY, not a draft.
- The body carries: the tag table; the tool's inputs; the three states and tests; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
