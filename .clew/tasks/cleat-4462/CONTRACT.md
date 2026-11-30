# Contract: cleat#4462: testutil.SuiteTestDB uses a fixed server-level database name, so local runs inherit state from earlier runs

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- `engine/testutil/` (the suite database helper) and its tests, and the `scripts/skip-ledger.d/` fragment the skip-ledger rule asks for. Nothing in production code.
- A `changelog.d` fragment, or a `no-changelog: <reason>` line in the PR body with the reason (a guard script change is not user-visible).
- **Not** `.github/workflows/`, `go.mod`/`go.sum`, or any product code.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws-cleat-*` container, never a container you did not create, and never delete files this task didn't create. Database containers follow the rules in TASK.md exactly (ephemeral ports, `wt4462-` prefix, SQL Server memory capped, one dialect at a time, disk check first).
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4462`** on a line of its own.
- **Public wording:** the PR, its commits and any comment follow CLAUDE.md rule 4: no internal paths, strategy words or names of people or sessions.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
