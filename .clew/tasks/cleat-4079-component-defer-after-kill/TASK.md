cleat#4079: a killed Python or C# component guest's defers — write the falsifying test first, then either the after-kill defer drain or a documented refusal with the misleading log fixed

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/component_cgo.go` (the component path's defer handling), `engine/backend_wasmtime.go` only where the kill sites must call a drain, their tests and fixtures, `ABI.md` and the tier documentation **only if** the component model cannot drain after a kill, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4079 (MEASURED on `develop` at `9cf95d35`): when the wasmtime backend kills a **core-module** guest it runs its defers (`runGuestDefersAfterKill`, `engine/backend_wasmtime.go:551`). The **component** path has no counterpart — its only drain is `componentRunGuestDefersAfterSuspend` (`engine/component_cgo.go:1594`), reached only from the suspend branch. A killed Python component guest (measured: 2 s fence, `spin_defer_workflow`, `cleanup.first` never called) loses its cleanup; C# behaves the same after a kill (and correctly after a suspend). The engine's generic fallback then logs a misleading `defer execution failed … "cleat_defer_<id>"` message — those exports do not exist on any guest.

**Read at your head, and quote what you find:** `runGuestDefersAfterKill` and its call sites (`backend_wasmtime.go:551,1079,1129,1137,1277` region); `componentRunGuestDefersAfterSuspend` and its suspend-branch caller (`component_cgo.go:1565,1594`); `python-sdk/wit/cleat.wit`'s `run-deferred` documentation; `engine/export_not_found.go` and the fallback pass's log; cleat#544/#548 (core modules are usable after a trap) and the issue's open question — whether wasmtime allows a component instance to be re-entered after a trap (UNMEASURED); the issue's fixture and commands.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4079` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **The falsifying test first.** Build the issue's Python fixture (`spin_defer_workflow`, `PYTHONPATH=python-sdk python3 python-sdk/scripts/build_wasm.py --entry <fixture>.py:spin_defer_workflow --output spin_defer.wasm` in a Linux container with `componentize-py`; the Go side ~30 lines with `WithWasmtimeExecutionTimeout` and `mockCaller`) and assert the `cleanup.first` call was made. It fails today for the measured reason; show it red. A C# twin is wanted if the harness allows it cheaply — say if it does not.
2. **Then the fix: give the component path an after-kill drain that mirrors the suspend drain's bracket** (`setDeferDrain`), called from the kill sites, if wasmtime permits re-entry after a trap — measure that first (the issue's open question). **If it does not permit it, do not fake it:** record the limitation in `ABI.md` and the tier documentation so a killed component's cleanup is not promised, and make the fallback's log tell the truth (no `cleat_defer_<id>` export claim). Say plainly which branch you took and why.
3. **Tests:** the falsifying test green on the branch you took; the suspend-drain test still green; a mutant that removes the drain (or the documentation change) showing the intended red.
4. **One `changelog.d/` fragment** (`fixed:` or `changed:` — say which).

**Not for this task:** the core-module defer path (unchanged), the instruction-limit kill (the wall-clock fence is the measured case; say if you extend it), any SDK behaviour change beyond what the fix requires, any migration.

## Acceptance

- The falsifying test was written first and is shown red; the fix or the documented refusal is in the PR with its measurement.
- No `cleat_defer_<id>` claim remains in a log for a component guest.
- `gofmt`, `go vet`, the touched packages' tests, the guards; the container build for the fixture is described with its image.

CONTRACT.md is binding and wins where this file and it disagree.
