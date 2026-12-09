---
section: added
---
- **The worker exports `cleat_concurrency_slots_in_use` beside `cleat_concurrency_limit` and `cleat_desired_concurrency` (cleat#4665).** It is the runs occupying a
  concurrency slot (in flight minus held: a woken run waiting for its slot counts, a held run does not), recorded on every dispatch tick and while draining, and it
  reads 0 from startup. It refreshes within `--poll` at capacity and up to `--idle-pass-period` on an idle worker. Before it, a scrape showed the ceiling and the
  target but not the usage, so "at capacity and healthy" could not be told from "at capacity and stuck".
