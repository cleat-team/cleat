cleat#4665: the dispatcher's concurrency slots in use are exported as a gauge beside `cleat_concurrency_limit` and `cleat_desired_concurrency`, with its definition stated

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `monitoring/prometheus/metrics.go` (a new gauge and its setter), `cmd/cleat-worker/setup.go` (an accessor over `heldSlots` and the per-tick record call) and their tests, one `changelog.d/` fragment. It is sequenced AFTER cleat#4664 (the startup-zero counters, same surface) and must not run beside another task or pull request changing those files — including any feed task that names `cmd/cleat-worker/setup.go`: if one is open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4665 (clew-port label): `monitoring/prometheus/metrics.go` exports `cleat_concurrency_limit` (:754) and `cleat_desired_concurrency` (:762), recorded from `dispatchLoop` each tick (`cmd/cleat-worker/setup.go:3826` → `RecordConcurrencyLimit` at `:3885`). **The count actually in use is not exported anywhere**, so a scrape can see the ceiling and the target but not the usage — the number an operator needs to tell "at capacity and healthy" from "at capacity and stuck".

**Read at your head, and quote what you find:** `heldSlots` (`setup.go:10694`, fields `held`, `waiting`, `claiming`, doc at `:10676-10693`: running = `inflight - held`), `reserveClaim` (`:10739`, `executing := w.inflightCount() - h.held`), `inflightCount` (`:3224`), the hold hooks (`holdAdmittedFor`/`holdEndedFor`, ~:10760), `dispatchLoop`'s existing gauge record (~:3885), and the existing tests `a_held_run_does_not_occupy_a_concurrency_slot_test.go`, `a_held_run_frees_its_slot_against_a_real_store_test.go`, `held_runs_gate_measure_test.go`, `the_metrics_sweep_counts_every_tenants_own_store_test.go:139`.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4665` on a line of its own, whose body says "Closes nothing."**

1. **A gauge named and defined:** export the slots in use beside the two existing gauges (proposed `cleat_concurrency_slots_in_use`; say the final name). **Define what it counts** — executing runs only (`inflight - held`), or executing plus claims in flight, or executing plus held — and justify the choice against the two existing gauges so an operator can read all three together. Record it on the same tick as `RecordConcurrencyLimit` (or from the hold hooks: say which and why).
2. **Zero at startup** if the metric package exports at first measurement (cleat#4664 established the pattern): register it zero where #4664's method does, reusing that method rather than a second copy.
3. **Tests, each falsified by a named mutant (red test names in the PR body):**
   - with two executing and one held run, the gauge reads what its definition says. **Mutant: count `inflight` alone → red.**
   - a held run that becomes executing moves the gauge by exactly one on the next tick/hook. **Mutant: no update on the hook → red.**
   - the exposition contains the name at startup. **Mutant: register lazily → red.**
4. **Name the consumers as they are:** clew's service and dashboard read `clew_*` only today; the readers are a Prometheus scrape and `cleat-watch.sh`'s name list. The acceptance is the scrape, not a clew dashboard that would need its own change.
5. **One `changelog.d/` fragment** (`feat:` — the slots-in-use gauge).

**Not for this task:** `cleat_concurrency_limit`/`desired` semantics; how residency holds slots; a clew-dashboard consumer; any migration.

## Acceptance

- The gauge exists, is recorded on a stated cadence and definition, reads zero at startup, and each mutant is red and named; the three gauges' relationship is stated in the PR body.
- `gofmt`, `go vet`, `go test ./monitoring/prometheus/ ./cmd/cleat-worker/` (the set you state).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
