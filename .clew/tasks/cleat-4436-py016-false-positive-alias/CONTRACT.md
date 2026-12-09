# Contract: cleat-4436-py016-false-positive-alias: cleat#4436: PY016 defaults and two-hop aliases

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/cleat_sdk/vet.py` (the PY016 checker), `python-sdk/tests/test_vet_monotonic_clock.py`, one `changelog.d/` fragment or `none`, the docs describing PY016 only if they claim the old behaviour.
- **Not** other PY codes, the forbidden-API checker, the Go vet path, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; a mutant is working-tree-only, shown, reverted.
- Before the FIRST push: the SDK's tests (`pytest python-sdk/tests/`), `python -m ruff check python-sdk/`. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4436` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 120 minutes. **Merge is by the agent.**
- Body: the two new tests with their mutants; the existing cases quoted green; the chain-depth statement; the changelog decision; the docs change if any; containers.
