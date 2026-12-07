# Contract: cleat-4514-s4-accessors: cleat#4514 S4: the caller accessor in Rust, Java, TypeScript and C#

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `crates/cleat-sdk/src/updates.rs`, `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `crates/cleat-js-plugin/src/groups/updates.rs`, `packages/cleat-ts/groups/updates.ts`, `packages/cleat-csharp/src/Runtime/UpdateDispatch.cs`, each SDK's own tests beside them, one `changelog.d/4514-*.md` fragment, and `docs/reference/sdk-api.md` only where it already documents the Go/Python accessor.
- **Not** the Go and Python SDKs, `ABI.md`, any host-call or engine file, any SDK README, `CHANGELOG.md`, any migration, any `.github/workflows/` file, `go.mod`/`go.sum`, any file the task does not name. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim about behaviour carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- **Never read, print or copy any credential, sealed state, key or token.** Test callers are literals in the test.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout and prints what it was waiting for.
- A mutant is applied to your working tree only, shown in the PR body with its red test name, and reverted before the commit.
- Use a `git worktree` of your own; never check out in a shared tree.
- Before the FIRST push: each SDK's build/test target (cargo, gradle, the TS build, dotnet) on the files you touched, plus `python3 scripts/check-changelog-fragments.py` and the SDK-surface guards CI runs (`scripts/check-python-sdk-surface.py` is Python-only; run the analogous guard if one exists for each SDK and say which). A target or guard you did not run is UNMEASURED.
- **This task needs no container; state in the PR (with `docker ps -a` before/after) that you created none.**

## Review phases

**Review phases read and think. They start no container, run no test, no build and no benchmark, and do not check out the branch.** A reviewer reads the plan, the diff, the PR's CI results and the files the diff touches, and labels what it could not settle as UNMEASURED. A reviewer that wants a command run asks for it as a finding, and the implementer runs it in the fix round.

## Other

- **`Refs #4514` on a line of its own; the body says "Closes nothing."** It is created READY, not as a draft.
- The body carries: each accessor's file and signature; each SDK's test target and result line (and every target left UNMEASURED with the reason); which mutants were applied in which SDK, with the red test names; the per-claim status; a **"Deviations"** section (or "none"); a **"Not done"** section; and the containers statement.
- **Time:** 180-minute implementation limit; over 150 minutes, stop at plan review and say what you would cut.
- **Public wording** follows CLAUDE.md rule 4. **Commits** end with the trailers CLAUDE.md names, contiguous and last.
- **The branch is `feature/cleat-4514-s4-accessors`** and nothing else.
- **Deviations:** if this contract is wrong about a file or a mechanism, do what the work needs and record each deviation.
- **Merge is by the agent** (merge policy `agent`).
