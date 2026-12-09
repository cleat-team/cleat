cleat#4430: there is no vet for TypeScript guests — measure what `Date.now` and `performance.now` do on replay, then add the rule that measurement justifies

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds `cmd/cleat/vet_ts.go` (a new checker in `vet_java.go`/`vet_rust.go`'s shape), registers it for `--lang ts` in `cmd/cleat/main.go`'s language dispatch, and adds its tests; one `changelog.d/` fragment only if the repo's rules count a vet rule (say which). It must not run beside another task or pull request changing `cmd/cleat/main.go` or adding a vet file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4430. **READ, verified at `develop`:** there is no TypeScript vet at all — nothing under `cmd/cleat` handles `Date.now`/`performance.now`; the only TS-related vet surface is the build test. A TS guest can therefore use nondeterministic time with no warning, while Java (`J001`) and Rust have checkers.

**The rule is not knowable before the measurement**: what a guest actually sees depends on the runtime the TS guests run on (and whether those functions exist there at all). **Measure first, then write the rule the measurement justifies — or say there is none.**

**READ at your head, and quote what you find:** which runtime serves TS guests and how the build path runs them (the TS build code and its tests; `cmd/cleat/build_ts_test.go` and the `--target ts` path); `vet_java.go`'s opening doc (the shape, comment/string exclusion, dotted-chain and bare-call resolution) and `vet_rust.go`'s note on why it does not copy it; `cmd/cleat/main.go`'s language dispatch; and the TS SDK for the deterministic-time call, if one exists.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4430` on a line of its own, whose body says "Closes nothing."**

1. **MEASURE first:** what a TS guest sees from `Date.now()` and `performance.now()` — on a first run and on **replay**: host clocks (values differ per run/replay), deterministic values, or absent/throwing. Record each with the test and its output. State which engine/runtime the measurement is against.
2. **Write the rule the measurement justifies.** If the functions are nondeterministic host clocks, a checker in `vet_java.go`'s shape with a message that names the actual behaviour and the deterministic alternative the TS SDK offers (READ it; if none, say so). If they are absent or throw at runtime, **say so and do not ship a false rule** — record the finding and close the gap with the honest statement instead. The decision and its evidence are the deliverable; a rule is expected only where it is true.
3. **The checker's shapes:** comments and strings excluded, member calls (`Date.now()`, `performance.now()`) and the obvious aliasing handled only as far as the file's approach can honestly claim (say what it cannot see).
4. **Tests:** a known positive per measured function (or the absence test), negatives (comment, string), and the registration test that `--lang ts` now runs the checker. **Mutant:** remove the rule → the positive reddens (or, for the absence finding, remove the message line → its test reddens).
5. **One `changelog.d/` fragment** if the rules count a vet rule; say which.

**Not for this task:** changing the TS runtime, adding runtime shims, other languages' vets, the SDK.

## Acceptance

- The measurement is recorded for both functions with its engine named; the rule (or the documented absence) follows from it; the tests and mutant are named with their output; every claim is READ / MEASURED / UNMEASURED; `go test ./cmd/cleat/...` passes; `gofmt -l` is empty for touched files.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
