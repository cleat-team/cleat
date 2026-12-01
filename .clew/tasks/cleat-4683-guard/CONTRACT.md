# Contract: cleat#4683: guard cleat_dispatcher in the PostgreSQL baseline through the generator, and let the chain check accept the old 001 checksum

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- `migrations/postgres/001_schema.sql` (and `003_procedures.sql` only as the generator's fresh emit requires), **only as emitted by** `scripts/gen-postgres-baseline.py`; the generator and/or a new file under `scripts/postgres-baseline-transforms/`.
- `migration/chain_identity.go` and its tests (the version-1 allowlist, exactly one old checksum: `00efd767db54d632c04e111681b2d3a29b43131e4c13beeffda94caec376f9aa`).
- The test(s) for a role-less cluster, `scripts/skip-ledger.d/` fragments they need, `docs/contributor/migrations.md`, `docs/operations/upgrading.md`, and one `changelog.d/cleat-4683-guard.md` fragment.
- **Not** any other migration file, in any dialect. **Not** a checksum exemption for any version other than 1, nor for any other value. **Not** a hand edit of a generated file. **Not** `.github/workflows/`, `go.mod`/`go.sum`.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **One PostgreSQL container at a time, named `cleat-cleat-4683-guard-<random>`, removed with `docker rm -f -v` on every exit path.** No MySQL, no SQL Server. Two measurements need a database (the role-less red/green, and the old-`001` boot): do them one after the other on separate containers, removing each before the next.
- **Never drop, alter or create a role on a cluster you did not start.**
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4683`** on a line of its own (never `Closes cleat#4683`).
- **Public wording:** the PR, its commits, the test, the SQL comments and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another migration file or another version's checksum: that is "Not done".**
- **A finding that makes the change unsafe is a result, not a failure:** if the generator cannot emit the guard, or the old-checksum acceptance cannot be limited to version 1, the PR is a draft with the finding and the test, and the task ends there.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
