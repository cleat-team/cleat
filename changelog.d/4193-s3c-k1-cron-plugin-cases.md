---
section: added
---
- **The cross-SDK host-call conformance suite now measures the cron and plugin calls (cleat#4193).** Four K1 case files cover
  `durable-schedule-cron`, `durable-list-crons`, `plugin-call` and `plugin-call-streaming` on the Go and Python script guests: the value each
  answers, its recorded replay, a replay divergence, the unconfigured-store refusal, the refused arguments and the defer-segment refusal. Their
  eight identities move from `listed` to `covered` in `tests/hostcalls/inventory.json`; `durable-delete-cron` and `fetch` were listed pending
  on cleat#5176 and cleat#5166, and both were covered later in this release (cleat#5195, cleat#5222). The Go SDK's `cleat_fetch` stays a recorded `permanent:` row,
  because its `Fetch*` methods go through `cleat_call`.
