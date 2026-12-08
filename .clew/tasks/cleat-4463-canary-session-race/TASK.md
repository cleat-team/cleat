cleat#4463: the foreign-client canaries cannot race the previous package's connection teardown in a `-p 1` run

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/testutil/` (the foreign-session canaries and their assertion helper) and their tests, one `changelog.d/` fragment if behaviour ships. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4463 (measured): in the 0.6.0 three-DB gate on `4de6096f`, `TestASiblingPackageBinaryIsNotForeign`, `TestABackgroundWorkerIsNotAForeignClient` and `TestForeignSessionsSeesAnotherProcess` failed with "another client is already attached" — every foreign session carried the **engine package's** test binary tag or pid, and `engine` had passed 1.2 s earlier. The engine's tagged sessions were gone within 0.15 s when measured afterwards (one untagged session lingered ~1.03 s), while the canaries probe 0.6–1.2 s after the previous package exits. It is a race; the gate lost it once in three transitions.

**Read at your head:** the three canaries and the "foreign client" predicate in `engine/testutil/` (the session tag/pid attribution), how they wait after start (`--poll`-like loop?), the measurement in the issue, and `#982`'s introduction.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4463` on a line of its own, whose body says "Closes nothing."**

1. **Make the canaries correct under teardown:** wait (bounded, with what it is waiting for printed) for the **engine-tagged** sessions of the previous process to disappear before judging, while still failing on a **genuinely foreign** session — an untagged or a different-owner session must still be caught (that is the known positive). Say what attribution the wait uses and why it cannot be spoofed by the foreign case.
2. **The regression:** a test that holds an engine-tagged session open past the probe window and asserts the canary waits rather than fails, beside the existing foreign case that must still fail — mutant: remove the wait → the held session goes red; widen the wait to ignore foreign sessions → the known positive goes red.
3. **One `changelog.d/` fragment** if behaviour ships.

**Not for this task:** the store, the gate script, any workflow file, any migration.

## Acceptance

- The canary waits for the tagged teardown and still catches a foreign session; both mutants red for the right reasons.
- The wait is bounded and prints what it waited for; `gofmt`/`go vet`/`go test ./engine/testutil/` (with the DSNs), the skip ledger.
