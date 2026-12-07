# Contract: cleat-4515-s7-docs: cleat#4515 S7: a declared service through the SDK's named-call API, documented

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `docs/reference/sdk-api.md` (the `DurableCall` section), `python-sdk/README.md` and `crates/cleat-sdk/README.md` only where each already describes a named call, the root `README.md` only where it already describes one, and `crates/cleat-java/README.md` / `packages/cleat-csharp/README.md` only if one in fact describes a named call (say what you found either way).
- **Not** any code, test, flag, migration, `docs/design/declared-services.md`, `CHANGELOG.md`, any `changelog.d/` fragment (the body carries `no-changelog:`), any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never read, print or copy any credential, sealed state or key.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `scripts/check-doc-consistency.sh` and `python3 scripts/check-plan-references.py`, plus the docs guard set CI runs. A guard you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4515` on a line of its own; the body says "Closes nothing." and carries `no-changelog:` on its own line.** It is created READY, not as a draft.
- The body carries: each statement's source (page/file at the head sha), each command with its result line, the per-claim status, a **"Deviations"** section (or "none"), a **"Not done"** section, the READMEs edited vs read-and-left-alone, and the containers statement.
- **Time:** 120-minute implementation limit; over 100 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4515-s7-docs`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
