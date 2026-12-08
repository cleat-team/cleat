# Contract: cleat-4526-sdk-plugin-deps-and-double-encode: cleat#4526: plugin deps and the double-encoded result

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `cmd/cleat/build_metadata.go`, `cmd/cleat/main.go` (`derivePluginDeps`), `cleat/pluginclients/`, each SDK's quick start and the named examples, the Python vet only if the warning lands there, tests, one `changelog.d/4526-*.md` fragment.
- **Not** the deploy/install refusal (#3600), the wire formats, any other host call, any migration, `CHANGELOG.md`, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. **Never read, print or copy any credential, sealed state or key.** Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container. **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout. A mutant is applied to your working tree only, shown with its red test name, and reverted before the commit. Use a `git worktree` of your own.
- Before the FIRST push: `gofmt -l`, `go vet`, `go test ./cmd/... ./cleat/...`, each SDK's own test target you touched (say which), the doc guards, the changelog guard. A check you did not run is UNMEASURED.
- **This task needs no container beyond what its own tests require; state in the PR (with `docker ps -a` before/after) what you created.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4526` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: the per-SDK extraction status; what `unknown` means for the refusal; the per-SDK decode-once test and mutant; each command with its result line; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** **390-minute implementation limit** (CTO ruling 2026-12-08, plan §10 option A: the derived estimate is ~380); one PR; cuts C0 and C1 only — every other item of the plan's §10 table stands, including TASK item 2, so acceptance line 2 holds. Over 360 minutes, stop and say what remains.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4526-sdk-plugin-deps-and-double-encode`** and nothing else. Deviations recorded. **Merge is by the agent** (merge policy `agent`).
