cleat#4885 (remainder): measure wake latency and parked-run capacity, end to end, with WASM and a real database in the path

**Scope, first line: two measurements and one document. No engine, worker or SDK behaviour changes.**

## Why this task exists

`docs/benchmarks/step-throughput.md` covers one of #4885's three quantities and explicitly leaves the rest with the issue: **wake latency** (an event that makes a run runnable → the first instruction of its next step) and **parked-run capacity** (how many held runs a worker holds before the limit bites), each with a real WASM workflow and a real database. The step-throughput harness and its honesty conventions (`testdata/step-throughput/`, MEASURED/DERIVED/READ/UNMEASURED labels, raw rows in a jsonl file, a report script) are the model to reuse.

## For this task

1. **Wake latency**, on PostgreSQL 17 first (NOTIFY), with WSAM in the path:
   - three triggers: a signal delivered, a durable timer coming due, a run started;
   - report p50/p99/max with the worker idle and with it busy;
   - a stock `cleat-worker` at its defaults, one or more workers as the design of the harness allows.
2. **Parked-run capacity**: raise held runs until workers stop taking new work; report the number, the worker flags involved (`--concurrency`, the hold budget), and what is saturated (RSS, goroutines, DB connections) — quote `ps`/`pg_stat_activity` evidence.
3. Keep MySQL/SQL Server out of scope for this pass and say so; the issue's phase 2 is a later task.
4. Write `docs/benchmarks/wake-latency.md` with the same header discipline as `step-throughput.md` (MEASURED on one machine, not a public claim; every unrun thing named UNMEASURED with the command that would run it) and keep raw rows in `testdata/`. Do not touch `docs/benchmarks/throughput.md`'s historical numbers.
5. If a number is too noisy to report honestly, say so and report the noise — do not average it away.

## Acceptance

- The document states each quantity, the trigger set, the load, and per-number MEASURED/DERIVED/READ/UNMEASURED.
- Raw rows committed; the report script reproduces the tables.
- `Closes #4885` only if all three quantities are covered — wake latency and capacity here plus step throughput already merged; otherwise `Refs #4885` and name what remains.
- `no-changelog: measurement and docs` with the policy line.

CONTRACT.md is binding and wins where this file and it disagree.
