cleat#4050: the eventstore SSE test waits for the condition, not a fixed 2.5-second window

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `plugins/eventstore/a_read_and_stream_routes_work_on_every_dialect_test.go` only (the SSE wait and the pre-append wait), and one `changelog.d/` fragment only if the repo's rules count a test change (say which). It must not change the handler or any production code. It must not run beside another task or pull request changing that file: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4050. **Measured on #4046** (a PR touching no plugin): `TestReadAndStreamRoutesWorkOnEveryDialect/postgres` failed with `handleSSE on postgres: no SSE data line found in body: ""` — the two `appended` log lines were **3 seconds apart** against a **2.5-second** SSE window, so the append that the test waits for landed after the window closed. The test rests on two wall-clock budgets: a 200 ms sleep before the append and the 2.5 s window for the append plus one poll tick. A loaded runner outlasts them.

**READ at your head, and quote what you find:** the test's current budget (`context.WithTimeout(..., 2500*time.Millisecond)`), the 200 ms sleep, how the SSE body is written/read, and what the test actually asserts about the stream.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4050` on a line of its own, whose body says "Closes nothing."**

1. **Replace both fixed waits with bounded condition waits.** The pre-append sleep becomes a condition that the initial query has completed (or the first data frame arrived); the 2.5 s window becomes a poll of the SSE output until the second event's data line appears, with a generous bound that exists only as the **failure timeout**. No sleep-to-settle.
2. **The assertion does not weaken:** the test still proves the second event is streamed after the append; a timeout fails with a message naming the condition, the bound and what was received.
3. **A mutant proves the wait is real:** shrink the bound to near-zero in a scratch copy → the test fails with the new message (not a longer sleep).
4. **One `changelog.d/` fragment** only if the rules count a test change; say which.

**Not for this task:** the handler, other tests, other plugins' SSE tests (say if the same pattern exists there and leave it named).

## Acceptance

- The test passes on a loaded run because it waits for the condition; the failure message names what it waited for; the mutant reddens; the assertion is unchanged in strength; every claim is READ / MEASURED / UNMEASURED; `go test ./plugins/eventstore/...` passes with its output.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
