cleat#4672: measure what a Python guest's update handler sees when the host fails its bare-text result, and land the answer where the SDK docs state the guarantee

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds no production code; it edits one documentation passage (`docs/reference/sdk-api.md` or `docs/how-to/call-an-update.md`, whichever states the bare-text rule) with the measured result, and adds or extends a test fixture only if the measurement needs one committed. It must not run beside another task or pull request changing those documents or the Python SDK's update path: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4672 (a #4615 unknown, recorded 2026-12-03): the host refuses a bare-text update result in `completeUpdateStep.Fresh` (`engine/updater.go:273-293`): `if errMsg == "" && result != "" && !json.Valid([]byte(result)) { errMsg = notJSONUpdateResult(result); result = "" }` (:463-465 builds *"an update handler's result must be a JSON document; got %q"*), the event records `UpdateError` (:311-318), and `writeUpdateOutcome` (:532-548) returns **0** when the failure was itself stored. So by reading, the guest's `complete_update` gets 0, `_check_host_result` (`python-sdk/cleat_sdk/host_calls.py:493-520`) does not raise, and **the Python handler returns normally** — while the promise is rejected and the request row carries the error. **That is inferred, not measured**: the in-memory `probeUpdateStore` bypasses the JSON check. The existing tests pin the rejected outcome and promise (`engine/a_failed_update_outcome_fails_the_update_test.go:190`, `cmd/cleat-worker/a_plain_text_update_result_fails_the_update_on_every_dialect_test.go:180-187`) but **not what the guest sees**.

**Read at your head, and quote what you find:** the host refusal and its return value; `_handle_update` (`host_calls.py:3026-3050`), the dispatch (`:3207-3222`) and `_check_host_result` (`:493-520`); the two tests above; the docs passage that states the rule.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4672` on a line of its own, whose body says "Closes nothing."**

1. **Measure, on a real guest:** a Python update handler that returns bare text (through a `# type: ignore`) on a **real worker and real PostgreSQL** — the chaos harness (`CLEAT_CHAOS_GUEST=python`, `tests/chaos/env_test.go:164-224`'s `buildPythonGuest`) or the component path `engine/python_update_handler_round_trip_test.go` / `python-sdk/examples/update_claim_workflow.py` with `compileWorkflow` (`engine/python_wasm_e2e_test.go:441`) — and **record exactly what the guest observes**: the `complete_update` return value, whether the SDK raises, whether the handler continues or an exception escapes, and what the promise/request state is at the end. Every claim MEASURED with the command; anything you could not observe is UNMEASURED and says what would.
2. **Land the answer:** update the docs passage that states the bare-text rule to say what a Python guest sees — the code, not the hope. Quote before/after.
3. **A test that pins the guest-side observation** if it can be made stable in CI (the cheapest honest form: the component round-trip test asserting the measured guest-side behaviour); if not, say why and leave the measurement in the PR body and the docs.
4. **Changelog:** `none` if docs-only; say which.

**Not for this task:** changing the host's refusal; changing the SDK to raise; the promise/row semantics (already pinned); any migration.

## Acceptance

- The guest-side observation is measured with the command and its output, or each unobservable part is UNMEASURED with what would measure it; the docs state the measured behaviour; a test pins it where stable; no production change.
- The docs and any test file build/lint as the repo requires.
- Nothing is promoted or deployed.

CONTRACT.md is binding where this file and it disagree.
