cleat#4464: the pip skip message names the interpreter pip is bound to, not python3's — and names both when they differ

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat/vet_python_hint.go` (`pythonVersionOnPath` or a sibling it adds) and `cmd/cleat/an_agent_python_requirements_txt_resolves_test.go` (the skip message), their tests, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4464 (measured during the 0.6.0 gate, 2026-11-24): when `pip download` refuses a requirements.txt because pip's interpreter is too old, the test skips with **`pip on PATH is bound to a Python older than the SDK needs (>= 3.10): <version>`**, and `<version>` comes from `pythonVersionOnPath()` (`cmd/cleat/vet_python_hint.go:59`), which runs **`python3`** — not the interpreter **pip** is bound to. Measured: a venv with Python 3.12.15 and no pip put pip on a later PATH entry bound to an older Python, and the message read *"pip on PATH is bound to a Python older than the SDK needs (>= 3.10): 3.12.15"* — 3.12.15 is not older than 3.10, and the interpreter that actually was too old is not named. The skip site is `an_agent_python_requirements_txt_resolves_test.go:59-62`.

**Read at your head, and quote what you find:** the skip site; `pythonVersionOnPath` and where else it is called (`vet_python_hint.go`); `pip --version`'s output shape (`pip X from <path> (python 3.Y)`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4464` on a line of its own, whose body says "Closes nothing."**

1. **Report pip's interpreter, not python3's:** read it from `pip --version` (the `(python 3.Y)` field) and print that in the skip; **when it differs from `python3`'s, name both**, since two interpreters on PATH is the usual cause. Keep `pythonVersionOnPath` for the hint that is genuinely about python3 (`vet_python_hint.go`'s import hint) and say which call site uses which.
2. **A case where they differ:** a test whose `pip` and `python3` resolve to different versions asserts the message names **pip's** version (and python3's when they differ). **Known positive:** against the current message, the new case fails — show it red before the fix.
3. **One `changelog.d/` fragment** (`fixed:` — the skip names the right interpreter).

**Not for this task:** the hint's other branches, the SDK's `requires-python`, the gate's PATH handling, any migration.

## Acceptance

- The skip names pip's interpreter (and both when they differ); the new test case is shown red on the old code and green on the new; the existing hint's python3 use is explained; `gofmt`, `go vet`, `cmd/cleat`'s tests.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
