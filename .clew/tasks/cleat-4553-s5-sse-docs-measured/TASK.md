cleat#4553 slice 5 (docs): record the wait-and-poll measurement in the change-feed design, state SSE as measured-and-not-built, and name #4679 where the poll limit is decided; documentation only

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `docs/design/change-feed.md` (§7's SSE paragraph and cost-table row, §9's measurement table, §10's slice-5 bullet) and `docs/operations/change-feed.md`'s one closing clause that says "the design left as Not measured"; `docs/reference/change-feed.md` only if it still points at a "not measured" design statement (READ at your head and say). It must not run beside any other change-feed task or pull request, and in particular not beside a sweeper or setter task (which edits §6's "the only one built" clause and the same operations and reference pages): if you find one open when you start, stop and say so in your result. It changes no code, no test, no migration, and builds no server-sent events.**

## Why this task exists

`docs/design/change-feed.md` §7 (READ at `origin/develop` `9f2e37af`) still says "The measurement that decides whether SSE is worth a slice … **Not measured**", and §9's measurement table lists the poll cost as not measured. That is no longer true: slice 4 (#4768, merged) measured both the idle-waiter cost and the events-per-second share, and the operators' pages already carry the numbers — `docs/operations/change-feed.md`, the "Waiters: the cap and the poll cost" section, and `docs/reference/change-feed.md` line ~52. The design is the page that settles the decision (design §10 slice 5: "SSE, only if §7's measurement says so"), so it must not keep saying the deciding number does not exist. SSE itself is **not built**, and this task does not build it.

**Read at your head, and quote what you find:** design §7's SSE row and the paragraph under the table, §9's measurement table and its preamble ("Every row is not measured"), §10's slice 5; `docs/operations/change-feed.md`'s "Waiters: the cap and the poll cost" (the measured table and the events-per-second paragraph) — **it is the single home for the figures; copy no number that is not there, and carry the same caveats**; `docs/reference/change-feed.md` line ~52; cleat#4768's body (the measurement) and cleat#4679 (the poll limit and "build it only against a measurement of a loaded worker").

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing." and carries `no-changelog:` on its own line.**

**What to build:**
1. **§7 — the SSE paragraph.** Replace "Not measured" with a MEASURED statement that (a) names the source (the slice-4 pull request cleat#4768, 2026-12-03, one machine) and points at `docs/operations/change-feed.md#waiters-the-cap-and-the-poll-cost` for the full table; (b) gives the headline figures with the same qualifiers the operations page states: the 10 %-of-one-core share is crossed near **80 events/s per consumer** by linear interpolation (near 800 against one whole core, not probed), and the consumer client shares the process, so the cost is an upper bound on the worker's serving cost; (c) states the consequence plainly: **SSE is not built**, and this measurement does not by itself demand it — long-poll serves a consumer below that rate within the stated share; a slice is justified only above it; (d) states the second measured fact — the 15-connection pool is exhausted at **64** idle waiters, and at 256 an unrelated read's p95 is 243 ms against a 16.6 ms control — and that the cap is still 256, with a smaller cap or a concurrent-poll limit the owner's call, **decided at cleat#4679**. Keep the proxy, `EventSource` and fan-out cells **INFERRED** (they remain unmeasured); do not upgrade them.
2. **§7's table row** "idle cost per consumer (INFERRED, not measured)" becomes the measured statement (or loses "not measured") for long-poll, with the same pointer; the SSE column stays INFERRED.
3. **§9's measurement table.** The "poll cost at N waiters | §7" row becomes MEASURED, and the preamble's "Every row is not measured" becomes true of the table again — e.g. "Every row is not measured except the poll cost, measured 2026-12-03 as §7 records". Change no other row; leave the write-path rows unmeasured.
4. **§10 slice 5's bullet** keeps its number and gains the state: the measurement is in as §7 records, it does not demand SSE, and cleat#4679 decides the poll limit first.
5. **`docs/operations/change-feed.md`'s one stale clause** ("This is the number the design left as 'Not measured'") becomes true of the tree: the design now records it (§7). Add no numbers.
6. **`docs/reference/change-feed.md`** only if it says the design has not measured something this task settles; otherwise leave it and say so.

**Not for this task:** SSE itself, any code, any test, the sweepers, the "only one built" clause in §6 (a sweeper's task owns it), the retention setter, `ABI.md`, any changelog fragment (the body carries `no-changelog:`).

## Acceptance

- The design states the measured figures with the operations page's own caveats, and every copied number matches that page exactly (show a diff of the figures in the PR).
- SSE is stated not built; the condition under which a slice would be justified is stated; #4679 is named for the poll limit; the INFERRED cells are still INFERRED.
- `scripts/check-doc-consistency.sh` and `python3 scripts/check-plan-references.py` pass; no non-documentation file changes; the body carries `no-changelog:`.

CONTRACT.md is binding and wins where this file and it disagree.
