cleat#4361 vet PY014: kill the not-TYPE_CHECKING mutant and silence noise on always-present modules

## Why this task exists

Follow-up from the review of cleat#4353 (the `cleat vet` PY014/PY015 warnings for imports that only run at run time). Two items were left out of that PR.

## For this task (issue cleat#4361, items 1 and 2)

1. **The surviving mutant.** `_module_level_imports` in `python-sdk/cleat_sdk/vet.py` skips the body of `if TYPE_CHECKING:` and walks its `else`, and the reverse for `if not TYPE_CHECKING:`. A mutant that stops recognising `not TYPE_CHECKING` survives the 78 tests, so an import in the `else` of `if not TYPE_CHECKING:` (which never runs) would count as a build-time import and silence a warning. Confirm the code handles it on your head; add the test that kills the mutant (an import in the `else` of `if not TYPE_CHECKING:` must NOT count) and demonstrate red-before with the mutant applied.
2. **PY014 on modules that are always present.** An in-function `import json`, `import os.path`, or `from datetime import ...` is flagged although the module is in every component (the SDK itself imports them), e.g. `examples/python-langchain/research_agent.py:153`. Decide between exempting the measured set (`INTERPRETER_BUILTIN_MODULES` only exempts modules compiled into the interpreter; the README's 72-name measured list is #4354) with a test that fails when it goes stale, or moving the example's import to top level (or both). A shipped example should not print a PY014 warning. Record the decision and its reason in the PR.

## Acceptance

- Tests for both items; red-before shown for the mutant and for the warning change. `scripts/lint.sh all` (or the relevant lint subset), python tests, and `git diff --check` pass where the environment allows; record any environment limitation as UNMEASURED. No database tests expected; if any test skips, add `scripts/skip-ledger.d/` fragment.
- PR: `Refs #4361` on its own line; READY PR; summary, verification with red-before, Deviations (or none), Not done, changelog fragment `changelog.d/4361-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
