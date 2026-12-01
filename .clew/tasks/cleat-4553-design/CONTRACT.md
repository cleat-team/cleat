# Contract: cleat#4553: design document for the durable, resumable change feed (docs only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- **`docs/design/change-feed.md`** (new). Nothing else.
- A `no-changelog: design document, not user-visible` line in the PR body.
- **Not** `.github/workflows/`, `go.mod`/`go.sum`, code, tests, migrations, scripts or config.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws-cleat-*` container, never a container you did not create, and never delete files this task didn't create. **No container, database or build is needed.**
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Refs #4553`** on a line of its own and says it does not close it.
- **Public wording:** the PR, its commits and the document follow CLAUDE.md rule 4: no internal paths, strategy words or names of people or sessions.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict. The owner reads the document afterwards; the status stays "Proposal".
