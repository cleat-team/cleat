cleat#4356: a Python component's run-time `ModuleNotFoundError` carries a hint that the missing module was not imported at build time

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/component_cgo.go` (the component failure message at ~:1818-1820, or a helper called from there), a fixture under `engine/testdata/` if needed, and the tests beside the existing Python component tests; one `changelog.d/` fragment if the repo's rules count an error-text change (say which). **It is sequenced BEHIND `cleat-4259`** (which edits the same file's `goComponentCallback` guard at ~:1463-1471): if `cleat-4259-missing-callback-trap` or any PR changing `engine/component_cgo.go` is open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4356: when a Python workflow raises at run time, the component path reports the guest's raw text: `GuestReturnedError{Err: fmt.Errorf("host: component export %q failed: %s", entryPoint, resultStr)}` — `engine/component_cgo.go:1818-1820`, with `resultStr` carried verbatim from `componentCallRun` (the failed-outcome path :1807-1821), and the traceback's exception type and message survive (as `engine/a_python_workflow_that_raises_fails_the_run_test.go:85-89` shows). For the common case — `ModuleNotFoundError` because a module the workflow uses was never imported **at componentize-py build time** (a late import inside a function body) — the message names the module but not the cause, which no amount of reading the workflow fixes. NOTE: the build-time path (`cmd/cleat/build_python.go:421,472`) is a different, already-diagnosed case. The known-positive `late4` guest from #4266 is **not on develop** — build your own fixture. No golden test asserts the current message (checked).

**Read at your head, and quote what you find:** the failure path and `resultStr`'s construction; `engine/a_python_workflow_that_raises_fails_the_run_test.go`; `engine/testdata/pystdlib/` and the build helper `engine/python_wasm_e2e_test.go:441` (`compileWorkflow`); `engine/a_python_workflow_can_call_the_stdlib_functions_that_import_late_test.go`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4356` on a line of its own, whose body says "Closes nothing."**

1. **The hint:** when the guest's error text contains `ModuleNotFoundError`, append one sentence to the reported error: the module was not imported when the component was built, and it must be imported at the top level of the workflow module. **Keep the guest's original text verbatim** (the sentence is an addition, not a replacement). State where the check lives (the message site or a small helper) and why there.
2. **A fixture that produces it:** a Python workflow whose function body does a late import that the component build did not include, so the run fails at run time with `ModuleNotFoundError` — in `engine/testdata/` beside the existing Python fixtures, built with the existing `compileWorkflow` helper.
3. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - the fixture's run fails with the guest text **plus** the hint. **Mutant: remove the hint → red.**
   - a Python workflow that raises a different exception is unchanged (no hint appended) — quote the existing raises-test green. **Mutant: append the hint to every failure → red.**
4. **Changelog:** `changed:` if the error text is user-visible (say which).

**Not for this task:** the build-time diagnosis (`cmd/cleat/build_python.go`); the component build's import analysis; other languages' error text; `goComponentCallback`'s guard; any migration.

## Acceptance

- The hint appears only for `ModuleNotFoundError` and only as an addition; the fixture is built by the existing helper and fails at run time; both mutants are red and named; the existing raises-test is quoted green.
- `gofmt`, `go vet`, the engine component tests (state the set and any build tag).
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
