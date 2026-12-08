# Contract: cleat-4671-python-sdk-typecheck: cleat#4671: CI type-checks python-sdk and a fixture proves the JsonText contract

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/pyproject.toml` (dev extras + `[tool.mypy]`), a type-check fixture and its runner under `python-sdk/tests/` or `python-sdk/scripts/`, `python-sdk/Makefile` (a `typecheck` target if added), `python-sdk/cleat_sdk/` only where mypy reports errors, `.github/workflows/ci.yml` (one step in the Lint job), `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md`, one `changelog.d/` fragment.
- **Not** any other workflow file, pyright configuration, ruff rules, the Go/Java/Rust/C# SDKs, the runtime refusal path, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, `cargo clean`, or prune any cache; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree. **A failed workflow push is not a reason to amend, squash or force-push: leave the commit exactly as it is.**
- A type check writes a cache: give it a temp `--cache-dir` (a read-only mount crashes mypy 2.4.1 with `INTERNAL ERROR`, measured in the issue).
- Before the FIRST push attempt: the fixture check green; the red proof (one good form broken); `python -m ruff check python-sdk/`; the docs sentences quoted before/after. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR (or result) with `docker ps -a` before/after that you created none (a `cleat-py-toolchain` container, if you use one, is named, and counted; prefer a local venv).

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the diff, the fixture and the recorded runs, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4671` on a line of its own; the body says "Closes nothing."** READY when a PR exists; otherwise the result carries the same body plus the refused push and the commit sha.
- The body (or result) carries: the measured SDK error count and what was fixed; the fixture's expected-error assertion and its red proof; the mypy version and flags; the CI step as added; the docs before/after; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 150-minute implementation limit; over 120 minutes, stop and report what is done.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4671-python-sdk-typecheck`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`) once a PR exists; the owner pushes a refused branch first.
