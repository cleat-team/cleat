# Contract: cleat-4685-ports-compile-guard: cleat#4685: a public SDK change compiles the ports

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `scripts/check-ports-compile.sh` (new) and its self-test, a Makefile/README entry, `.github/workflows/ci.yml` (one step or job, owner-push lane). **No SDK source changes.**
- **Not** any SDK signature, the ports repo, other workflows, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Clone the ports repo under your own worktree/temp directory; never inside a shared tree.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own. **A failed workflow push is not a reason to amend, squash or force-push: leave the commit as it is.**
- Before the FIRST push: `bash -n`, `shellcheck` (if run here), the self-test, the broken-signature proof. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none (a clone of the ports repo is not a container; say where it lived and that it is removed).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4685` on a line of its own; the body says "Closes nothing."** READY when a PR exists; otherwise the result carries the same body plus the refused push and the sha.
- The body (or result) carries: the changed-surface decision; the exit-code convention; the broken-signature red and the guard-removal mutant; the self-test; the workflow step; the ports repo's accessibility and any token need; each command with its result line; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 180-minute limit; over 150 minutes, stop and report what is done. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4685-ports-compile-guard`** and nothing else. **Merge is by the agent** once a PR exists; the owner pushes a refused branch first.
