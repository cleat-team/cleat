# Contract: cleat#4946 slice 3 — pool capability record, admission, claim-time backstop

The base is current `develop`. The PR targets `develop`.

## Files

- `cmd/cleat-worker/` (registration write, the definition POST's check, the claim-time pre-flight beside the plugin check), `engine/` only where the plugin-deps precedent lives, `contract/validate/` reuse as-is, new migrations under `migrations/{postgres,mysql,mssql}/`, tests, and one changelog fragment.
- **Not** `.github/workflows/` unless a guard genuinely needs a workflow change (then say so in the PR), not `deploy/`, not the cleat pin, not `CHANGELOG.md`.

## Migrations — binding

- Use **your next free number per dialect**, checked against `migrations/{postgres,mysql,mssql}/` at the moment you rebase. Numbers collide only at the merge queue; if CI reports a collision, renumber, do not merge around it.
- Every migration needs its down-path/test as the surrounding migrations do; no skip added without a skip-ledger line.

## Serial hold — binding

- **This task owns `cmd/cleat-worker`'s registration and pre-flight paths and the new table while it runs.** No other task may edit those beside it; if the coordinator sees one, it waits.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Tests may start their own database containers; never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff against §6.2, §6.3, §9.9 and §9.10 of `docs/design/tier-capabilities.md` and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4946`, `Refs #4930`** on their own lines (the umbrella issues stay open).
- The body carries: the design section each decision implements; the key-semantics tests (served+disabled coexist, insert-if-absent, restart cannot flip); the measured parse cost per module with the cache decision; each test's red-before; Deviations (or "none"); Not done.
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
