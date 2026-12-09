# Contract: cleat-4744-pipeline-test-tempdir: cleat#4744: the pipeline test's temp package stays out of the tree

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat/cleat_pipeline_test.go` (the temp-package construction), `.gitignore` only if the chosen fix keeps a name-based cleanup; one `changelog.d/` fragment or an explicit `none`.
- **Not** `internal/plugingen/go_compile_test.go` (named as a follow-up only), the analyzer, other tests, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.**
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- Use a `git worktree` of your own; never check out in a shared tree. Any stale `test_noep_*` you remove must be one your own run created (say so).
- Before the FIRST push: `gofmt -l`, `go vet`, the test and the package's tests. A check you did not run is UNMEASURED.
- **This task needs no container. Start none**, and state in the PR that you created none.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4744` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: where the temp package now lives and why it is loadable; the tree-untouched assertion; the mutant; the before/after; the changelog decision; the plugingen follow-up note; the per-claim status; Deviations (or "none"); Not done; containers.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4744-pipeline-test-tempdir`** and nothing else. **Merge is by the agent.**
