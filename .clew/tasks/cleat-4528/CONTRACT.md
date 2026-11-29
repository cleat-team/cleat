# Contract: cleat#4528: C# SDK: README says signals, updates and plugin calls aren't wrapped (they are); builds only inside a git checkout; fixtures fail on arm64

The base is current `develop`. The PR targets `develop`: a maintainer moves merged docs fixes to the 0.6.1 line.

## Files

- Documentation under `docs/`, the SDK READMEs, and SDK `examples/` where the issue names one. Nothing else.
- **No changelog fragment:** a docs-only PR needs none (CLAUDE.md, "Rules every PR follows", rule 2).
- **Not** `.github/workflows/`, `go.mod`/`go.sum`, or any product code (see TASK.md).

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws-cleat-*` container, test containers on ephemeral ports only and removed after, and never delete files this task didn't create.
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4528` if it does every part, or else `Refs #4528` and `Does not close it.`** on a line of its own.
- **Public wording:** the PR, its commits and any comment follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict. Other documentation tasks run at the same time; keep both sides of any conflict in a shared index page.
