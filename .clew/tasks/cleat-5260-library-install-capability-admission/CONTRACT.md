Library install runs capability admission for core and component members (cleat#5260; Refs #5258)

## Scope

- The install route derives each bundle member's required `call.*` capability set from the bundle's `wasm_bytes` and runs the deploy gate's admission against the pool capability record before writing any `workflow_defs` row, for the whole bundle.
- Response vocabulary follows deploy: 422 `missing_capabilities` naming the member and each id with code and detail; 501 when the pool record is unreadable or a set cannot be derived; `capability_check` unmeasured payload on the success body for a member whose set is unmeasured (component or unparseable).
- Decide and implement the component member's answer (judge what is derivable, or admit unmeasured with the declared payload and WARN); decide whether install has the deploy-style explicit override that is recorded before the write, or refuses with no override.
- Update `docs/how-to/deploy-workflows.md`'s 0.8.0 waiver and install sections.

**Not:** component claim-time derivation (name it in Not done), library publish, the dashboard, SDKs, sharded install (#3606).

## Files

`cmd/cleat-worker/library_install.go`, `cmd/cleat-worker/capability_admission_gate.go` and `cmd/cleat-worker/server.go` only where a shared helper is factored; `engine/library_install.go`, `engine/store_library.go`, `engine/mssql_library.go`, `engine/mysql_library.go`, `engine/capability_admission.go` as needed; their tests — `cmd/cleat-worker/an_install_route_installs_for_the_callers_tenant_test.go`, `cmd/cleat-worker/an_install_404_says_which_not_found_it_is_test.go`, `cmd/cleat-worker/a_deploy_checks_the_pool_capability_record_test.go`, `cmd/cleat-worker/a_deploy_reads_the_real_capability_record_and_audits_its_override_test.go`, `cmd/cleat-worker/capability_check_bound_test.go`, `cmd/cleat-worker/preflight_capability_check_test.go`, a new `cmd/cleat-worker/an_install_checks_capability_admission_test.go`, `engine/a_capability_admission_check_names_every_unmet_requirement_test.go`, `engine/a_capability_admission_override_is_recorded_in_a_durable_row_test.go`, `engine/an_install_copies_every_column_of_its_members_test.go`, `engine/an_install_does_not_convert_a_row_created_after_its_check_test.go`, `engine/an_installed_library_definition_reads_through_to_its_member_test.go`; `docs/how-to/deploy-workflows.md`; the install route's OpenAPI/doc text; one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run the targeted `cmd/cleat-worker` and `engine` tests against one ephemeral PostgreSQL container (SQL Server only if the existing install test needs it), removed with `docker rm -f -v` on every exit path; run the repo's guard scripts/tree-scanning guards. State in the PR body what containers you created and that each is gone. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.

## PR

READY; `Closes #5260` on its own line, `Refs #5258`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5260-library-install-capability-admission`; merge by the agent; never merge on red.
