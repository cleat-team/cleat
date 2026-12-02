# Contract: cleat#4696: an app-design guide, an agent skill, and a check that keeps them in sync (part 1)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `docs/how-to/design-an-application-on-cleat.md` (new), a link added in `docs/index.md` and one in `docs/how-to/model-a-long-lived-entity.md`, `skills/cleat-app-design/` (new, with the starter templates), the new check script and its tests, the edit to the existing script that already runs in CI and now calls it, and a changelog fragment only if the repository's rule asks for one.
- **Not** any engine, store, API, SDK, plugin or worker file, any migration, `CLAUDE.md`, `tiers.yaml`, the release scripts, branch protection, anything under `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **Not** the content of the existing how-to pages beyond the one link each.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **This task starts no container, no VM and no database.** Starter templates are built or compiled only. If you think a claim needs a database, label it UNMEASURED and say what would settle it.
- A test of the check script that writes files writes them in a temporary directory it creates and removes.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4696`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4696" or any negated closing reference.
- **Public wording:** the PR, its commits, the guide, the skill and the tests follow CLAUDE.md rule 4. **The guide and the skill state no figure that a public test, benchmark or issue does not carry.**
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for an engine, store or API file: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
