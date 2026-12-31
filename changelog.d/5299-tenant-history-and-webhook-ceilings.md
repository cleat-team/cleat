---
section: upgrade
---
- **A tenant now has a ceiling on its registered webhook sources and on its stored history bytes, and both are on by default (cleat#5299).** Until
  now `plugins/tenantquota` limited workflow starts only, and a tenant with no `tenant_quota` row was unmetered, so nothing bounded how many webhook
  sources a tenant created or how much history it stored. `POST /ingest/sources` now answers 429 once a tenant has 100 live sources
  (`webhook_ingest_max_sources_per_tenant`, `0` is no ceiling), and `POST /api/workflows/:name/start` answers 429 once a tenant's stored history is
  10 GiB (`tenant_history_bytes_ceiling`, `0` is no default ceiling). Both are `--plugin-config` keys, not worker flags, and both defaults are
  choices rather than measurements of real tenants. History is the byte length of the twelve payload columns of `event_history` plus compacted
  history; on PostgreSQL compacted history counts only while the workflow still has `event_history` rows. SQL Server counts UTF-16 bytes, so the same
  history reaches the ceiling about twice as soon there. A per-tenant ceiling is a `tenant_quota` row with `resource = 'history_bytes'` (the limit in
  `limit_count`, in bytes; `enforce` false exempts the tenant). The history ceiling fails closed: a start whose tenant cannot be measured is
  refused with 503, unlike the start-rate quota, which still fails open. It bounds starting more workflows, not writing: running workflows, schedules,
  triggers, child workflows and re-runs are not stopped. With `--plugin-db` the plugin database has no `event_history`, so the default history ceiling
  is switched off for that process with an ERROR log, and a worker that sets `tenant_history_bytes_ceiling` explicitly there refuses to start. A
  `--shards-file` worker counts only the admin shard; set the key to `0` there. A malformed value for either key stops the worker. The history scan's time limit defaults to 89 s (384 s on SQL Server, where the measured scan is slower); a tenant whose scan runs past it is refused with 503 until the operator raises `tenant_history_bytes_measure_timeout_seconds`. A single start waits at most 45 s for a scan, so its reply is written before the default 60 s `--http-write-timeout`; past that it gets 503 with `Retry-After`, and the scan keeps running and is served to the retry. See `docs/reference/worker-config.md`, "Keys read by bundled
  plugins".
