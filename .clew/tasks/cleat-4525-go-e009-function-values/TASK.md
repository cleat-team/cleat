cleat#4525 Go E009: allow local-literal calls and analyse named functions used as values

## Why this task exists

Go's closure analyzer refuses every call through a function value with E009 (`internal/closure/closure.go:736`). cleat#4525 measured on release/v0.6.0 that the runtime does not need the blanket refusal: local literal bodies are already validated in place, and only named functions used as values escape analysis; Python's vet already analyses referenced functions. The blanket rule forces unnatural code (e.g. `AddStepCall` exists to dodge it).

## For this task (issue cleat#4525, proposal 1–4)

Implement the issue's proposal:
1. Do not flag calls through a local variable whose every assignment is a function literal in the same function — its body is already validated by the existing closure walk.
2. Treat any function referenced as a value inside the closure (`f := g`, `apply(g)`, method values) as reachable, and analyse its body (the Rapid Type Analysis rule, as Python's vet does).
3. Keep E009 only for function values that come from outside the analysed packages (do not port the graph to SSA unless the plan shows it is necessary; prefer the smaller change).
4. Docs: `docs/reference/error-codes.md` lists E009 as **Warning** though it fails the build (exit 1). Fix the severity row and rewrite the E009 section to describe what remains.

Verify the issue's measurements are still true on your head (the closure code was read earlier at `internal/closure/closure.go:736`). Add/extend tests in `internal/closure` covering: a local closure calling another local closure passes; a forbidden call inside a local literal body still fails with its own code (e.g. E003 for `time.Now`, not E009); a named function used as a value (`f := stampNow; f()`) and passed as an argument (`apply(stampNow)`) is analysed, so a forbidden call inside it fails and no E009 is emitted; a function value from outside the analysed packages still raises E009; method values; and update the existing E009 test (`internal/closure/closure_test.go:471-482`) deliberately to the new rule, saying why. Record each new assertion's red-before (new passing shapes fail with E009 before; newly analysed forbidden bodies are missed before).

## Acceptance

- `Refs #4525` on its own line; READY PR; summary, verification with red-before, Deviations (or none), Not done, changelog fragment `changelog.d/4525-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
