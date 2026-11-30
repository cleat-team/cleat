# Contract: cleat#4658: check-closing-reference-declared.sh passes the PR body in an env var, so a large multibyte body exits 126 (third sibling of #4457, #4459)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- The guard script the issue names, and its self-test or test, under `scripts/`. A `scripts/skip-ledger.d/` fragment only if a test you add can skip in a CI job.
- A `changelog.d` fragment, or a `no-changelog: <reason>` line in the PR body with the reason (a guard script change is not user-visible).
- **Not** `.github/workflows/`, `go.mod`/`go.sum`, or any product code.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws-cleat-*` container, and never delete files this task didn't create. No database or container is needed.
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4658`** on a line of its own.
- **Public wording:** the PR, its commits and any comment follow CLAUDE.md rule 4: no internal paths, strategy words or names of people or sessions.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
