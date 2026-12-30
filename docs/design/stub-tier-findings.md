# Stub-tier spike: what a second store showed about the contract (cleat#5003)

**Status: findings of a spike. The spike is not shipped and is deleted by a follow-up change.** Refs #4883 and #5003 (plain hash). Written 2026-12-14.

**Labels.** **MEASURED**: a command was run, and the command is given. **READ**: a line read in the tree; re-find it by its quoted words, because line numbers drift. **DERIVED**: reasoning from a READ or MEASURED line beside it. **UNMEASURED**: not checked, with what would check it.

## What the spike is

A second worker, `spike/stub-tier/`, that serves the HTTP contract the suite in `tests/contractsuite` exercises, from a store that has no database in it. It implements five scenarios (start and read a result, a signal waking a suspended run, a durable timer firing, tenant isolation across two tenants, an idempotent re-start) and reports the other six as unmeasured with their reasons, through the suite's existing `skipDialect`.

**Store: an in-memory projection plus an append-only JSON-lines write-ahead file, not SQLite.** SQLite would add a dependency that the root module does not have, and would bring SQL semantics back into a spike whose point is a store without them. It would also hide one finding behind SQLite's own locking: the suite drives the worker through operator commands (`--migrate-only`, `--generate-api-key`, `--create-org`, `--create-tenant`) that run as separate processes **while the server is up**, so a tier's store has to take writes from more than one process. The stub does it with one `flock`ed file, one journal line per transaction, one `fsync` per transaction, and a torn final line discarded whole on open.

**What a replay is here.** The guest is re-run from its start on every attempt, in a fresh wasmtime instance, and every journaled host call (`cleat_now`, `cleat_sleep`, `cleat_await_signals`) is answered from the recorded event at the same position. Nothing is kept resident between attempts. That is measured, not assumed: the run's trace (step C5 below) shows the timer run as attempt 1 `suspended` and attempt 2 `done` with 3 recorded events replayed, and the signal run likewise with 1.

**The command.** `spike/stub-tier/run.sh`, from the repository root, on commit `997131ad` (code tree; this document is the only later difference, and was re-run there after the round 3 digest fix, so the block below is from the tree that merges apart from this file). It needs CGO and `make wasmtime-archive`, binds `127.0.0.1:0` only, starts no container and touches no database (every `CLEAT_TEST_*` variable is unset by the runner). Exit 0 is complete, 1 a finding, 2 unmeasured.

**Fate.** The spike tree, the suite hook (`tests/contractsuite/stub_tier_test.go` and its three call sites) and the `spike` word in `scripts/check-ci-package-coverage.sh` are deleted by a follow-up change; the source stays reachable through the pull request that added it. This document stays.

## The run, verbatim

`spike/stub-tier/run.sh`, 2026-12-14, `RESULT: COMPLETE`, printed in full. The only transformation is that an ephemeral API key, if one were printed, is replaced by `<ephemeral-key>`; the runner exits 2 if the key survives in what it printed. Nothing is filtered out: the `postgres`, `mysql` and `mssql` subtests appear as the `SKIP … is unset` blocks they are, because the runner unsets every DSN. (An earlier version of this document printed only the `/stub` subtests and said otherwise; that filter is removed.)

```
[CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=unset CLEAT_TEST_*=unset tree=997131ad]
=== suite output (verbatim, go test -v; ephemeral keys replaced by <ephemeral-key>) ===
=== RUN   TestACancelledRunReportsCancelled
=== RUN   TestACancelledRunReportsCancelled/postgres
    a_a_cancelled_run_reports_cancelled_test.go:13: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestACancelledRunReportsCancelled/mysql
    a_a_cancelled_run_reports_cancelled_test.go:13: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestACancelledRunReportsCancelled/mssql
    a_a_cancelled_run_reports_cancelled_test.go:13: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestACancelledRunReportsCancelled/stub
    a_a_cancelled_run_reports_cancelled_test.go:13: stub: UNMEASURED on the stub tier: needs the cancel route and cancellation; the stub implements neither
--- PASS: TestACancelledRunReportsCancelled (0.00s)
    --- SKIP: TestACancelledRunReportsCancelled/postgres (0.00s)
    --- SKIP: TestACancelledRunReportsCancelled/mysql (0.00s)
    --- SKIP: TestACancelledRunReportsCancelled/mssql (0.00s)
    --- SKIP: TestACancelledRunReportsCancelled/stub (0.00s)
=== RUN   TestAChildWorkflowCompletes
=== RUN   TestAChildWorkflowCompletes/postgres
    a_a_child_workflow_completes_test.go:18: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestAChildWorkflowCompletes/mysql
    a_a_child_workflow_completes_test.go:18: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestAChildWorkflowCompletes/mssql
    a_a_child_workflow_completes_test.go:18: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestAChildWorkflowCompletes/stub
    a_a_child_workflow_completes_test.go:13: stub: UNMEASURED on the stub tier: needs the child-workflow host calls; the stub implements none
--- PASS: TestAChildWorkflowCompletes (0.00s)
    --- SKIP: TestAChildWorkflowCompletes/postgres (0.00s)
    --- SKIP: TestAChildWorkflowCompletes/mysql (0.00s)
    --- SKIP: TestAChildWorkflowCompletes/mssql (0.00s)
    --- SKIP: TestAChildWorkflowCompletes/stub (0.00s)
=== RUN   TestADurableTimerFires
=== RUN   TestADurableTimerFires/postgres
    a_a_durable_timer_fires_test.go:18: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestADurableTimerFires/mysql
    a_a_durable_timer_fires_test.go:18: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestADurableTimerFires/mssql
    a_a_durable_timer_fires_test.go:18: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestADurableTimerFires/stub
--- PASS: TestADurableTimerFires (3.62s)
    --- SKIP: TestADurableTimerFires/postgres (0.00s)
    --- SKIP: TestADurableTimerFires/mysql (0.00s)
    --- SKIP: TestADurableTimerFires/mssql (0.00s)
    --- PASS: TestADurableTimerFires/stub (3.62s)
=== RUN   TestAReadOfAnotherTenantsRunIsRefused
=== RUN   TestAReadOfAnotherTenantsRunIsRefused/postgres
    a_a_read_of_another_tenants_run_is_refused_test.go:16: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestAReadOfAnotherTenantsRunIsRefused/mysql
    a_a_read_of_another_tenants_run_is_refused_test.go:14: mysql: MySQL is single-tenant by design: worker tenant provisioning refuses MySQL
=== RUN   TestAReadOfAnotherTenantsRunIsRefused/mssql
    a_a_read_of_another_tenants_run_is_refused_test.go:16: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestAReadOfAnotherTenantsRunIsRefused/stub
    a_a_read_of_another_tenants_run_is_refused_test.go:30: GET /api/workflows/ae272a6b-4986-4bb5-9caa-91bc9645503f returned 404: {"detail":"not_found"}
    a_a_read_of_another_tenants_run_is_refused_test.go:33: POST /api/workflows/tenant-a-4aacdbba28ae8fe78e9c1d31/start returned 404: {"detail":"definition_not_found"}
--- PASS: TestAReadOfAnotherTenantsRunIsRefused (1.52s)
    --- SKIP: TestAReadOfAnotherTenantsRunIsRefused/postgres (0.00s)
    --- SKIP: TestAReadOfAnotherTenantsRunIsRefused/mysql (0.00s)
    --- SKIP: TestAReadOfAnotherTenantsRunIsRefused/mssql (0.00s)
    --- PASS: TestAReadOfAnotherTenantsRunIsRefused/stub (1.52s)
=== RUN   TestARedeployOfANewVersionWhileARunIsInFlight
=== RUN   TestARedeployOfANewVersionWhileARunIsInFlight/postgres
    a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go:13: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestARedeployOfANewVersionWhileARunIsInFlight/mysql
    a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go:13: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestARedeployOfANewVersionWhileARunIsInFlight/mssql
    a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go:13: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestARedeployOfANewVersionWhileARunIsInFlight/stub
    a_a_redeploy_of_a_new_version_while_a_run_is_in_flight_test.go:13: stub: UNMEASURED on the stub tier: needs an in-flight run pinned to its version across a redeploy; the stub does not implement version pinning
--- PASS: TestARedeployOfANewVersionWhileARunIsInFlight (0.00s)
    --- SKIP: TestARedeployOfANewVersionWhileARunIsInFlight/postgres (0.00s)
    --- SKIP: TestARedeployOfANewVersionWhileARunIsInFlight/mysql (0.00s)
    --- SKIP: TestARedeployOfANewVersionWhileARunIsInFlight/mssql (0.00s)
    --- SKIP: TestARedeployOfANewVersionWhileARunIsInFlight/stub (0.00s)
=== RUN   TestASignalWakesASuspendedWorkflow
=== RUN   TestASignalWakesASuspendedWorkflow/postgres
    a_a_signal_wakes_a_suspended_workflow_test.go:18: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestASignalWakesASuspendedWorkflow/mysql
    a_a_signal_wakes_a_suspended_workflow_test.go:18: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestASignalWakesASuspendedWorkflow/mssql
    a_a_signal_wakes_a_suspended_workflow_test.go:18: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestASignalWakesASuspendedWorkflow/stub
    a_a_signal_wakes_a_suspended_workflow_test.go:33: GET /api/workflows/7f866a42-dedc-4bd5-b5c7-f9ce6983f2b9/query?key=phase returned 404: {"detail":"query_key_not_found"}
--- PASS: TestASignalWakesASuspendedWorkflow (1.37s)
    --- SKIP: TestASignalWakesASuspendedWorkflow/postgres (0.00s)
    --- SKIP: TestASignalWakesASuspendedWorkflow/mysql (0.00s)
    --- SKIP: TestASignalWakesASuspendedWorkflow/mssql (0.00s)
    --- PASS: TestASignalWakesASuspendedWorkflow/stub (1.37s)
=== RUN   TestAStepErrorSurfacesInTheRunsResult
=== RUN   TestAStepErrorSurfacesInTheRunsResult/postgres
    a_a_step_error_surfaces_in_the_runs_result_test.go:16: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestAStepErrorSurfacesInTheRunsResult/mysql
    a_a_step_error_surfaces_in_the_runs_result_test.go:16: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestAStepErrorSurfacesInTheRunsResult/mssql
    a_a_step_error_surfaces_in_the_runs_result_test.go:16: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestAStepErrorSurfacesInTheRunsResult/stub
    a_a_step_error_surfaces_in_the_runs_result_test.go:16: stub: UNMEASURED on the stub tier: needs service calls through the bench service URL; the stub makes no outbound calls
--- PASS: TestAStepErrorSurfacesInTheRunsResult (0.00s)
    --- SKIP: TestAStepErrorSurfacesInTheRunsResult/postgres (0.00s)
    --- SKIP: TestAStepErrorSurfacesInTheRunsResult/mysql (0.00s)
    --- SKIP: TestAStepErrorSurfacesInTheRunsResult/mssql (0.00s)
    --- SKIP: TestAStepErrorSurfacesInTheRunsResult/stub (0.00s)
=== RUN   TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere
=== RUN   TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/postgres
    a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go:16: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/mysql
    a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go:16: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/mssql
    a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go:16: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/stub
    a_a_worker_killed_mid_run_completes_exactly_once_elsewhere_test.go:16: stub: UNMEASURED on the stub tier: needs two workers sharing one store and a reclaim of a held run; the stub has one worker loop and no leases
--- PASS: TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere (0.00s)
    --- SKIP: TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/postgres (0.00s)
    --- SKIP: TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/mysql (0.00s)
    --- SKIP: TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/mssql (0.00s)
    --- SKIP: TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/stub (0.00s)
=== RUN   TestAnIdempotentRestartReturnsTheSameRun
=== RUN   TestAnIdempotentRestartReturnsTheSameRun/postgres
    a_an_idempotent_restart_returns_the_same_run_test.go:12: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestAnIdempotentRestartReturnsTheSameRun/mysql
    a_an_idempotent_restart_returns_the_same_run_test.go:12: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestAnIdempotentRestartReturnsTheSameRun/mssql
    a_an_idempotent_restart_returns_the_same_run_test.go:12: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestAnIdempotentRestartReturnsTheSameRun/stub
    a_an_idempotent_restart_returns_the_same_run_test.go:23: POST /api/workflows/contractbasic-2a5d6031e35b505b2a67affc/start returned 409: {"detail":"idempotency_key_input_mismatch"}
--- PASS: TestAnIdempotentRestartReturnsTheSameRun (0.48s)
    --- SKIP: TestAnIdempotentRestartReturnsTheSameRun/postgres (0.00s)
    --- SKIP: TestAnIdempotentRestartReturnsTheSameRun/mysql (0.00s)
    --- SKIP: TestAnIdempotentRestartReturnsTheSameRun/mssql (0.00s)
    --- PASS: TestAnIdempotentRestartReturnsTheSameRun/stub (0.48s)
=== RUN   TestStartWorkflowAndReadItsResult
=== RUN   TestStartWorkflowAndReadItsResult/postgres
    a_start_workflow_and_read_its_result_test.go:18: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestStartWorkflowAndReadItsResult/mysql
    a_start_workflow_and_read_its_result_test.go:18: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestStartWorkflowAndReadItsResult/mssql
    a_start_workflow_and_read_its_result_test.go:18: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestStartWorkflowAndReadItsResult/stub
--- PASS: TestStartWorkflowAndReadItsResult (0.99s)
    --- SKIP: TestStartWorkflowAndReadItsResult/postgres (0.00s)
    --- SKIP: TestStartWorkflowAndReadItsResult/mysql (0.00s)
    --- SKIP: TestStartWorkflowAndReadItsResult/mssql (0.00s)
    --- PASS: TestStartWorkflowAndReadItsResult/stub (0.99s)
=== RUN   TestTheSuitesRoutesAreDocumented
=== RUN   TestTheSuitesRoutesAreDocumented/postgres
    a_the_suites_routes_are_documented_test.go:15: postgres: CLEAT_TEST_POSTGRES is unset and CLEAT_TEST_DB is unset
=== RUN   TestTheSuitesRoutesAreDocumented/mysql
    a_the_suites_routes_are_documented_test.go:15: mysql: CLEAT_TEST_MYSQL is unset
=== RUN   TestTheSuitesRoutesAreDocumented/mssql
    a_the_suites_routes_are_documented_test.go:15: mssql: CLEAT_TEST_MSSQL is unset
=== RUN   TestTheSuitesRoutesAreDocumented/stub
    a_the_suites_routes_are_documented_test.go:15: stub: UNMEASURED on the stub tier: needs an OpenAPI document; serving one would claim routes the stub does not serve
--- PASS: TestTheSuitesRoutesAreDocumented (0.00s)
    --- SKIP: TestTheSuitesRoutesAreDocumented/postgres (0.00s)
    --- SKIP: TestTheSuitesRoutesAreDocumented/mysql (0.00s)
    --- SKIP: TestTheSuitesRoutesAreDocumented/mssql (0.00s)
    --- SKIP: TestTheSuitesRoutesAreDocumented/stub (0.00s)
=== RUN   TestNoEngineImport
--- PASS: TestNoEngineImport (0.16s)
PASS
ok  	github.com/cleat-team/cleat/tests/contractsuite	12.421s
=== end suite output ===
PASS C1 [suite_rc=0]
PASS C2 [test-level fail=0 package-level fail=0 build-failed=0 timeout=no]
   C3 TestStartWorkflowAndReadItsResult/stub pass
   C3 TestASignalWakesASuspendedWorkflow/stub pass
   C3 TestADurableTimerFires/stub pass
   C3 TestAReadOfAnotherTenantsRunIsRefused/stub pass
   C3 TestAnIdempotentRestartReturnsTheSameRun/stub pass
PASS C3 [five named scenarios must each pass]
   C4 TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs two workers sharing one store and a reclaim of a held run; the stub has one worker loop and no leases
   C4 TestARedeployOfANewVersionWhileARunIsInFlight/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs an in-flight run pinned to its version across a redeploy; the stub does not implement version pinning
   C4 TestAChildWorkflowCompletes/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs the child-workflow host calls; the stub implements none
   C4 TestAStepErrorSurfacesInTheRunsResult/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs service calls through the bench service URL; the stub makes no outbound calls
   C4 TestACancelledRunReportsCancelled/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs the cancel route and cancellation; the stub implements neither
   C4 TestTheSuitesRoutesAreDocumented/stub skip reason-ok
      stub: UNMEASURED on the stub tier: needs an OpenAPI document; serving one would claim routes the stub does not serve
PASS C4 [six named skips with reasons, none outside them]
   C5 contracttimer- [(1, 'suspended', 0), (2, 'done', 3)]
   C5 contractsignal- [(1, 'suspended', 0), (2, 'done', 1)]
PASS C5 [each of the timer and signal runs: >=2 attempts, first suspended, last done; replayed_events shows the history re-read]
   (runs recovered after a SIGKILLed worker, attempt>=2 with no history: 1 )
=== GET /api/admin/capabilities (served form, verbatim) ===
{"schema_version":1,"deployment_tier":"stub","implementation":"cleat-stub-tier-spike","registry_version":1,"capabilities":["call.cleat_poll_work","call.cleat_complete","call.cleat_now","call.cleat_sleep","call.cleat_log","call.cleat_await_signals","call.set_query_state","guarantee.idempotency.start-key"],"disabled":[],"unavailable":[],"limits":{"max-body-size":67108864,"max-priority-magnitude":0,"wasm-memory-max-mb":0,"wasm-instance-timeout":"30s","max-queued":0}}
PASS served-form check [tier=stub served=8 file-form ids=8 R4(ii) union equal=True]
=== R2 non-conforming record (verbatim) ===
{"time":"2026-12-14T04:28:03.045487-05:00","level":"WARN","msg":"capabilities: non-conforming (R2)","missing":["call.cleat_call","call.cleat_call_retry","call.cleat_call_heartbeat","call.cleat_random","call.cleat_version","call.cleat_min_version","call.cleat_defer","call.cleat_defer_phase","call.cleat_interrupt_requested","call.cleat_poll_cancellation","call.cleat_poll_signal","call.cleat_signal_workflow","call.cleat_continue_as_new","call.cleat_continue_as_new_versioned","call.cleat_child_workflow","call.cleat_child_workflow_with_options","call.cleat_await_child","call.cleat_await_all_children","call.cleat_run_detached","call.cleat_start_detached","call.cleat_register_update_handler","call.cleat_poll_update","call.cleat_complete_update","call.cleat_create_promise","call.cleat_await_promise","call.cleat_resolve_promise","call.cleat_reject_promise","call.cleat_set_scope","call.cleat_get_scope","call.cleat_uuid","call.cleat_acquire_lock","call.cleat_release_lock","call.cleat_side_effect","call.cleat_side_effect_recorded","call.cleat_workflow_id","call.cleat_run_id","call.cleat_send","call.cleat_schedule_invoke","call.cleat_fetch","call.cleat_json_parse","call.cleat_json_stringify","call.plugin_call","call.plugin_call_streaming","call.cleat_await_any_child","call.cleat_poll_child","call.cleat_schedule_cron","call.cleat_delete_cron","call.cleat_list_crons","call.cleat_wait_for_event","call.cleat_wait_for_event_resumable","guarantee.change-feed.cursor-expiry"],"count":51}
PASS C6a [a wrong key in CLEAT_API_KEY_FILE beats the right key in CLEAT_API_KEY: 401s 0 -> 1]
=== capability-check contractbasic [CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=<scratch file holding the ephemeral key>] ===
  artefact        form=core  abi_version=1  sha256=2fb1c026cec9fb9a2b95a210bc8e45de3a191ec9efacf7450c148d0b2a3f446a  imports=3 env, 0 support, 17 wasi
  registry        registry_version=1  abi_version=1  (embedded)
  target          source=worker http://127.0.0.1:54555  registry_version=1
  known tiers     source=embedded (1 file)
required (3), one per line:
  required  call.cleat_complete  kind=call  spec=ABI.md#259-cleat_complete-internal--go-wasip1-dispatch-protocol  role=plumbing
  required  call.cleat_defer_phase  kind=call  spec=ABI.md#210a-cleat_defer_phase  role=workflow-facing
  required  call.cleat_poll_work  kind=call  spec=ABI.md#258-cleat_poll_work-internal--go-wasip1-dispatch-protocol  role=plumbing
findings:
  FINDING tier-lacks-capability call.cleat_defer_phase  ABI.md#210a-cleat_defer_phase  not in the target's capabilities
    via import env.cleat_defer_phase (function)
notices:
  NOTICE  wasi-import  wasi_snapshot_preview1.sched_yield: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.proc_exit: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.clock_time_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_write: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.random_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.poll_oneoff: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_close: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_read: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_set_flags: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_dir_name: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  guarantees  not judged per workflow (v1: client-side commitments; see tier coverage)
  NOTICE  limits  max-body-size=67108864  max-priority-magnitude=0  wasm-memory-max-mb=0  wasm-instance-timeout=30s  max-queued=0  (served form: effective values)
verdict: findings  (exit 1)
exit status: 1
=== capability-check contracttimer [CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=<scratch file holding the ephemeral key>] ===
  artefact        form=core  abi_version=1  sha256=965a1d5d53e7740925c18fc4c04ecfd886ce00b9a90e0d48e5d7d81c10560233  imports=8 env, 0 support, 17 wasi
  registry        registry_version=1  abi_version=1  (embedded)
  target          source=worker http://127.0.0.1:54555  registry_version=1
  known tiers     source=embedded (1 file)
required (8), one per line:
  required  call.cleat_complete  kind=call  spec=ABI.md#259-cleat_complete-internal--go-wasip1-dispatch-protocol  role=plumbing
  required  call.cleat_complete_update  kind=call  spec=ABI.md#226b-cleat_complete_update  role=workflow-facing
  required  call.cleat_defer_phase  kind=call  spec=ABI.md#210a-cleat_defer_phase  role=workflow-facing
  required  call.cleat_log  kind=call  spec=ABI.md#27-cleat_log  role=workflow-facing
  required  call.cleat_now  kind=call  spec=ABI.md#25-cleat_now  role=workflow-facing
  required  call.cleat_poll_update  kind=call  spec=ABI.md#226a-cleat_poll_update  role=workflow-facing
  required  call.cleat_poll_work  kind=call  spec=ABI.md#258-cleat_poll_work-internal--go-wasip1-dispatch-protocol  role=plumbing
  required  call.cleat_sleep  kind=call  spec=ABI.md#24-cleat_sleep  role=workflow-facing
findings:
  FINDING tier-lacks-capability call.cleat_complete_update  ABI.md#226b-cleat_complete_update  not in the target's capabilities
    via import env.cleat_complete_update (function)
  FINDING tier-lacks-capability call.cleat_defer_phase  ABI.md#210a-cleat_defer_phase  not in the target's capabilities
    via import env.cleat_defer_phase (function)
  FINDING tier-lacks-capability call.cleat_poll_update  ABI.md#226a-cleat_poll_update  not in the target's capabilities
    via import env.cleat_poll_update (function)
notices:
  NOTICE  wasi-import  wasi_snapshot_preview1.sched_yield: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.proc_exit: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.clock_time_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_write: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.random_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.poll_oneoff: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_close: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_read: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_set_flags: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_dir_name: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  guarantees  not judged per workflow (v1: client-side commitments; see tier coverage)
  NOTICE  limits  max-body-size=67108864  max-priority-magnitude=0  wasm-memory-max-mb=0  wasm-instance-timeout=30s  max-queued=0  (served form: effective values)
verdict: findings  (exit 1)
exit status: 1
=== capability-check contractsignal [CLEAT_API_KEY=unset CLEAT_API_KEY_FILE=<scratch file holding the ephemeral key>] ===
  artefact        form=core  abi_version=1  sha256=5179309cbdff0791912ab07777c332be52a718d94604cbddd68355ea975df1fb  imports=8 env, 0 support, 17 wasi
  registry        registry_version=1  abi_version=1  (embedded)
  target          source=worker http://127.0.0.1:54555  registry_version=1
  known tiers     source=embedded (1 file)
required (8), one per line:
  required  call.cleat_await_signals  kind=call  spec=ABI.md#213-cleat_await_signals  role=workflow-facing
  required  call.cleat_complete  kind=call  spec=ABI.md#259-cleat_complete-internal--go-wasip1-dispatch-protocol  role=plumbing
  required  call.cleat_complete_update  kind=call  spec=ABI.md#226b-cleat_complete_update  role=workflow-facing
  required  call.cleat_defer_phase  kind=call  spec=ABI.md#210a-cleat_defer_phase  role=workflow-facing
  required  call.cleat_log  kind=call  spec=ABI.md#27-cleat_log  role=workflow-facing
  required  call.cleat_poll_update  kind=call  spec=ABI.md#226a-cleat_poll_update  role=workflow-facing
  required  call.cleat_poll_work  kind=call  spec=ABI.md#258-cleat_poll_work-internal--go-wasip1-dispatch-protocol  role=plumbing
  required  call.set_query_state  kind=call  spec=ABI.md#227-set_query_state  role=workflow-facing
findings:
  FINDING tier-lacks-capability call.cleat_complete_update  ABI.md#226b-cleat_complete_update  not in the target's capabilities
    via import env.cleat_complete_update (function)
  FINDING tier-lacks-capability call.cleat_defer_phase  ABI.md#210a-cleat_defer_phase  not in the target's capabilities
    via import env.cleat_defer_phase (function)
  FINDING tier-lacks-capability call.cleat_poll_update  ABI.md#226a-cleat_poll_update  not in the target's capabilities
    via import env.cleat_poll_update (function)
notices:
  NOTICE  wasi-import  wasi_snapshot_preview1.sched_yield: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.proc_exit: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.args_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.clock_time_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.environ_sizes_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_write: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.random_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.poll_oneoff: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_close: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_read: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_fdstat_set_flags: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_get: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  wasi-import  wasi_snapshot_preview1.fd_prestat_dir_name: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier
  NOTICE  guarantees  not judged per workflow (v1: client-side commitments; see tier coverage)
  NOTICE  limits  max-body-size=67108864  max-priority-magnitude=0  wasm-memory-max-mb=0  wasm-instance-timeout=30s  max-queued=0  (served form: effective values)
verdict: findings  (exit 1)
exit status: 1
PASS C6 [route answered 200; no capability-check exited 2; exit 1 is a finding about the stub, recorded in the findings document]
RESULT: COMPLETE
```

## A. Contract gaps

What the suite needed and no contract document states. Each names the scenario that exposed it.

- **G1. The operator CLI is a de facto interface.** `--migrate-only`, `--generate-api-key=<tenant>`, `--create-org <name>`, `--create-tenant <name> --org <id>`, the output lines `Key:`, `Org ID:` and `Tenant ID:`, and the log record `{"msg":"HTTP API listening","addr":…}` are what the harness execs and parses (READ: `harness_test.go` `startWorker`, `mintKey`; `tenant_provision_test.go`). No contract document names them. They run as separate processes against a running server, so a tier's store has to be multi-process. *Exposed by: start-and-read-result (`mintKey`) and tenant isolation (`hardProvision`).* The stub had to implement all of them before any HTTP scenario could start.
- **G2. Go guest dispatch is not in ABI.md.** READ in `engine/backend_wasmtime.go`: before `_start`, the host writes `[entryLen u32 LE][inputLen u32 LE][entry][input]` at linear-memory offset 1024; `cleat_poll_work` copies the entry name and an envelope `{"inputJSON":"<input as a JSON string>"}` and returns `argsLen | entryLen<<32`; suspension arrives as `cleat_complete(0, "\"__cleat_suspended__\"")`; a failing guest calls `cleat_complete(1, err)` and then `cleat_complete(0, …)`, and the error wins; `_start` ends in a `proc_exit` trap even on success, so the exit status of `_start` says nothing. ABI.md section 1 describes a `1<<62` export return and ABI.md section 2.58 says the host stub "always returns 0"; neither describes the path a Go guest takes. The stub implements the READ behaviour and the three Go guests run on it (MEASURED: C3). *Exposed by: start-and-read-result.*
- **G3. A fresh `cleat_await_signals` that has to wait returns `1<<31`, and §2.13 does not say so.** ABI.md lists the call in its stop-sentinel table, and the generated decoder tests bit 31 first, but §2.13's own packing table never mentions bit 31; the sentence "returns it from a fresh await that has to wait" is written only for `cleat_await_promise`. A second implementer reading §2.13 alone would return a timed-out or zero word. MEASURED: the signal scenario passes with `1<<31` (C3), which shows the guest treats it as a suspend. *Exposed by: signal.*
- **G4. When query state becomes visible relative to the status it describes.** The signal scenario reads status `ready` while the run waits, and waits for the query key `phase` before signalling. The stub publishes query state only in the transaction that ends an attempt, so a phase is never visible before the status it describes. Nothing in the contract says which order a tier must keep. The status half is documented: `workflow-lifecycle.md`, "The statuses" opens "Routes that report a run's status use the same strings" (only its storage paragraph is marked "Database tier"), and the section on branching on terminal versus non-terminal says a run that "waits on a signal" is `ready`. (An earlier version of this entry said the vocabulary was documented only for the database tier; it is not, and the `ready` row's own wording, "never started" and "sleeping until `next_wake_at`", is the only part that omits a signal wait.) The scenario also depends on `--resident-max-runs=0`, a worker flag the stub accepts and ignores. *Exposed by: signal.* A mutation that publishes at call time was not run (M4, see Not done), so whether the window is observable is UNMEASURED.
- **G5. The idempotency rule is documented; the definition-mismatch refusal is documented outside the reference.** The scope `(tenant, key)`, the input comparison (but see G5a for how numbers compare) and the 409 `idempotency_key_input_mismatch` are documented. `idempotency_key_definition_mismatch` is documented to callers in `docs/how-to/model-a-long-lived-entity.md` ("get `409` with `\"detail\":\"idempotency_key_definition_mismatch\"`") and named in `docs/how-to/design-an-application-on-cleat.md`; both pages say "Read from the code". It is absent from the reference section "Duplicate calls: one policy, every endpoint" in `workflow-lifecycle.md`. Re-derive: `grep -rln 'idempotency_key_definition_mismatch' docs/` lists the two how-to pages (and this document); `grep -c 'idempotency_key_definition_mismatch' docs/reference/workflow-lifecycle.md` prints 0. The stub copied the string from the worker's start handler. Whether a how-to page is contract is the open question. *Exposed by: idempotent re-start.*
- **G5a. The documented input comparison decodes numbers to `float64`; the stub does not, and no scenario can tell.** READ from the code and docs, not run against the database tier: the start path uses `IdempotencyInputDigest` (`engine/idempotency_input_digest.go`), which unmarshals into `any`. `docs/how-to/design-an-application-on-cleat.md`, "Start idempotency: what is compared", documents the result: `1` and `1.0` compare equal, and two integers that differ only beyond 2^53 can too. (This is not `sameRequest` in `engine/request_identity.go`, which compares a guest's calls during replay.) The stub decodes with `UseNumber` and rewrites each number to an exact rational, so `1`, `1.0` and `1e0` are one input, as documented, but `9007199254740992` and `9007199254740993` are two inputs and answer 409, where the database tier, as documented, replays. That is a deliberate stricter choice here, so the stub follows the documented behaviour except for the collision. Fractions are spelled as the exact decimal (`0.5`, `5e-1` and `0.50` are one input; `0.5` and `0.25` are two), which T12 covers for starts and signals; an earlier version spelled them as a rational (`1/2`), which the JSON encoder rejects, and the digest ignored the error, so every fractional input hashed alike (found in review round 3, fixed in `997131ad`). Whether the collision is contract or a defect of the database tier is an open question. No suite scenario can tell the two apart: the idempotency scenario never varies a number. *Exposed by: idempotent re-start.*
- **G6. A tier that implements a subset is non-conforming for good, and the served form cannot say "not implemented".** The decision is recorded: `unavailable` means "not granted here", never "not implemented" (owner decision O6, quoted in the database tier's file form; `tier-capabilities.md` §6.2). What this spike measured is the consequence. `contract.Serve` accepted the stub's eight-id file form and returned **51** ids as R2 non-conforming (the record is in the run output above, verbatim), and a client reading the served form cannot tell those 51 from ids a tier has not got round to listing. *Exposed by: `run.sh` step 8. No suite scenario requests the capabilities route at all.*
- **G7. Cross-tenant reads answer 404, not 403, and only the signal route says so.** A read of another tenant's run, and a start by another tenant's definition name, both answer 404; lists are scoped to the caller's tenant, are a bare array, and echo `tenant_id`. The suite asserts the 404s and the list scoping. `workflow-lifecycle.md` states the 404 for the signal route ("A run that does not exist, or belongs to another tenant, is still `404`, identically"); no document states it for GET, for start-by-name or for list scoping. Re-derive: `grep -n -i 'another tenant' docs/reference/workflow-lifecycle.md` finds that one sentence. *Exposed by: tenant isolation.*
- **G8. `result` is the guest's JSON text carried as a JSON string, and `def_version` and `tenant_id` are part of the run read.** The suite decodes `result` a second time. *Exposed by: start-and-read-result.*
- **G9. The all-zeros default tenant must exist after `--migrate-only`.** `mintKey(defaultTenantUUID)` runs against it before anything else. *Exposed by: start-and-read-result.*
- **G10. A tier can declare a scenario unmeasured only through a harness edit.** There is no map from capability to scenario (README of the suite defers it to #4946). The spike's gate is a name-keyed table in the suite package. *Exposed by: each of the six unmeasured scenarios.*
- **G11. Every Go guest imports `cleat_poll_update`, `cleat_complete_update` and `cleat_defer_phase`, whether or not it uses updates or defers.** A tier that honestly does not serve them must still link them (the stub links them as inert), and `cleat capability-check` then judges every Go workflow against it: MEASURED in the run output above, `tier-lacks-capability` for `call.cleat_defer_phase` on all three guests and for `call.cleat_poll_update` and `call.cleat_complete_update` on the timer and signal guests. The contract has no "linked but not claimed" state. *Exposed by: `run.sh` C6.*
- **G12. The documentation and the database tier disagree about a repeated signal.** The doc says a key reused with a different payload is refused with 409. The database tier, as READ (`engine/store_signals.go`, `engine/signal_idempotency.go`), records `(key_hash, tenant_id)` with `ON CONFLICT DO NOTHING` and compares neither payload, nor name, nor run, so the reuse is answered as a replay, and a key reused for a different run in the same tenant would silently not deliver. The stub follows the doc (its own test `TestSignalRetryUnderKeyIsDeliveredOnce`). **READ, UNMEASURED:** this task runs no database. What would measure it is a two-request probe against a database-tier worker (same key, changed payload, expecting 409), which needs a known-positive, for example the start route's 409 under the same probe shape. *Exposed by: idempotent re-start, plus a read of the section while implementing the signal row.*
- **G13. An id named `…start-key` anchors a section that specifies four endpoints.** `guarantee.idempotency.start-key`'s `spec:` is the "Duplicate calls: one policy, every endpoint" section, which covers start, signal, dead-letter reprocess and schedule create. Listing the id could mean start only (the name), all four (the anchor), or every endpoint the tier serves (the stub's reading, since it serves two and answers 404 for the other two). The served form cannot say which. *Exposed by: idempotent re-start.*
- **G14. How a run picks its entry point is not documented for a second implementation.** READ: the database tier takes the request's `entry_point`, then an `__entry_point` field inside `input`, then the single entry the module declares in `cleat.metadata`. The stub reads `wasm.ReadMetadata(...).EntryPoints` at deploy and refuses a module that declares none; MEASURED: all three in-scope guests declare one, so the stub accepted them. *Exposed by: start-and-read-result.*

## B. Assumptions that do not hold for a second store

Ordering, idempotency and journal semantics the scenarios rely on implicitly.

- **A1.** `TestMain` builds the real `cmd/cleat-worker` (CGO, wasmtime) even when another tier is under test, and `buildGuest` builds guests through `cmd/cleat`. A stub run therefore cannot run on a machine that cannot build the engine's worker. *Exposed by: every stub run (`run.sh`).*
- **A2.** Every dialect has a "scratch database", with owner and serve credentials and row-level-security logins (`prepareScratch`, `pgServeDSN`). The stub needed a branch that turns both into one directory. *Exposed by: every stub scenario, via `scratchDB`.*
- **A3.** The dialect table is closed and gated on `CLEAT_TEST_*`; a new tier needs a harness edit, not configuration. The hook adds a fourth entry only when `CLEAT_CONTRACT_STUB_WORKER` is set, and no CI job sets it. *Exposed by: every stub scenario.*
- **A4.** The tenant scenario skips MySQL by name ("single-tenant by design"), so "single tenant" is a property of a dialect and not a declared capability. *Exposed by: tenant isolation (READ).*
- **A5.** The crash model is `Setpgid` plus SIGKILL of the process group. A tier that is not a single local process has no equivalent. *Exposed by: worker-killed, read from its harness; unmeasured here.*
- **A6.** `cleat_now` virtual time against wall time: the timer test cannot tell them apart. The stub returns the wall clock at the first call and replays it after, and the scenario passes. *Exposed by: timer (MEASURED: C3).*
- **A7.** List ordering is unspecified, and the suite does not depend on it: it checks membership with `slices.ContainsFunc`. The stub returns newest first. *Exposed by: tenant isolation (READ).*
- **A8.** The suite passes the parent environment through to the worker, and `run.sh` relies on that for the trace. *Exposed by: timer and signal (C5).*
- **A9.** The suite's idempotency scenario cannot tell `(tenant, key)` from `(tenant, name, key)`. MEASURED (mutation M11): keying the stub's index by name leaves the suite green and turns only the stub's own test red. *Exposed by: idempotent re-start.*
- **A10.** The harness reuses one data directory for every scenario of a dialect, so each new worker inherits the previous test's runs, some mid-flight under a worker that was SIGKILLed. A store with no restart recovery would carry them silently. MEASURED: the final run's trace holds 1 run that was recovered, an attempt numbered 2 or more that replayed no history, so the stub's startup recovery was exercised by the suite. *Exposed by: every stub scenario after the first.*
- **A11.** No scenario repeats a signal, with or without a key. MEASURED (mutation M12): a stub that ignores `Idempotency-Key` on the signal route passes the signal scenario. *Exposed by: signal.*
- **A12.** No scenario asserts a non-terminal status except `ready` after the signal wait. MEASURED (mutation M16): a stub that reports a never-claimed run as `pending`, which is not one of the eight documented statuses, passes both the start and the signal scenarios. The start response's own `status` is not asserted either. *Exposed by: start-and-read-result.*
- **A13.** The timer scenario passes on a store that fires a timer within the poll interval, and has no upper bound, so it cannot tell a timer that fires late. The stub's scan interval is 100 ms. *Exposed by: timer (DERIVED from the assertion `delta >= 2000` and nothing else).*

## C. Deliberately not implemented

Each item is marked **contract concern** (a scenario or a registry id exists and is unmeasured here) or **implementation only**, and names what would exercise it.

- **Contract concerns.** Multi-worker reclaim of a held run (worker-killed). Version pinning across a redeploy (redeploy). Child workflows (child). Service calls through the bench service URL (step error). Cancellation and the cancel route (cancelled). An OpenAPI document (routes documented). Updates (G11). Plugins and schedules (no scenario; they are in the R2 list, G6). History pagination (no scenario). Idempotency on the dead-letter reprocess and schedule-create routes, which the stub does not serve (G13).
- **Implementation only.** Compaction and a size bound on the journal. Batching `fsync`. Performance. Cross-host access to the journal. An idempotency-key TTL: the database tier expires keys and the stub keeps them for the journal's lifetime. The `--enable-admin-api` gate: the database tier registers `/api/admin/*` only with that flag, while the stub always serves `/api/admin/capabilities` to any authenticated key. **SUPERSEDED 2026-12-27 (cleat#5297), for the real worker:** `handleCapabilities` now calls `requireWorkerOperator` (`cmd/cleat-worker/capabilities_route.go`) and refuses a tenant key with 403, and the route is declared `auth: authOperator` (`cmd/cleat-worker/routes_core.go:120`), so "any authenticated key" is no longer true of it (`docs/design/tier-capabilities.md`, E24, carries the same note). The sentence is kept as the spike's finding on 2026-12-14. The stub tree is deleted (`git ls-files spike` is empty on 2026-12-29), so what it served is not re-measured here. None is exercised by any scenario.

## Guards in the spike, and what broke them

Each guard was mutated, run, and restored, with the restore verified by `diff -q` against a saved copy. "Suite" means the unmodified contract suite against the stub.

| # | mutation | went red | for the reason |
|---|---|---|---|
| M1 | cross-tenant read returns the run | suite, tenant isolation | `tenant B GET of tenant A run … returned HTTP 200, want 404` |
| M2 | an idempotent replay creates a new run | suite, idempotent re-start | `second start returned … replay false, want … replay true` |
| M3 | a fresh `cleat_sleep` does not suspend | suite, timer | `virtual time delta = 0 ms … want at least 2000 ms` |
| M5 | a done run's result stored as `{}` | suite, start-and-read-result | `result value = "", want "contract-…"` |
| M6 | drop one scenario from the measured set | `run.sh` | C3 FAIL (`skip`), C4 FAIL (`extra skip outside the six`), C5 FAIL, `RESULT: INCOMPLETE` |
| M7 | delete the commit's re-read of the live inbox | unit, signal during an attempt | `queue after commit = [] … the signal was lost` |
| M8 | start does its idempotency lookup in a separate critical section | unit, concurrent starts | `fresh=2 replays=62 distinct ids=2, want 1/63/1`; **10 of 10** runs |
| M9 | a fired timer leaves its wait in place | unit, timer scan | `timer_fired events=2, enqueued=1, want 1 and 1` |
| M10 | the replay-suspend branch does not restore the wait | unit, cursor | `waiting=<nil>, want a suspend with timer_at 777` |
| M11 | the idempotency index is keyed by definition name too | unit goes red; **suite stays green** | finding A9 |
| M12 | the signal route ignores `Idempotency-Key` | the HTTP-level unit (T14) goes red; **suite stays green** | finding A11. Re-run in review round 2: the first M12 was against a unit that called `store.signal` directly, which a handler that drops the header cannot turn red; T14 goes through the route. |
| M13 | each record of a transaction written as its own line | unit, torn transaction | `file is 1124 bytes, want truncated to 877`: a partial attempt survives a tear |
| M14 | skip the rollback `Truncate` after a short write | unit, write failures | `file is 202 bytes after rollback, want 153` (the only assertion that moves; the next write would overwrite the residue, so the rollback is defence in depth) |
| M15 | `--api-addr` accepts any port | unit | `"127.0.0.1:8080" admitted` |
| M16 | a never-claimed run is reported as `pending` | unit goes red; **suite stays green** | finding A12 |
| M17 | request inputs decoded to `float64` (no `UseNumber`). This is the database tier's documented behaviour (G5a), so T12 guards the stub's stricter choice, not a stub bug | unit T12 | `start with a changed large integer: <nil>, want idempotency_key_input_mismatch` |
| M18 | a failed claim is not retried | unit T13 | `after a failed claim: retry=[] status="ready", want one retry and ready` |
| M19 | a failed commit is not retried | unit T13 | `after a failed commit: retry=[] status="running", want one retry and running` |
| M20 | the signal handler passes no `Idempotency-Key` | unit T14 | `first={"idempotent_replay":false,"status":"delivered"} second=…` (printed; the `inbox=2, want false, true, 1` tail is DERIVED from the test's format string, because the output was cut before that line) |
| M21 | numbers not normalised (`1` and `1.0` differ) | unit T12 | `1 then 1.0: {… Replay:false} idempotency_key_input_mismatch, want a replay` |
| M22 | a non-JSON payload digested as a plain string, so `p` and `"p"` agree | unit T12 | `raw p then JSON "p": <nil>, want idempotency_key_input_mismatch` |
| M23 | fractions spelled as a rational (`1/2`), not a valid JSON number | unit T12 | `stub: cannot canonicalise input: json: error calling MarshalJSONTo for type *json.Number: cannot parse "1/2" as JSON number: invalid syntax` |
| M24 | the raw-text marker disabled, so `p` and `{"Raw":"p"}` agree | unit T12 | `raw p then {"Raw":"p"}: <nil>, want idempotency_key_input_mismatch` |

M13 went red at the first complete line of a torn attempt (the signal record), not at the `run_state` line the design predicted; the reason, a partial attempt surviving a tear, is the one the test exists for. A first M15 did not compile (`declared and not used: port`) and was rewritten to keep the tree compiling before it was counted.

M4 is absent from the table because it was not run (it needs a hook from the host into the store); G4 records the window as UNMEASURED. M17 to M20 were made after review round 1 and restored by `diff -q` against a saved copy, then the whole unit package was run green. M21 and M22 were made after review round 2 (restore verified by `diff -q`, then the unit package run green). The stub tier is PR #5024; its CI on the earlier head was green, and CI on the final head is read from the PR, not from this document. Deviations for the PR body: `scripts/check-ci-package-coverage.sh` (EXEMPT word for the tagged tree, deleted with the spike) and `tests/contractsuite/{harness_test,stub_tier_test,tenant_provision_test}.go` (the stub hook, gated on `CLEAT_CONTRACT_STUB_WORKER`, no `a_*` assertion changed).

## Not done

- A number such as `1e999999` makes `canonicalNumber` build a string of about a million digits. The cost is bounded by Go's exponent cap and the spike binds loopback only; not hardened.
- **M4**: query state published at call time, to see whether the G4 window is observable. UNMEASURED.
- The redaction in `run.sh` has no known-positive run before the real run; its check is after the fact (the runner exits 2 if the ephemeral key appears in what was printed). No key was printed in this run. UNMEASURED beforehand.
- The spike is not hardened: `api.fail`'s default branch returns `err.Error()` in a 500, which can include journal and file errors. The API binds loopback with port 0 only (M15), which is the whole of the exposure control.
- A retried attempt after a recoverable journal failure is re-run from the committed history; its first run's host calls are not deduplicated beyond what the journal already records. Not exercised through a real guest.
- The follow-up change that deletes the spike is filed after this pull request merges.
