cleat#4419: `tier-gate.sh` tells a Go runtime fatal or a test timeout apart from a build failure, and quotes the first line that proves it

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `scripts/tier-gate.sh` (the exit classification near `go test exited N with no failing test`) and its self-test, one `changelog.d/` fragment if the change ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4419: `tier-gate.sh` prints "build/module error, not a test failure" whenever `go test` exits non-zero with no failing test — so on Tier 1 run 45136386931 (rest shard 4/4) a package that ended with `fatal error: invalid pointer found on stack` (2917 tests, none failed) was reported as a build error that did not exist. A reader looks for a compile error; the worker was killed by the Go runtime.

**Read at your head:** `scripts/tier-gate.sh` around the classification (the message is quoted in the issue), the `-json` handling, and the self-test; `CLAUDE.md`'s note that the first two cases are indistinguishable in the three `-json` numbers; the known positive, run 45136386931's artifact `tier-gate-log-rest-4-…`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4419` on a line of its own, whose body says "Closes nothing."**

1. When the package log contains a line starting `fatal error:`, `panic: test timed out`, or `runtime: bad pointer in frame`, classify it as **the Go runtime aborted** (or the timeout), not a build error, and **quote the first such line** in the failure message. Distinguish at least: did not build (`[build failed]`), timed out (`panic: test timed out`), runtime abort (`fatal error:` / `runtime:`).
2. **The known positive:** reproduce the classification from the run's log (the artifact above) or a reconstructed fixture containing the fatal line — show the new message naming the runtime abort and the quoted line.
3. **Self-test cases** for each class, including the plain build failure (unchanged) — the self-test runs offline.
4. **One `changelog.d/` fragment** if the change ships (`changed:`/none — say which).

**Not for this task:** re-running the red run, the test that triggered the fatal (#4417), any workflow file, any migration.

## Acceptance

- Each class produces its own message; the runtime case quotes the line; the build case is unchanged.
- Self-test covers the classes; `bash -n`, the script's self-test and `shellcheck` pass.

CONTRACT.md is binding where this file and it disagree.
