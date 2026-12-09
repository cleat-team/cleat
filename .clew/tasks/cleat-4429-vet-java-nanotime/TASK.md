cleat#4429: `cleat vet --lang java` flags `System.nanoTime` after measuring what it means for replay — a monotonic clock, not assumed to be a wall clock

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/vet_java.go` (`forbiddenJavaPaths`'s table and the scanner only if a shape needs it) and its tests, and one `changelog.d/` fragment only if the repo's rules count a vet rule (say which). It must not run beside another task or pull request changing `cmd/cleat/vet_java.go`: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4429. **READ, verified at `develop`:** `cmd/cleat/vet_java.go:202` carries `J001` for `java.lang.System.currentTimeMillis` ("wall-clock time is non-deterministic across replays"), and the string `nanoTime` appears **nowhere** in the vet. So a Java guest calling `System.nanoTime()` is not flagged.

The issue is precise about why a rule is not obvious: `nanoTime` is **monotonic**, not a wall clock — its value still differs per process, but the rule's message must say what is actually true, not copy J001's wording. **Measure first.**

**READ at your head, and quote what you find:** the whole `forbiddenJavaPaths` table and `findForbiddenJavaPaths` (the dotted-chain and bare-call (static import) shapes, and how comments/strings/block interiors are excluded — the file's own opening examples); the existing property tests in `java_build_refuses_nondeterminism_test.go`; and anything in `docs/` that states the determinism contract for time.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4429` on a line of its own, whose body says "Closes nothing."**

1. **MEASURE first:** what a Java guest actually sees from `System.nanoTime()` under the current runtime, on a first run and on **replay**. Use the existing Java guest test harness; record the value class (host monotonic clock, virtualized, or unavailable) with the test name and its output. State in the PR what the measurement shows and what rule it justifies.
2. **Add the rule in J001's shape** (a table entry with its own code and a message that states what the measurement showed — monotonic-process time, non-deterministic across replays), **with the suggestion the SDK actually offers** (READ the Java SDK for the deterministic-time call before naming one; if there is none, say so and point at `h.Now()` or the honest alternative).
3. **Do not trust a naive string match:** the rule must be reached through the same resolution the file documents (dotted chain, and the bare call reachable through a static import), and the documented negatives (comment after code, string literal, block interior) must stay unflagged.
4. **Tests:** a known positive (`System.nanoTime()` flagged with its code); negatives (comment, string literal, block interior, and `nanoTime` as a method name on another receiver); the bare-call-via-static-import positive. **Mutant:** delete the table entry → the positive reddens; drop the comment exclusion → a negative reddens.
5. **One `changelog.d/` fragment** if the rules count a vet rule; say which rule decides.

**Not for this task:** runtime changes, other languages' vets, the SDK, cleat itself.

## Acceptance

- The measurement is recorded and the rule's wording matches it; the positive and all documented negatives are pinned by named tests; the mutants are red and attributed; every claim is READ / MEASURED / UNMEASURED; `go test ./cmd/cleat/...` passes with its output; `gofmt -l` is empty for touched files.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
