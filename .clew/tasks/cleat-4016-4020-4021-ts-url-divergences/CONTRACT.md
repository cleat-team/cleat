# Contract: cleat-4016-4020-4021-ts-url-divergences: three URL shim divergences closed, Node's answers pinned

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `crates/cleat-js-plugin/src/shims.js` (the URL setter gate, UTS46 host check, opaque-path handling) and its tests; `packages/cleat-ts/DIVERGENCES.md`; one `changelog.d/` fragment if the SDK's rules count a shim change (say which).
- **Not** other shims, the SDK's public API, the plugin's groups, any migration, `CHANGELOG.md`, `go.mod`/`go.sum`, `.github/workflows/`. **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never stop or remove a container you did not create; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- A test that waits has a bounded timeout; it never sleeps to "let it settle".
- A mutant is applied to your working tree only, shown red, reverted before the commit; use a `git worktree` of your own.
- Before the FIRST push: the Rust and TS test/build gates the repo runs for this crate and package, and the tree-scanning guards. A guard you did not run is UNMEASURED.
- **This task needs no container unless an existing test starts one**; state what you started.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the diff and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4016`, `Refs #4020`, `Refs #4021` each on its own line; the body says "Closes nothing."** READY, not a draft.
- The body carries: each divergence's Node answer and how it was measured; the shim's change and the security line it keeps; a test per divergence with output; the DIVERGENCES.md rows changed with their test names; every cited file:line; the per-claim status; Deviations (or "none"); Not done; what you started.
- **Time:** 180-minute limit; over 150 minutes, stop at plan review and say what you would cut. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4016-4020-4021-ts-url-divergences`** and nothing else. **Merge is by the agent.**
