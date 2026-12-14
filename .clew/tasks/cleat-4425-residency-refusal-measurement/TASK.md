cleat#4425 (measure first): how often does a full residency budget refuse a wait?

**Scope, first line: a measurement and a decision memo — no eviction code.**

## Why this task exists

#4425 proposes evicting the held run that wakes furthest away when a newcomer does not fit. Its own text says measure before building: if the `memory` refusal is rare at the default budget, the eviction races (its wake, a cancel, a terminate) are not worth it.

## For this task

1. Measure how often the memory budget refuses a wait at the 20% default, from `cleat_resident_refusals_total{reason="memory"}` beside `cleat_resident_memory_charged_bytes` and `cleat_resident_memory_budget_bytes`. State the window and the workloads behind the numbers (the existing residency harness, or the dogfood worker's own metrics if a window exists — say which).
2. Produce the decision memo as a design note (`docs/design/`) or an issue comment: refuse-rate measured, the eviction's three races named, and a recommendation (build / do not build / build only if X).
3. If the measurement shows the refusal is frequent and material, say what the eviction would have to prove (the three races) and hand it to a follow-up issue naming one filer.

## Not for this task

- Implementing eviction.
- Changing the budget default.

## Acceptance

- `Refs #4425`. `no-changelog: measurement and a design note` (or the fragment if a user-visible metric changes).
- The body carries: the measurement with its window and workload, the memo, Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
