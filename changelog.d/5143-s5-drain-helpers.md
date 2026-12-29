---
section: added
---
- **`backendkit` gained the guarded drain and back-out helpers (cleat#3552, cleat#5143).** `DrainTenant` disables a tenant's schedules, cancels its unsettled runs with
  `cancel-guarded` and suspends it with the fenced `suspend-drained`; `DropTenantDrained` sends the fenced `drop-drained`, and resends the identical recorded request
  after a lost reply; `BackOutDrain` undoes a drain, or finds that its drop already happened, deciding every step from the app's drain record; `RestoreSchedules`
  enables the schedules the drain disabled through `set-enabled-guarded`, with a key proven to resolve to the drain's incarnation. Beside them are `SuspendTenantDrained`,
  `CancelGuarded` and `SetScheduleEnabledGuarded`, the stall rule's `ErrDrainBlocked` and `ErrDrainUnsupported`, and the `DrainOptions`, `BackOutOptions` and `DrainRecord`
  types. No helper sends the plain `/cancel`, `/suspend`, `/resume`, schedule enable or disable, or `DELETE`. **The guarded drain is available on no deployment until
  D-I's coverage mechanism is enabled:** only an unsharded worker with no `--plugin-db`, started with `--coverage-controller-url`, `--coverage-engine-alias` and
  `CLEAT_COVERAGE_ADMISSION_TOKEN`, can mark a schedule listing authoritative, and `DrainTenant` cancels nothing against a listing that is not. Every `drop-drained` the
  helpers send carries `X-Audit-Loss: accepted`, so the operator's audit export precedes it. An unsharded deployment that meets the co-location precondition uses the plain
  two-step drop (`SuspendTenant`, `DropTenant`) after that export. See `docs/operations/admin-api.md`, "The guarded drain helpers: where they can run".
