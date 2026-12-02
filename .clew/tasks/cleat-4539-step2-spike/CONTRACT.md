# Contract: cleat#4539: step 2 spike: an end-to-end known-positive for an update that arrives during WaitForEvent, evidence on the two candidate engine designs, and a prototype of one

The base is current `develop`. The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.

## Files

- **The PR branch:** the new fixture, the new tests, one results document, and `scripts/skip-ledger.d/` fragments if a dialect-specific test is added. A changelog entry only if `changelog.d/README.md` says a test and document change needs one, otherwise a `no-changelog: <reason>` line.
- **Not** any non-test file under `engine/`, `cleat/`, `crates/`, `python-sdk/`, the Java, TypeScript or C# SDKs, any store file, any migration, the ABI documents, `.github/workflows/`, `go.mod` / `go.sum`, or the release notes on `release/v0.6.1`.
- **The prototype branch** `feature/cleat-4539-spike-h-prototype` may change `engine/` and the Go SDK; it is pushed and NEVER merged, has no pull request, and the PR body names its commit. **Nothing from it is copied into the PR branch except tests that are valid against `develop`.**
- **No preferred design is named** in a file, a comment, a test name, the PR body or a commit message.
- **This is a spike: the Acceptance rule "each new test is shown red before and green after" is met as follows:** T0 passes on `develop` by pinning the limit; its inverted form is red on `develop` and green on the prototype (both outputs shown); each mutant named in the task is shown red. CONTRACT.md wins where this file and the task disagree.

## Safety

- This machine is shared: no cache cleans or prunes, never a `ws1-*`, `ws-cleat-*` or `wt*` container, never a container you did not create, and never delete files this task didn't create.
- **Prefer a test with no database.** If T0 needs a real store, start **one PostgreSQL container at a time, named `cleat-cleat-4539-step2-spike-<random>`, removed with `docker rm -f -v` on every exit path, and no MySQL and no SQL Server container.** The machine allows two PostgreSQL task containers in all, so this task may be asked to wait: if the Docker host already shows more than one other PostgreSQL container, **do not start yours; say so and wait** (check with `docker ps`; do not stop one that is not yours). MySQL and SQL Server are covered by the pull request's CI jobs.
- **Disk gate for a container: do not start it if free disk is below 55 GiB (`df -k /System/Volumes/Data`); if it falls below 50 GiB, remove the container and stop.**
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern** (another task's test binary can have the same name). After a killed or timed-out `go test`, list `docker ps -a` and remove only the containers whose `cleat.test.pid` label is YOUR process's id and whose process is not alive. **The PR body says which containers you removed, or that none were left.**
- A test that waits for an update or a wake has a bounded timeout and prints what it was waiting for when it expires; it never sleeps to "let it settle".
- A mutant you apply is applied to your working tree only, shown in the PR body, and reverted before the commit.
- Never read, print or copy a credential, a sealed state or a key, including the agent's own.

## Review phases

**Review phases (plan review, implementation review, fix review) read and think. They start no container, run no test, no build and no benchmark, and they do not check out the branch to run it.** A reviewer reads the plan, the diff, the PR's CI results (`gh pr checks`) and the files the diff touches, and labels what it could not settle by reading as UNMEASURED. A claim that needs running code is the implementer's to show: the PR body carries the command and its output, and a reviewer judges whether that evidence is enough, not whether it reproduces. A reviewer that wants a command run asks for it as a finding ("show the output of X"), and the implementer runs it in the fix round.

## Other

- **The PR body has `Refs #4539`** on a line of its own, and says **"Closes nothing."** Never write "does not close #4539" or any negated closing reference.
- **Public wording:** the PR, its commits, the tests, the document and the branches follow CLAUDE.md rule 4.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs, and record each deviation and why under "Deviations" in the PR. **Not for merging an engine or SDK change, or for choosing a design: that is "Not done".**
- **Merge is by the agent** (merge policy `agent`): the merge phase updates a branch that is behind `develop`, and fixes a conflict.
