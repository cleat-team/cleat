cleat#3945: the reseal tests fail with a named test-isolation message when another package leaks a live worker

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleatctl`'s reseal tests (`TestResealSecretsCommandConvergesAndIsIdempotent`, `TestResealSecretsCommandReportsAnUnreadableRowAndExitsNonZero`) and, only if cheap, the registering side's test helper; and one `changelog.d/` fragment only if the repo's rules count a test change (say which). It must not weaken the production-semantics assertion or change production code. It must not run beside another task or pull request changing those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#3945. **The message is correct and unreadable at once:** when another test in the same job leaks a live `admin.workers` row, `PutSecret` refuses — the feature — and the reseal test fails with

```
PutSecret "cleat-1991-ctl-a": refusing to write key version 1:
  1 live worker(s) cannot open it: h (pid 1) has no master key configured
```

which names no test, no row and no package; placing it took a full diagnosis. `engine.SecretKeyLiveWindow` is 5 minutes, so any future leak re-arms this. **The assertion must not be weakened** — the refusal is the production semantic.

**READ at your head, and quote what you find:** the two tests and what they register; `admin.workers`'s live-row definition and the probe that reads it; #3944's leak fix (merged) for the registering side's cleanup; and the cleat#982 probe pattern the tests already use for foreign clients.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #3945` on a line of its own, whose body says "Closes nothing."**

1. **A precondition probe:** before the tests register anything, read `admin.workers` for live rows this test did not create; if one exists, fail **with a named test-isolation error** — the worker id, its hostname/pid, and the fact that another test in this job leaked it. The production assertion stays exactly as it is.
2. **The registering side, if cheap:** a test that leaves a live row behind says so where it happens (its own cleanup's error surfaced, not discarded).
3. **Tests:** a synthetic leak (insert a live row the test did not create) → the named failure with its fields; a clean case → unchanged pass; the refusal test still demonstrates the production semantic.
4. **One `changelog.d/` fragment** only if the rules count a test change; say which.

**Not for this task:** the production refusal, #3944's fix (merged), other packages' tests beyond the cheap registering probe.

## Acceptance

- A leaked live row produces a named test-isolation failure naming the worker, its host/pid and the cause; the production-semantics tests still pass when clean; the synthetic-leak case and the clean case are named with their output; every claim is READ / MEASURED / UNMEASURED.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
