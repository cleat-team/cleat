# Contract: cleat: CLAUDE.md rules 5 to 7 (documentation only)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1`.

## Files

- `CLAUDE.md` only, and within it only rules 5, 6 and 7 of "Rules every PR follows (including clew tasks)".
- **Not** any script, workflow, test, template, other document, migration or code. **Not** `.github/workflows/`.

## Safety

- **This task starts no container, no VM and no database.** It runs `git`, `grep` and the repository's own documentation guards only.
- This machine is shared: no cache cleans or prunes, and never delete files this task didn't create.
- Nothing is promoted, deployed, restarted or scheduled by this task.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **Public wording:** the PR, its commits and the edited text follow CLAUDE.md rule 4. The edited text names no machine, path, person or internal session.
- **Deviations:** record each under "Deviations" in the PR.
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
