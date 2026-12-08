# Contract: cleat-4403-python-sleep-vet: cleat#4403: the Python vet warns on `time.sleep`

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/cleat_sdk/vet.py`, `python-sdk/tests/test_vet.py`, `python-sdk/tests/test_vet_monotonic_clock.py` (or a sibling), the cmd/cleat wrapper only if the warning must surface there, `docs/determinism.md`, `python-sdk/README.md` only where the vet is documented.
- **Not** the wasmtime timeout or pollable path, the C# SDK, any host-call/ABI file, any migration, `CHANGELOG.md`, one `changelog.d/` fragment only if behaviour ships (a vet warning does — say which section), any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l` (Go files), the Python vet tests and the SDK's tests (`cd python-sdk && python -m pytest`), the doc guards, and `scripts/check-python-sdk-surface.py` if the public surface changes. A check you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4403` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the rule's severity and why; the test/mutant list with red names; the doc entry's source; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4403-python-sleep-vet`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
