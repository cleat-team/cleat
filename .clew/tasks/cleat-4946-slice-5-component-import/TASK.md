cleat#4946 slice 5: the component import reader and the measured `wit:` mapping

**Scope, first line: the component-artefact half of the capability validator, and the registry's `wit:` entries (R8/R8b). No tier-admission changes.**

## Why this task exists

`docs/design/tier-capabilities.md` §7 R8: every function declared in every interface world `cleat-workflow` imports in `python-sdk/wit/cleat.wit` must map to exactly one live registry id through its `wit:` entries, and every `wit:` entry must name a function the file declares; R8b: every other tracked `*.wit` declaring package `cleat:host-calls` is a function-level subset of the source; §3.2: a row with no `wit:` is core-module-only and never enters a component's required set. Slices 1–3 built the registry, the served form and the validator for core modules; a **component** artefact's required set cannot be derived yet (E7), which is why slice 3 exempted component runs.

## For this task

1. **A component import reader**: derive a component's imported functions (the component-model import section) — the analogue of `StrictImportList` for core modules — with its own strict-decoding tests (truncation, malformed sections, unknown forms refused by name).
2. **The `wit:` mapping in the registry**: add `wit:` to every registry row whose call has a component form (the §3.2 predicate; E5 lists the exports with none — those rows keep no `wit:`), measured against `python-sdk/wit/cleat.wit` rather than guessed.
3. **The guards**: implement R8 and R8b as tests: (i) every WIT function maps to exactly one live id; (ii) every `wit:` entry names a declared function and no row names a function twice; R8b over every other tracked `*.wit` with package `cleat:host-calls` (the cs `engine/testdata/csharp_defer_order/wit/cleat.wit` fixture must be checked as a subset, and if the first run is red, report the finding rather than smoothing it).
4. **Wire the reader into the validator** so a component artefact in `serve` mode gets a required set from its imports + the mapping; say what still cannot be derived and why.
5. Do not change admission, the pool record or the claim-time check (slices 3a–3c are merged and behaviour-stable).

## Acceptance

- `go build`, `go vet`, targeted suites and the tree-scanning guards green; each guard test's red-before (a WIT copy with one added function, a row naming a nonexistent function).
- The component reader's refusals are by name, like `StrictImportList`'s.
- One changelog fragment (validator coverage) or the policy line.
- `Refs #4946`, `Refs #4930`.

CONTRACT.md is binding and wins where this file and it disagree.
