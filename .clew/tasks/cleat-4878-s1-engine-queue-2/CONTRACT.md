# Contract: cleat#4878 S1 — TaskQueue on WorkflowDef and the three upserts

The base is current `develop`. The PR targets `develop`.

## Files

- `engine/` (the workflow definition type and the three store upsert implementations), their tests, and a skip-ledger fragment if needed.
- **Not**: `cmd/cleat/**`, `cmd/cleat-worker/**`, `protocol/**` (the wire change is S2), `migrations/**` (the columns exist), `.github/workflows/**`, `deploy/**`, the pin, `docs/design/deploy-targets.md`.

## Behaviour

- INSERT: empty TaskQueue writes `default`; a non-empty one writes the value.
- Conflict arm: empty input keeps the stored queue; non-empty input updates it. Both directions tested (older caller empty over custom; new caller custom over stored).
- The stored queue reads back through the existing definition read on all three dialects.
- No other field or existing behaviour changes.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task did not create.
- Never touch the dogfood box or any container this task did not start; never read, print or copy a credential. Ephemeral database containers on loopback ephemeral ports only, `docker rm -f -v` on every exit path.
- Dialect-gated tests: run per dialect with only that DSN, read the skips, add the skip-ledger fragment.
- Unset any inherited `CLEAT_TEST_POSTGRES_ROLELESS` for every test run (the whole-package `./engine/` run and every baseline rerun included), so a separate roleless DSN can never reach a cluster this task did not start; record the expected roleless-test skip and its name.
- No unsandboxed connection attempts to port 5432: every probe of that port runs under the deny profile; unrestricted positive controls use task-owned ephemeral listeners.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks all three SQL arms against the schema defaults and the conflict-preservation rule.

## Other

- **`Refs #4878`, `Refs #4930`** on their own lines. READY, not a draft.
- The body carries: the SQL; the test matrix and red-before; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
- Changelog: a fragment if the definition's stored behaviour is operator-visible, else `no-changelog: <reason>`.
