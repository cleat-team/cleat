# Contract: cleat-4356-python-module-not-found-hint: cleat#4356: a run-time ModuleNotFoundError carries a build-time hint

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/component_cgo.go` (the component failure message, or a helper called from it), a fixture under `engine/testdata/`, the tests beside the existing Python component tests; one `changelog.d/` fragment or `none`.
- **Not** `goComponentCallback`'s guard (cleat-4259's), `cmd/cleat/build_python.go`, the build's import analysis, other languages' text, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; a mutant is working-tree-only, shown red, reverted.
- Before the FIRST push: `gofmt -l`, `go vet`, the component tests you state (with any build tag). A check you did not run is UNMEASURED.
- **A test that needs the component toolchain container starts ONE at a time, named `cleat-{tid}-<random>`, removed with `docker rm -f -v` on every exit path.**

## Review phases

**Review phases read and think; they run nothing and check out nothing.**

## Other

- **`Refs #4356` on a line of its own; the body says "Closes nothing."** READY, not a draft. Time 150 minutes. **Merge is by the agent.**
- Body: the message before/after; the fixture; the two tests with mutants; the existing raises-test quoted; the changelog decision; containers.
