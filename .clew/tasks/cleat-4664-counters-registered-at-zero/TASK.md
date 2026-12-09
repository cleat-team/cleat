cleat#4664: the replay-divergence, replay-checksum, replay-steps and compaction counters are registered at startup, so a scrape reads them as zero before anything fails

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `monitoring/prometheus/metrics.go` (a zero-registration method for the four counters) and `cmd/cleat-worker/main.go` (the call beside `prometheus.New`, ~:977), their tests, and one `changelog.d/` fragment. It does not touch `cmd/cleat-worker/setup.go`. It must not run beside another task or pull request that changes those files, and it is sequenced BEFORE cleat#4665 (the dispatcher gauge, same startup surface): if #4665 or any other PR changing those files is open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4664 (clew-port label): `monitoring/prometheus/metrics.go` creates `cleat_replay_failures_total` (:302, variable :76), `cleat_replay_checksum_failures_total` (:350, :82), `cleat_compaction_events_deleted_total` (:366, :84) and `cleat_replay_steps_total` (:258) through `meter.Int64Counter` in `New()`, and their recorders only `.Add(…, 1)` when an event happens. A counter family is exported only after its first measurement, so **a scrape before the first divergence or compaction event cannot read these families at all** — a dashboard or alert cannot tell "no failures yet" from "not wired". The one startup-zero path in the file is `StartResidentSeriesAtZero` (:1227), called from `engine/resident.go:264` and gated on residency being on — the wrong condition for these.

**Read at your head, and quote what you find:** the four variables and their instruments; `StartResidentSeriesAtZero` and how it zeroes a series; `prometheus.New`'s call site in `cmd/cleat-worker/main.go` (~:977) and what runs immediately after; `monitoring/prometheus/every_metric_has_a_feeder_test.go` and `exposition_is_valid_test.go`. **State where the consumers are:** clew's service and dashboard read only `clew_*` names today (`clew-service/metrics.go`, `dashboard/src/Metrics.svelte`); the readers of `cleat_*` are a Prometheus scrape and the coordinator's `cleat-watch.sh` name list. The acceptance is that **a scrape reads the four families at zero from startup**, not that clew's dashboard does — say this explicitly so no one assumes a consumer that does not exist.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4664` on a line of its own, whose body says "Closes nothing."**

1. **Zero-register the four counters at startup:** a method on `*Metrics` that adds `0` to each series with no attributes (the issue's open question — say what you chose and why attributes are or are not needed), called unconditionally from `cmd/cleat-worker/main.go` right after `prometheus.New` returns; not gated on residency.
2. **A test that proves it:** the exposition contains all four family names with a zero-valued sample after startup, before any event is recorded. Mutant: remove the call → the test red; mutant: gate it on residency → red with residency off.
3. **`every_metric_has_a_feeder_test.go` stays green** (quote it), or is updated deliberately if it enumerated these as unfeedable — say which.
4. **One `changelog.d/` fragment** (`fixed:` — the four counters are readable at zero).

**Not for this task:** the dispatcher gauge (#4665); residency's zero path; a clew-dashboard change (none exists — name it as follow-up if the owner wants one); any migration.

## Acceptance

- All four families are exported at zero from startup and a test shows it; the mutants are red; the feeder test is quoted or its deliberate update explained; the consumers are named as they really are.
- `gofmt`, `go vet`, `go test ./monitoring/prometheus/ ./cmd/cleat-worker/` (state the set).
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
