# Contract: cleat-4885-step-throughput: the end-to-end step-throughput benchmark (cleat#4885)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `docs/benchmarks/step-throughput.md` (new) or a clearly-marked section appended to `docs/benchmarks/throughput.md`.
- `testdata/step-throughput/` — guest source, a run script or Makefile target, and the raw rows; a `Makefile` target if that is where bench targets live.
- One `changelog.d/` fragment per `changelog.d/README.md` **only if** a docs/benchmark change needs one (read the rules; docs/ is not a counted path, testdata may be — follow what the guard says).
- **Not** any engine, worker, SDK or store change; the dashboard; `.github/workflows/`; any migration; `go.mod`/`go.sum` unless a bench-only tool needs one (say so). **CONTRACT.md wins where this file and the task disagree.**
- **Every claim carries READ, MEASURED or UNMEASURED; a performance number is MEASURED only on the machine it ran on, and never a public claim.**

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger`, or any `ws1-*`, `ws-cleat-*` or `wt*` container.
- **Start one PostgreSQL container of your own** (a fixed tag, e.g. `postgres:17`) on a non-default port; remove it and its volume at the end; state both. Start no other container. Never reuse another task's database.
- **Kill only a process you started, found by its process id. Never `pkill -f` or `killall` by a pattern.**
- **Bound every wait** — the guest loop, the worker readiness, the database — with a timeout; a hang is a failure with its output, not a sleep.
- Before the FIRST push: build the worker and the guest at the head; run the benchmark end to end once; `bash -n` on any script; the repo's guards. A check you did not run is UNMEASURED.
- A benchmark run is a measurement, not a guard: the numbers go in the doc, not into a CI threshold (unless the repo already has a bench target — then follow it).

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer reads the doc, the harness and the numbers and labels what it could not settle as UNMEASURED.

## Other

- **`Refs #4885` on a line of its own; the body says "Closes nothing."** READY, not a draft.
- The body carries: the hardware/version block; the commands; the numbers (steps, seconds, p50, max, CPU); the bottleneck with evidence or UNMEASURED; the tolerance; what it does not measure; Deviations (or "none"); Not done; containers (what was started and removed).
- **Time:** 180-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last.
- **The branch is `feature/cleat-4885-step-throughput`** and nothing else. **Merge is by the agent.**
