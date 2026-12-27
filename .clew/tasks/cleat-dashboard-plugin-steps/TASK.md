cleat#3892: the dashboard shows plugin-call steps (llm.chat etc.) and reads plugin-call cost, with redaction

Read cleat#3892 and the code at your base: `engine/types.go` (`EventRecord`'s `plugin_name`, `plugin_func`, `plugin_input`, `plugin_output`, `plugin_error`), `web/src/lib/types.ts`, `web/src/components/EventTimeline.svelte` (`eventLabel`, the template rendering `ev.request`/`ev.response`), `web/src/lib/cost.ts` (`tryParseLlmEvent` requiring `type === 'call' && service === 'llm'`), `web/src/components/CostPanel.svelte` (or wherever the cost panel reads it), their tests (`cost.test.ts`, `api.test.ts`, component specs), and the history API's egress redaction (cleat#3584) to see what the API already redacts on the way out. One PR:

**1. First, confirm the shape with a real run.** Load (or record a fixture of) a run whose llm call came through `plugins/llm` — recorded as a `plugin_call` with the model output in `plugin_output` — and confirm by reading the API response and the dashboard rendering that the timeline drops it and the cost panel finds no `llm.chat` call, before changing anything. Record what you measured.

**2. Show plugin calls in the timeline.** Add the plugin fields to the TS `EventRecord` type; give `eventLabel()` a `plugin_call` case (label `plugin.func`); render `plugin_input`/`plugin_output` collapsed (and `plugin_error` when present), with no raw unredacted payload before checking part 4.

**3. Read plugin-call cost.** Teach `tryParseLlmEvent` the `plugin_call` shape (`plugin_name === 'llm'`, `plugin_func`, `plugin_output`) with a fixture recorded from a real run; make `CostPanel` and the dashboard's cost summary count `llm.chat` calls made through the plugin. Keep the existing `call`/`service: 'llm'` shape working if any older runs have it.

**4. Redaction before anything is shown.** `plugin_input`/`plugin_output` for `llm.chat` hold full prompt and completion text, and only `api_key` is `SecretOnlyFields`. Whatever the dashboard renders must go through the same egress redaction as the history API (cleat#3584) — if the API already redacts those fields, show it and add the test; if it does not, redact at the API boundary (name the file in the PR) or before rendering. Add a test of its own: a planted secret-like value in a prompt must not appear in the rendered step when redaction is on.

Verify: the `web` test suite (the dashboard's test command at your base), the relevant Go history-API tests if any API code changes, `gofmt -l` on touched Go files, `go vet ./...`, `go build ./...`, the repo's tree-scanning guards; state commands and result lines. Mutants where practical (e.g. the `plugin_call` case removed reds the timeline test; the redaction skipped reds the planted-secret test) red before and restored. State what of this is MEASURED in a browser/dashboard and what is UNMEASURED. One `changelog.d/` fragment if the repo's changelog rules count it; otherwise `Changelog: none - dashboard fix` with the reason.

Not in scope: a new history API shape, the llm plugin's own behaviour, other plugins' dashboards, migrations, live model calls.

PR: READY; `Closes #3892` on its own line; `Refs #3584`; body Summary, Verification (commands and result lines), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-dashboard-plugin-steps`; merge by the agent; never merge on red.
