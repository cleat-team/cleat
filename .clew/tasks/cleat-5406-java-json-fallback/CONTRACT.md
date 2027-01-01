# Contract: cleat-5406-java-json-fallback (Java jsonParse/jsonStringify substitute a fallback error message)

serial-after: cleat-5424-wfe-java-resumable (and the 5424 parent: its Java child edits crates/cleat-java/.../HostCalls.java; that PR merges first; this task's branch touches different methods)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `crates/cleat-java/src/main/java/cleat/HostCalls.java` (`jsonParse`, `jsonStringify`; `hostMessageOr` is read, unchanged)
- `crates/cleat-java/src/test/java/cleat/SimpleResultLayoutTest.java`
- `scripts/skip-ledger.d/5406-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/5406-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: other hosts' JSON wrappers, the host side's bare error, `engine/**` (#5405 is its own task), other #4062 notes.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Both wrappers use the fallback; an empty host message yields it, a non-empty one is kept verbatim; the wording is named and the old test renamed/updated to the new behaviour.
- The Java test command and its result line are quoted; `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5406` on its own line; body: the decision and wording, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5406-java-json-fallback` and nothing else. Merge is by the agent; never merge on red.
