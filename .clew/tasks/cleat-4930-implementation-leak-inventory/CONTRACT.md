# Contract: cleat-4930-implementation-leak-inventory: the contract-vs-implementation boundary, first pass (cleat#4930)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- ONE new document under `docs/design/` (suggested `docs/design/implementation-boundary.md`).
- **Not** any other file: no code, no existing docs, no workflows, no labels, no closes. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED. Never print a credential value.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Reading the tree and `gh issue view`/`gh issue create` on `cleat-team/cleat` only. Nothing is built, run or deployed.
- Before the FIRST push: `git diff --stat origin/develop` shows exactly one added document; the repo's doc guards if any. A check you did not run is UNMEASURED.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the document and checks the cited `file:line`s; what it could not settle is UNMEASURED.

## Other

- **`Refs #4930` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: what the boundary statement is; the areas covered; the existing issues mapped and the proposed ones filed (or the appendix with their exact texts); the `git diff --stat`; Deviations (or "none"); Not done.
- **Time:** 150-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4930-implementation-leak-inventory`** and nothing else. **Merge is by the agent.**
