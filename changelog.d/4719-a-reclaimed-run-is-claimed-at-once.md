---
section: fixed
---
- **A run reclaimed from a worker that stopped is now claimed at once by the worker whose reaper reclaimed it (cleat#4719).** That worker claims it if it serves the run's task queue and has a free slot. It used to leave the run waiting up to one `--idle-pass-period` (30 s by default) after the reclaim, because the reaper woke no dispatch loop. Other idle workers are not woken and find the run at their next poll.
