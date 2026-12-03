# Contract: cleat#4395: correct statements in the GOMEMLIMIT mixed-load measurement document and its README, plus one driver line

The base is current `develop`, and it must already contain `docs/benchmarks/gomemlimit-mixed-load.md` (the measurement's pull request, cleat#4738, merged). The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **`docs/benchmarks/gomemlimit-mixed-load.md`**: edits 1 to 6 and nothing else.
- **`testdata/gomemlimit-mixed/README.md`**: ONE sentence (the first bullet of "Safety the driver enforces"), and nothing else in the file.
- **`testdata/gomemlimit-mixed/gml_row.py`**: ONE line (the `docker image inspect` template), and nothing else in the file.
- **Not** anything else: not `docs/benchmarks/gomemlimit-mixed-load/raw.jsonl`, not the rest of `testdata/gomemlimit-mixed/` (the parser, the build and batch scripts, the guests), not any other `.go`, `.py` or workflow file, not `CHANGELOG.md` or `changelog.d/` (use a `no-changelog: <reason>` line of its own in the PR body; READ `changelog.d/README.md`), not `go.mod` / `go.sum`.
- **Acceptance's "each new test is shown red before and green after" does not apply: this task adds no test.** It is replaced by: each figure you write is re-derived from the committed rows and shown next to the parser line it came from; the one driver line is shown before and after with the compile check and the self-test; the README sentence is checked against the code you read; and the existing `phase_values()` guard is shown red under its mutation (on a copy) and green unmutated. CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a container, and never delete files this task didn't create. **No container, no build, no benchmark, no worker row: this task runs no measurement.** (The parser, its self-test and the mutated copy read the committed rows and start nothing; delete the copy.)
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4395`** on a line of its own, a `no-changelog:` line of its own, and says **"Closes nothing."** Never write "does not close #4395" or any negated closing reference.
- **The branch is `feature/cleat-4395-measurement-wording-fix`** and nothing else: do not push a branch with another prefix (an extra branch opens a second pull request for one task).
- **Public wording:** the PR, its commits and the document follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for another file, another README sentence or another line of the driver: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
