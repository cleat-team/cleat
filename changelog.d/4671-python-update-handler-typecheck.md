---
section: changed
---
- **CI type-checks the Python SDK and the update-handler result type (cleat#4671).** `JsonText` is a
  `NewType` erased at run time, and nothing in CI ran mypy, so a change that let a bare-text handler
  type-check would have gone unnoticed. The Lint job now runs mypy 2.4.1 over `cleat_sdk` (34 errors
  fixed; measured 2026-12-08 with `mypy -p cleat_sdk --exclude cleat_sdk/_wit`) and over a fixture
  that pins the exact errors for bare text and none for `json_text`, `raw_json`, `None` and `-> JsonText`.
  Run it with `make -C python-sdk typecheck`.
