# Contract: cleat #4543, #3707: design document: a tenant's policy over audit read logging and workflow retention, and the audit log's split into a domain stream and an access log (cleat#4543 and cleat#3707, designed together)

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `docs/design/tenant-policy-audit-and-retention.md` (new) and nothing else. **Not** any source file, migration, test, fixture, workflow file, `go.mod` / `go.sum`, `CHANGELOG.md` or other document, **except** one line in an index of design documents if `docs/` has one (READ: the change-feed design's PR added none). A changelog entry only if `changelog.d/README.md` says a docs-only change needs one; otherwise a `no-changelog: <reason>` line.
- **This is a design document: the Acceptance rule "each new test is shown red before and green after" does not apply** (there is no code). It is met instead by: every claim labelled READ, DERIVED, INFERRED or UNMEASURED; every decision with a recommendation; the questions table complete (every open question in the document is in it); and the repository's doc checks green. CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **No container, no database, no build and no benchmark is needed for this task.** If you find you need one, say so in the plan first.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name).
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4543` and `Refs #3707`** on lines of their own, and says **"Closes nothing."** Never write "does not close #N" or any negated closing reference.
- **Public wording:** the document, the PR and the commits follow CLAUDE.md rule 4 (no internal names, paths, sessions or strategy).
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for code, a migration or a test: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
