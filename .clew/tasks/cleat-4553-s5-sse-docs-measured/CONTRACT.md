# Contract: cleat-4553-s5-sse-docs-measured: cleat#4553 slice 5 (docs): the design records the wait-and-poll measurement

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `docs/design/change-feed.md` (§7's SSE paragraph and table row, §9's measurement table and preamble, §10's slice-5 bullet), `docs/operations/change-feed.md`'s one closing clause, and `docs/reference/change-feed.md` only if it points at a design statement this task settles.
- **Not** any code, test, migration, script, `CHANGELOG.md`, any `changelog.d/` fragment (the body carries `no-changelog:`), any `.github/workflows/` file, and **not** §6's "the only one built" clause (a sweeper's task owns it). **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or INFERRED, as the document's own labelling rule requires. A copied figure carries the qualifier the source page gives it.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never read, print or copy any credential, sealed state or key.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: `scripts/check-doc-consistency.sh` and `python3 scripts/check-plan-references.py`. A guard you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4553` on a line of its own; the body says "Closes nothing." and carries `no-changelog:` on its own line.** It is created READY, not as a draft.
- The body carries: the figure-by-figure match with `docs/operations/change-feed.md` (a diff), the source of each statement, each command with its result line, a **"Deviations"** section (or "none"), a **"Not done"** section, and the containers statement.
- **Time:** 120-minute implementation limit; over 100 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4553-s5-sse-docs-measured`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
