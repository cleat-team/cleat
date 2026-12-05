---
section: added
---
- **The `eventstore` plugin gains workflow-callable `read` and `append` (cleat#4518).** `read` returns a
  stream's events in sequence order, at most 100 per page or an encoded page below a 24 KiB budget
  (whichever comes first), with a `next` cursor and a `too_large` entry — carrying its size, never a
  truncated body — for an event that cannot fit a page; a `read` response and an `append` request are
  both capped at 32 KiB after marshalling, and a stream id over 255 UTF-8 bytes is refused. `append`
  writes one event and deduplicates it by (tenant, function, workflow, run, step): a re-execution
  replays the stored sequence instead of writing a second event, and an empty `RunID` means no dedup.
  Dedup tokens are kept 30 days and swept by the plugin's existing background job. Per tenant, `append`
  is bounded at 100,000 events / 256 MiB of stored events and 50 writes/s (the rate is per worker
  process). Stored events are plaintext while history seals; there is no separate audit row. A quota
  or rate refusal replays a stored result, so a re-execution of a write that committed still answers it.
