# Contract: cleat#4531: Go SDK: the @cleatEntry comment in the quick start and scaffolds is never read; building against a checkout needs undocumented replace directives; SDK module pulls in the engine

The base is current `develop`. The PR targets `develop`: a maintainer moves merged docs fixes to the 0.6.1 line.

## Files

- Documentation under `docs/`, the Go SDK's docs, `examples/agent/agent.go`, and the `cmd/cleat` scaffold code, templates and tests that TASK.md names. Nothing else.
- **A changelog fragment** `changelog.d/4531-<slug>.md` (CLAUDE.md, "Rules every PR follows", rule 2): `cleat init`'s output changes.
- **Not** `.github/workflows/`, `go.mod`/`go.sum`, or any product code beyond what TASK.md names.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws-cleat-*` container, test containers on ephemeral ports only and removed after, and never delete files this task didn't create.
- Never read, print or copy a credential, including the agent's own.

## Other

- **The PR body has `Closes #4531`** on a line of its own.
- **Public wording:** the PR, its commits and any comment follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict. Other documentation tasks run at the same time; keep both sides of any conflict in a shared index page.
