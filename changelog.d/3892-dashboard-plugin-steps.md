---
section: fixed
---
- **The dashboard showed a plugin call as an empty `plugin_call` row and priced none of them (cleat#3892).** A call through the bundled `llm` plugin is recorded as
  type `plugin_call`, with the model's answer in `plugin_output`, not as a `call` with `service: "llm"`. The workflow timeline therefore printed `plugin_call` twice
  and nothing else, and the cost panel and the dashboard's cost summary answered "No LLM calls detected" for a run made entirely of `llm.chat` calls (measured
  2026-12-27, headless Chrome against the `ai-agent-platform` example's `/history`). The timeline now labels a plugin call `plugin.func`, with its input and
  output collapsed and its error shown, and the cost views read the plugin's `usage` and `cost` (float dollars, not the legacy shape's micro-dollars), marking a
  total `≈` when the plugin priced a model it has no rate for. The payloads shown are what `/history` serves, which redacts values under secret-looking JSON
  keys and whole-value JWTs, and not free text typed into a prompt.
