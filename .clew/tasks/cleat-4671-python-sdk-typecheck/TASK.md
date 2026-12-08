cleat#4671: CI type-checks python-sdk, and a fixture proves mypy rejects a bare-text update handler — the JsonText guarantee stops being invisible

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `python-sdk/` (its `pyproject.toml` dev extras and config, a type-check fixture under `python-sdk/tests/` or a small script under `python-sdk/scripts/`, the SDK sources only where mypy reports errors), `Makefile` (a `typecheck` target if added) and `.github/workflows/ci.yml` (one type-check step in the Lint job). It must not run beside another task or pull request that changes `python-sdk/` (cleat#4526's PR #4862 changes `build.py`, `scripts/stamp_metadata.py`, `examples/` and `tests/` there) or `.github/workflows/ci.yml`: if you find one open when you start, stop and say so. No migration. The workflow edit meets the owner-push lane described below.**

## Why this task exists

cleat#4671 (measured 2026-12-01): `JsonText` — the Python update handler's result type (cleat#4615) — is a `typing.NewType` erased at run time, so a handler returning bare text is a type error **only for someone running mypy or pyright over their own workflow**; nothing in this repository checks that the type works. Measured: mypy 2.4.1 rejects the bare forms (`h.register_update_handler("bare", lambda p: "done")` → `arg-type` + `return-value`; a `def typed(payload: str) -> str` → `arg-type`) and accepts `json_text(...)`, `raw_json(...)`, `None` and `-> JsonText`, with `MYPYPATH=python-sdk --ignore-missing-imports --follow-imports=silent`. **Not measured: whether the SDK itself type-checks** — `--follow-imports=silent` hid every error inside `cleat_sdk`, and that number decides the size of this item. No `[tool.mypy]`/`[tool.pyright]` exists; CI's Python lint is `ruff check python-sdk/` only. (Harness detail from the issue: mypy 2.4.1 needs a writable `--cache-dir` — a read-only mount made its first run crash with `INTERNAL ERROR`.)

**Read at your head, and quote what you find:** `python-sdk/pyproject.toml` (dev extras, `requires-python`, `[tool.ruff]`, `[tool.pytest.ini_options]`); `python-sdk/Makefile`'s `lint`/`test` targets; `cleat_sdk`'s `register_update_handler`, `JsonText`, `json_text`, `raw_json`; `.github/workflows/ci.yml`'s Lint job (the ruff step ~:1814-1825) and the `test-python` matrix job; `python-sdk/tests/`' existing layout; `docs/how-to/call-an-update.md` and `docs/reference/sdk-api.md`'s statements that the guarantee is static.

## For this task

**Deliverable: ONE branch. READY when a PR exists; the workflow push caveat applies.**

1. **Measure first, and report the number:** run mypy over `python-sdk/` (not silent-follow) and report the error count in the PR/result. **Then make the check real:**
   - **The fixture that proves the guarantee** (mandatory): a small typed module under `python-sdk/tests/` (a `.py` not collected by pytest, or collected and skipped-by-marker — say which) with the issue's bad forms and good forms, plus a check that runs mypy on it and asserts **exactly** the expected errors appear for the bad forms and **none** for the good ones (`json_text(...)`, `raw_json(...)`, `None`, `-> JsonText`). It must be runnable locally (`make typecheck` or a named script) and in CI.
   - **The SDK itself:** reach **zero mypy errors over `python-sdk/cleat_sdk`** if the measured count is small enough to fix within the time box; if it is not, do not silence them with blanket ignores — record the count and the top files under Deviations, add the step over the fixture only, and name a follow-up issue number (file it) for the SDK-wide pass. The fixture check is not optional either way.
   - **Pin the checker:** add mypy (the version the issue measured, 2.4.1, or a later one — say which) to `python-sdk`'s dev extras, and a `[tool.mypy]` section with the flags the run uses; `--cache-dir` to a temp path in CI.
2. **Wire it into CI:** one step in the Lint job (`pip install ".[dev]"` already exists for the python jobs — keep the step self-contained: install the extra, run the check). Do not add a new required check; the step sits in the existing job.
3. **Prove the check can fail:** comment out one good form in the fixture (making a bare-text handler pass) and show the check red with mypy's message; revert. Report the red output.
4. **The push caveat — read it twice.** No agent token has pushed a `.github/workflows/` change: every workflow-touching PR this cycle came from the owner's clone. Make the whole change, commit it, run the local check. Attempt the push. **If it succeeds, open the PR READY (`Refs #4671`, body "Closes nothing.") and report its number. If it is refused for workflow scope, stop: leave the branch and commit untouched and report the branch, the full commit sha, the exact refused push command, and the PR you would have opened.** Never claim a PR you could not push.
5. **One `changelog.d/` fragment** (`changed:` — CI type-checks Python update handlers); the docs' "static and not enforced in CI" statements become false — update the exact sentences in `docs/how-to/call-an-update.md` and `docs/reference/sdk-api.md` and quote them before/after.

**Not for this task:** pyright; ruff rule changes; the Go/Java/Rust/C# SDKs; the runtime refusal for bare text (cleat#4611); any migration; any other workflow file.

## Acceptance

- The measured SDK error count is in the body; the fixture check runs and is pinned to the exact expected errors; the SDK-wide bar is met or the count is recorded with a filed follow-up; the step is in the Lint job; the check is shown red when a good form is broken.
- The push outcome is stated exactly: a PR number, or the refused push verbatim with commit sha and branch.
- What the task asks for is built, or the PR/result says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
