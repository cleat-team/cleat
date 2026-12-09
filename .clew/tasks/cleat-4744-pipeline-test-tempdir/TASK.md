cleat#4744: `cmd/cleat`'s pipeline test builds its temp package outside the source tree, so a killed test cannot leave `test_noep_*` behind for someone to commit

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/cleat_pipeline_test.go` (the temp-package construction of `TestAnalyze_InvalidPackageNoEntryPoints`) and, only if you keep a name-based cleanup, `.gitignore`; one `changelog.d/` fragment only if the repo's rules count a test change (say which). It must not run beside another task or pull request changing that test file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4744: `cmd/cleat/cleat_pipeline_test.go:167` creates its temp package **inside the package directory** — `tempDir, err := os.MkdirTemp(pkgDir, "test_noep_*")` with `pkgDir := filepath.Dir(filename)` (`:165`, "inside the module so that `packages.Load` can find `go.mod`") — writes `noep.go` (:174-176), and relies on `defer os.RemoveAll` (:171). A killed process or a `go test -timeout` panic skips the defer and leaves `cmd/cleat/test_noep_<rand>/noep.go` untracked; `.gitignore` has no entry for it, and an automation that stages the whole tree commits it. **That happened: PR #4743 carried `test_noep_1130274492/noep.go` that nobody added.** (The sibling `internal/plugingen/go_compile_test.go:51` has the same in-tree shape — it is named under "Not for this task", not fixed here.)

**Read at your head, and quote what you find:** the test, its re-exec handshake (`TEST_ANALYZE_NO_EP_PATH`), what `analyze` needs from the temp package (a `go.mod`, one `.go` file with no entry points), and how `packages.Load` resolves a module from a directory that has its own `go.mod`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4744` on a line of its own, whose body says "Closes nothing."**

1. **Move the temp package out of the tree:** use `t.TempDir()` and write a two-line `go.mod` (`module noep` + a `go` directive) plus `noep.go` there, so `packages.Load` treats it as its own module and nothing lands under `cmd/cleat/`. If the analyzer actually needs the repo's own module context, say so with the evidence and choose the next-best honest option (a name-based `.gitignore` entry **plus** removal of a stale `test_noep_*` at test start), and record why.
2. **The test cannot be left behind:** the test's cleanup runs even when the test fails (use `t.Cleanup` or `t.TempDir`), and a second assertion shows nothing under `cmd/cleat/` was created — e.g. snapshot the package dir's entries before and after the test and compare. **Mutant: restore `MkdirTemp(pkgDir, …)` → the assertion red**, named.
3. **The known positive:** show the before state (the old code leaves `cmd/cleat/test_noep_*/noep.go` when the cleanup is skipped — simulate by killing the re-exec or deleting the defer in a working tree) and the after state (nothing in the tree). If you simulate, say exactly how.
4. **Changelog:** `none` if test-only (the repo's rule), else say which.

**Not for this task:** `internal/plugingen/go_compile_test.go` (name it as a follow-up if it is the same shape); the analyzer's behaviour; `.gitignore` beyond what the chosen fix needs; any migration.

## Acceptance

- The temp package lives outside the source tree (or the documented alternative is justified); the test asserts the tree is untouched and its cleanup survives a failure; the mutant is red and named; the before/after is shown.
- `gofmt`, `go vet`, `go test ./cmd/cleat/ -run TestAnalyze_InvalidPackageNoEntryPoints` and the package's tests.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
