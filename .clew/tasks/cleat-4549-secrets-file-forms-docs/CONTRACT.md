# Contract: cleat#4549 (item 5): document the _FILE forms of the secret master-key variables in the secrets how-to

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- `docs/how-to/use-secrets.md`; one `changelog.d/` fragment (or a `no-changelog: <reason>` line if `changelog.d/README.md` says a docs-only change needs none: READ it); at most one cross-reference line in `docs/how-to/rotate-payload-encryption-key.md`.
- **Not** any source file, test, workflow file, `go.mod` / `go.sum`, `CHANGELOG.md`, or any other document.
- **This is a documentation change: the Acceptance rule "each new test is shown red before and after" does not apply** (there is no new test). It is met instead by: every statement sourced (READ) or shown (a command and its output), and the repository's doc checks green. CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **No container and no database is needed.** If a command you run needs one, say so in the plan first.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Never read, print or copy a real key, a sealed state or a credential, including the agent's own.** A key used to show a behaviour is generated for the purpose (for example `head -c 32 /dev/urandom | base64` into a temporary file you created), is never printed, and is deleted afterwards.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4549`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4549" or any negated closing reference.
- **Public wording:** the PR, its commits and the document follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for code or for the other items of #4549: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
