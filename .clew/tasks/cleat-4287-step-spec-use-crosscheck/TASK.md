cleat#4287: a test cross-checks the specs stepped at the `s.step` call sites against the registry, so a spec the declaration scans cannot see fails by name

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/step_dispatcher_test.go` (or adds a sibling `engine/*_test.go` next to the registry check) and adds the cross-check plus its fixtures; it does not change production code. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration. Test-only — the changelog fragment is `none` unless the repo's rules say otherwise; say which.**

## Why this task exists

cleat#4287 (raised by cleat-review3 reading #4283): the step-spec registry check compares two readings of the same population — the package-level **`var x = stepSpec{`** declarations (read from the syntax tree) against the names registered by `registerStepSpec(&x)` in an `init()` (`engine/step_dispatcher_test.go:~282` reports "N registrations in the source but M specs in the registry"), and the regexp scan the stop-site guards use. **Both assume the declaration shape `var x = stepSpec{`**, so their agreement cannot see a spec declared as `var x = &stepSpec{…}`, built by a constructor, or inside a `var (…)` block the regexp misses: such a spec, never registered or never stepped, would pass all of them. The cross-check that fails in the other direction reads the **USE** — the `&X` arguments at the `s.step(ctx, m, &X, …)` call sites — and compares that set with the registry: stepped-but-not-registered fails; registered-but-never-stepped fails. It agrees with the existing checks on today's tree (cleat-review3: 17).

**Read at your head, and quote what you find:** the registry check and its helpers in `engine/step_dispatcher_test.go` (the syntax-tree declaration scan, the `init()` registration scan, the regexp scan, `stepSpecs`); every `s.step(ctx, m, &X, …)` call site in `engine/*.go` (grep `s\.step\(ctx, m, &`) and any call that passes something other than a literal `&X`; how the existing check builds its known-positive and net-zero rows (fixture files? in-memory parsing?).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4287` on a line of its own, whose body says "Closes nothing."**

1. **The cross-check:** collect the specs passed as `&X` at the `s.step(ctx, m, &X, …)` call sites (syntax tree, not a regexp; name every call site it cannot read, and say whether that is zero today), and compare that set with the registered set. **Both directions fail by name:** a stepped spec absent from the registry, and a registered spec no call site steps. Run it over the real tree as the net-zero row (state the count today).
2. **A known positive the existing scans cannot see:** a fixture — a spec declared as `var x = &stepSpec{…}` (or built by a constructor), stepped through `s.step`, and not registered — must be reported by the new check **by name**, while the existing declaration scan passes over it. Show all three results: the declaration scan green, the registration scan green, the new cross-check red with the name.
3. **State the relationship to the existing checks:** the new one reads use, they read declarations; none replaces another. If the new check subsumes a weaker one, say so and leave the old one in place for this task.
4. **Every claim is READ / MEASURED / UNMEASURED; the count of call sites and specs is derived, not quoted.**

**Not for this task:** any production change; changing the existing scans or their messages; the register list itself; any other guard; any migration.

## Acceptance

- The cross-check fails by name for both directions and passes on the real tree with the count shown; the known-positive fixture shows the declaration scans green and the new check red; no production file changes.
- `gofmt`, `go vet`, `go test ./engine/ -run 'Step|Spec|Registry'` (or the exact set you state).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
