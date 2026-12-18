# Contract: cleat#4187 — latency benchmark and residency policy evidence

The base is current `develop`. The PR targets `develop`. Read cleat#4187,
`docs/design/resident-suspended-runs.md` in full (§4.3–4.9, §6, §9, §9a–9b), `docs/benchmarks/wake-latency.md`
and its harness, `docs/reference/worker-config.md` and the worker claim/replay/finalize paths before
planning.

## Scope

- Benchmark harness and measured rows across PostgreSQL, MySQL and SQL Server for Go, Python and C#
  guests: start→first-step, signal→resume, timer lateness; per-wait cost breakdown (claim, history load,
  instantiation, replay, finalize) by workflow length; queries per wait; residency on and off; in-process
  baseline where practical.
- Wait-length inputs from real data where available (else UNMEASURED with reason).
- Note under `docs/benchmarks/` with measured/read/derived/UNMEASURED labels, raw rows and reproduction
  command; tuning recommendation only from the numbers; no worker default changes.
- Harness tests and precondition gates; repo guards for new testdata/skip entries; no production code
  mutation outside the harness.
- **Not:** changing worker defaults/residency policy; implementing the MySQL/SQL Server wake path; #4162
  design; other issues.

## Files

`docs/benchmarks/`, `testdata/`, `cmd/cleat-bench/`, `benchmarks/`.

## Tests and safety

- Run the harness self-tests/precondition gates, the repo's tree-scanning guards before the first push
  (`scripts/check-skips.sh`, skip-baseline/skip-ledger for any tag-gated test, testdata-fixture guards,
  docs consistency), and the dialect DSN runs with only that DSN (skips read, skip-ledger fragments).
  Report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not
  create; ephemeral loopback database containers on unused ports, removed on exit; never print/copy
  credentials; check the low-disk marker before heavy work.
- Reviewers read: the matrix and its preconditions; measured vs derived vs UNMEASURED labelling; the
  reproduction command matches the committed harness; no defaults changed.

## Other

- `Refs #4187` on own line; `Closes nothing.`; READY PR; body with summary, rows and provenance,
  verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers
  contiguous and last; merge is by the agent.
