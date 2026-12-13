---
section: added
---
- **`GET /api/openapi.json` now types the rest of the run surface: signals, cancels, retries, promises, routing, tags, allowed
  signals, query state, the DAG, the change feed, updates and the SSE stream (cleat#4877).** The twenty-three operations left on
  the placeholder publish a success body as a reference to a declared component — `SignalReplyWire`, `SettleReplyWire`,
  `RetryReplyWire`, `ReprocessReplyWire`, `PromiseInfoWire`, `RoutingRuleWire`, `RoutingWriteReplyWire`, `TagWriteReplyWire`,
  `WorkflowTagsWire`, `AllowedSignalsWire`, `DAGWire`, `QueryStateKeyWire`, `QueryStateMapWire`, `ChangeFeedPageWire`,
  `UpdateReplyWire`, `SSEStream` and the shared `StatusReplyWire` — with the two-shape replies (`GET /api/workflows/{id}`, and
  `/query` with and without a key) published as `anyOf`. Their request bodies are declared components the handlers decode into,
  with requiredness taken from what each endpoint enforces rather than from a struct tag, and every response header the handlers
  set (including the SSE stream's three and the conditional `X-Run-Status` and `X-State-Version`) is documented.
