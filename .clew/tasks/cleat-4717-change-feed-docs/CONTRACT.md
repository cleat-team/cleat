# Contract: cleat#4717: the change feed's fragment and consumer example say what the feed and the tests show

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `changelog.d/4553-the-change-feed-can-be-read.md` and `docs/reference/change-feed.md`; another documentation page only if a search finds the old rule on it.
- **Not** any code, test, workflow, migration, `docs/design/change-feed.md`, or any other changelog fragment.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, and never delete files this task didn't create.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive.
- **This task starts no container, no VM and no database.** It is documentation only. A claim that needs a run is UNMEASURED, with what would settle it.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4717`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4717" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests and the docs follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for code, a test or another page: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
