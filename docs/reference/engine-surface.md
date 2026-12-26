# The engine package’s exported surface

Derived on 2026-12-13 from commit
`a7682901f435659195731aa192121abfac161095` with `go doc -all ./engine`.
The [engine package stability statement](../../engine/doc.go) from #4882
continues to apply. The engine package carries no stability guarantee for
embedders. Its supported interfaces are the HTTP API, the [WASM ABI](../../ABI.md),
and the SDKs. This inventory leaves the entire exported surface in place.

no-changelog: docs only

## What the classes mean

Classify each identifier by the meaning of its Go API on a second implementation.

1. **Contract-neutral** covers semantics fixed by the developer contract
   discussed in #4930. This includes the WASM ABI, replay, durability,
   idempotency, ordering, wire error classification, and the build-artifact
   entry-point schema.
2. **Database-tier only** covers APIs whose meaning depends on the SQL tier.
   This includes pools, handles, dialects, query construction, concrete SQL
   stores and factories, rows and row-derived reports, row-level security,
   sharding, migrations, SQL connection credentials, and SQL store failures.
3. **Internal-by-intent** covers the remainder. These exports let the worker,
   CLI, SDK implementation, plugins, or tests share engine machinery across
   package or module boundaries. A second implementation can replace these
   components and seams as needed.

SQL-specific meaning determines the class even when an export also serves
module-boundary wiring. For example, `StoreFactory` exposes the SQL dialect and
driver name. A store interface that speaks in storage-neutral operations is
internal-by-intent at any size, from `WorkflowStore` to a one-method reader.
The database-tier interfaces below each depend on a named SQL mechanism, such
as per-table row counts or database-side hashing.

For typed errors, a database-tier error describes a SQL store failure such as
a lock, clash, or scan limit. Internal errors carry engine control flow or
provide Go-side details for worker error handling. Contract-neutral types
carry ABI or wire error vocabulary.

`SignalDelivery`, `PromiseInfo`, and `ChildOutcome` express durable semantics
even where a store supplies the values. `WorkflowInstance` describes a SQL row.
The worker constructs its declared run response from that row (#4935). The
type comments identify storage and topology fields a second implementation
may omit. The ABI export set defines
the guest boundary, while types such as `HostHandler`, `ExecResult`, and
`WasmBackend` wire up the runtime that serves it.

## Totals

Run these commands from the repository root at the snapshot commit. Each
comment gives the measured result.

```sh
go doc -all ./engine > "${TMPDIR:-/tmp}/engine-surface.txt"
surface="${TMPDIR:-/tmp}/engine-surface.txt"

grep -c '^type [A-Z]' "$surface"                                 # 274 types
grep -c '^func [A-Z]' "$surface"                                 # 232 top-level functions
grep -c '^func (' "$surface"                                     # 1007 methods
grep -E '^func ' "$surface" | grep -c '\*sql\.DB'                  # 26 signatures
grep -E '^func [A-Z]' "$surface" | grep -c '\*sql\.DB'             # 23 top-level functions
grep -E '^func \(' "$surface" | grep -c '\*sql\.DB'                # 3 methods
grep -E '^func .*\*sql\.(Tx|Conn|Rows)([^[:alnum:]_]|$)' "$surface"  # 1 signature taking *sql.Tx
grep -nE '^[[:space:]]+[A-Z][A-Za-z0-9]*[[:space:]]+\*sql\.(DB|Tx|Conn)([^[:alnum:]_]|$)' engine/*.go | grep -v '_test\.go:' # 8 fields
```

The 26 signatures take or return `*sql.DB`. The transaction signature is
`CheckWorkflowDefReplacementPostgres`. The eight field matches are all
`*sql.DB`, one per type. #4941 counted seven at `0617b4db` on 2026-12-11.
`CapabilityRecord.DB` arrived afterward in #4976.

When the local `.wasmtime/` module is absent, `go doc` can warn on stderr and
still exit successfully with the inventory on stdout. The output also contains
two legacy “Package host” paragraphs from `engine/encryption.go` and
`engine/memory.go`. The declaration greps skip those paragraphs.

## Contract-neutral (40 types, 7 functions)

### Types

#### Replay/history vocabulary

| Identifier | Why |
|---|---|
| `AdminActionEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `AdminReplacedOutcome` | Carries an event or event discriminator used to reconstruct workflow history. |
| `AwaitAllChildrenEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `AwaitChildEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `AwaitPromiseEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `AwaitSignalsEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `CallEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `CallRecord` | Carries an event or event discriminator used to reconstruct workflow history. |
| `ChildWorkflowEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `ContinueAsNewEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `CreatePromiseEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `DeferEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `Event` | Carries an event or event discriminator used to reconstruct workflow history. |
| `EventRecord` | Carries an event or event discriminator used to reconstruct workflow history. |
| `EventType` | Carries an event or event discriminator used to reconstruct workflow history. |
| `HeartbeatEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `PluginCallEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `PluginCallStreamChunkEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `PromiseRejectedEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `PromiseResolvedEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `RunDetachedEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `SignalReceivedEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `StateMutationEvent` | Carries an event or event discriminator used to reconstruct workflow history. |
| `UpdateHandlerEvent` | Carries an event or event discriminator used to reconstruct workflow history. |

#### Durable/idempotency semantics

| Identifier | Why |
|---|---|
| `AmbiguityOutcome` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |
| `CallSemantics` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |
| `ChildOutcome` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |
| `IdempotencyReplayOutcome` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |
| `PromiseInfo` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |
| `SignalDelivery` | Expresses an outcome or guarantee for durable calls, promises, signals, or child workflows. |

#### ABI result/error/control types

| Identifier | Why |
|---|---|
| `EgressDeniedError` | Carries a guest-call result or error defined at the WASM boundary. |
| `GuestCallErrorCode` | Carries a guest-call result or error defined at the WASM boundary. |
| `GuestReturnedError` | Carries a guest-call result or error defined at the WASM boundary. |
| `OutputTruncatedError` | Carries a guest-call result or error defined at the WASM boundary. |

#### Error classification and developer-visible vocabulary

| Identifier | Why |
|---|---|
| `CleatError` | Carries error or deployment vocabulary visible to developers. |
| `EntryPointSchema` | Carries build-artifact entry-point metadata used by deployment, OpenAPI, and the Go SDK. |
| `ErrorCode` | Carries error or deployment vocabulary visible to developers. |
| `ExposureClass` | Names the workflow exposure levels visible to deployers and HTTP clients. |
| `MissingCapability` | Carries the capability identifiers and reasons reported in a deployment refusal. |
| `RetryableError` | Carries error or deployment vocabulary visible to developers. |

### Top-level functions

| Identifier | Why |
|---|---|
| `EventFromRecord` | Converts between events and the records used to replay them. |
| `EventRecordFromEvent` | Converts between events and the records used to replay them. |
| `EventsFromRecords` | Converts between events and the records used to replay them. |
| `GuestCallErrorCodes` | Lists the guest-call error codes exposed at the WASM boundary. |
| `IsRecognizedErrorCodeString` | Recognizes the error classification strings carried across the wire. |
| `ParseExposure` | Recognizes developer-facing workflow exposure levels. |
| `RecordsFromEvents` | Converts between events and the records used to replay them. |

## Database-tier only (128 types, 48 functions)

### Types

#### Raw pool handles — exported `*sql.DB` field

| Identifier | Why |
|---|---|
| `CapabilityRecord` | Exposes a raw `*sql.DB` through its `DB` field. |
| `LibraryShard` | Exposes a raw `*sql.DB` through its `DB` field. |
| `PluginNameRegistry` | Exposes a raw `*sql.DB` through its `DB` field. |
| `ReadOnlyDB` | Implements `plugin.PluginDB` over the raw pool in its `Inner` field. |
| `SQLDBAdapter` | Implements `plugin.PluginDB` over the raw pool in its `DB` field. |
| `ServiceGrantStore` | Exposes a raw `*sql.DB` through its `DB` field. |
| `TenantEgressStore` | Exposes a raw `*sql.DB` through its `DB` field. |
| `WorkerRegistry` | Exposes a raw `*sql.DB` through its `DB` field. |

#### SQL dialect and query construction

| Identifier | Why |
|---|---|
| `Dialect` | Names a SQL dialect or builds queries for one. |
| `QueryBuilder` | Names a SQL dialect or builds queries for one. |

#### Concrete stores, factories and sharding

| Identifier | Why |
|---|---|
| `MSSQLStore` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `MSSQLStoreFactory` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `MultiShard` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `MySQLStore` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `MySQLStoreFactory` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `PostgresStore` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `PostgresStoreFactory` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `Shard` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardConfig` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardPublishResult` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardedDefWriteError` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardedLibraryPublishError` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardedPublishResult` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `ShardedStore` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |
| `StoreFactory` | Names the SQL `Dialect` and the `database/sql` driver in its method set. |
| `TenantPolicyShardWriteError` | Implements SQL persistence, shard routing, or the results and failures of shard operations. |

#### Stores over an unexported pool

| Identifier | Why |
|---|---|
| `AdaptiveFlusher` | Implements storage or batched writes over a private SQL pool. |
| `DeploymentSecretStore` | Implements storage or batched writes over a private SQL pool. |
| `PluginLoader` | Implements storage or batched writes over a private SQL pool. |
| `QueueStore` | Implements storage or batched writes over a private SQL pool. |
| `SecretStore` | Implements storage or batched writes over a private SQL pool. |
| `TenantFlusherRegistry` | Implements storage or batched writes over a private SQL pool. |

#### Batched-write configuration

| Identifier | Why |
|---|---|
| `FlusherConfig` | Configures batched SQL INSERTs. |

#### Pool and tenant plumbing

| Identifier | Why |
|---|---|
| `ConcurrencyKeyHolder` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |
| `ConcurrencyKeyInfo` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |
| `DBPinger` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |
| `DBStallDetector` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |
| `PerTenantPooler` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |
| `TenantPoolReaper` | Supports SQL pool health, tenant connections, or coordination through stored concurrency keys. |

#### Fault-injection harness

| Identifier | Why |
|---|---|
| `FaultInjector` | Drives faults against a SQL pool in the test harness. |
| `FaultType` | Drives faults against a SQL pool in the test harness. |

#### Rows and row-derived reports/DTOs

| Identifier | Why |
|---|---|
| `ChangeFeedCursor` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ChangeFeedPage` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ChangeFeedPosition` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ChangeFeedRead` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ChangeFeedRow` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ChangeFeedSweep` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `DeferPhaseFailure` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `DeploymentSecretKeyCheck` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `DeploymentSecretReseal` | Reports the deployment-secret rows a reseal sweep would rewrite. |
| `InstallLibraryRequest` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `InstallLibraryResult` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `InstalledLibrary` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `InstalledLibraryMember` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `LibraryBundleSummary` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `LibraryMemberSummary` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `LibraryPrefixClash` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `MemberPluginDeps` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `PluginDef` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `PublishLibraryMember` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `PublishLibraryRequest` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `PublishLibraryResult` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `QueryStateVersionInfo` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `QueryStateWindowResult` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `Queue` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `ReadLoggingLevel` | Names the read logging policy recorded in the tenant policy row. |
| `RetentionSweepCounts` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `RetentionSweepRecord` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `RetentionWindow` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `RoutingRule` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `Schedule` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `SecretKeyCheck` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `SecretReseal` | Reports the tenant-secret rows a reseal sweep would rewrite. |
| `SignalReceipt` | Carries the SQL surrogate key of the signal row used by the audit join. |
| `StaleHold` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `StaleSetShape` | Summarizes the population of stored stale-holder rows. |
| `StaleVersionAlert` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `TenantPolicy` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `TenantPolicyBounds` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `TenantPolicyRevision` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `TenantSettings` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `TenantSettingsRevision` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `UnreadableDeploymentSecret` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `UnreadableSecret` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `UpdateRequestInfo` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `VersionMetrics` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `VersionMetricsSummary` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `WorkerKeys` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `WorkerRegistration` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `WorkflowDef` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `WorkflowInstance` | Represents the persisted workflow row, which the current GET handler serializes directly. |
| `WorkflowListPosition` | Represents a persisted SQL record or a request, projection, or report derived from those records. |
| `WorkflowMemoryStats` | Represents a persisted SQL record or a request, projection, or report derived from those records. |

#### Library catalogue and its errors

| Identifier | Why |
|---|---|
| `CapabilityEnforceOptions` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `CapabilityOverride` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `CapabilityRow` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `CapabilityState` | Names the served or disabled state recorded by the SQL capability registry. |
| `EnforceOptions` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryBundleConflictError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryBundleNotFoundError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryCatalogue` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryDefinitionCollisionError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryInstallLister` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryInstaller` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryMemberConflictError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryMemberDigestMismatchError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `LibraryPrefixHeldError` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |
| `PluginDepOverride` | Describes a SQL-backed library catalogue or its plugin and capability admission records. |

#### SQL-mechanism store seams

| Identifier | Why |
|---|---|
| `ChangeFeedReader` | Reads the per-dialect change feed using its snapshot and cursor semantics. |
| `ChangeFeedSweeper` | Sweeps the per-dialect change feed and its stored cursor history. |
| `QueryStateWindowSearcher` | Handles SQL filtering and ciphertext-aware search of the query-state column. |
| `TenantRowCounter` | Counts tenant rows by SQL table for tenant removal. |
| `WASMDigester` | Hashes stored WASM bytes in the database to avoid transferring the blob. |

#### RLS

| Identifier | Why |
|---|---|
| `RLSBypassReason` | Describes a PostgreSQL row-level security check or refusal. |
| `RLSMultiTenantRefusal` | Describes a PostgreSQL row-level security check or refusal. |

#### DSN / credential providers

| Identifier | Why |
|---|---|
| `AWSSecretsManagerProvider` | Supplies credentials for SQL connection configuration. |
| `DBCredentialProvider` | Supplies credentials for SQL connection configuration. |
| `EnvCredentialProvider` | Supplies credentials for SQL connection configuration. |
| `VaultCredentialProvider` | Supplies credentials for SQL connection configuration. |

#### Def-publish and key-gate store errors

| Identifier | Why |
|---|---|
| `KeyGateBusyError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `ListedStateTooLargeError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `SecretKeyGateError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `SecretKeyVersionError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `WorkflowDefDeployInProgressError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `WorkflowDefInUseError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `WorkflowDefIsLibraryMemberError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `WorkflowDefUnchangedError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |
| `WorkflowNameUnderLibraryPrefixError` | Reports a SQL store deployment conflict, key gate condition, or listing limit. |

### Top-level functions

| Identifier | Why |
|---|---|
| `CapabilityRecordSplit` | Splits the database registry access into separate admission and override-recording seams. |
| `CheckCapabilities` | Checks requirements against the database tier’s capability records. |
| `CheckLibraryPrefixClashes` | Checks stored workflow names for library prefix conflicts through a SQL pool. |
| `CheckMemberPluginDeps` | Applies admission rules to plugin dependencies declared in artifacts or stored definitions using the tier registry. |
| `CheckPluginDeps` | Applies admission rules to plugin dependencies declared in artifacts or stored definitions using the tier registry. |
| `CheckRLSEnforced` | Reads or interprets database role, tenant, or row-level security state for startup checks. |
| `CheckWorkflowDefReplacementPostgres` | Checks replacement of a persisted workflow definition inside a PostgreSQL transaction. |
| `CountTenants` | Reads or interprets database role, tenant, or row-level security state for startup checks. |
| `CurrentRole` | Reads or interprets database role, tenant, or row-level security state for startup checks. |
| `DecideRLSMultiTenant` | Reads or interprets database role, tenant, or row-level security state for startup checks. |
| `EnforceCapabilities` | Checks requirements against the database tier’s capability records. |
| `EnforcePluginDeps` | Applies admission rules to plugin dependencies declared in artifacts or stored definitions using the tier registry. |
| `FormatRLSBypass` | Reads or interprets database role, tenant, or row-level security state for startup checks. |
| `ListLibraryBundles` | Lists or publishes SQL-backed library bundles through a pool or shard set. |
| `MSSQLConnectionString` | Builds a SQL Server connection string or a MySQL tenant database name. |
| `MySQLTenantDatabaseName` | Builds a SQL Server connection string or a MySQL tenant database name. |
| `NewAWSSecretsManagerProvider` | Creates a provider for SQL database connection credentials. |
| `NewAdaptiveFlusher` | Builds batched INSERT machinery over a SQL pool. |
| `NewDBCredentialProvider` | Creates a provider for SQL database connection credentials. |
| `NewDeploymentSecretStore` | Builds a SQL secret store over a pool and dialect. |
| `NewDeploymentSecretStoreWithReloadableRing` | Builds a SQL secret store over a pool and dialect. |
| `NewEnvCredentialProvider` | Creates a provider for SQL database connection credentials. |
| `NewFaultInjector` | Injects database faults through a raw SQL pool. |
| `NewMSSQLStore` | Builds a store or loader over a raw SQL pool. |
| `NewMSSQLStoreFactory` | Builds a dialect-specific store factory from connection configuration or a raw SQL pool. |
| `NewMySQLStore` | Builds a store or loader over a raw SQL pool. |
| `NewMySQLStoreFactory` | Builds a dialect-specific store factory from connection configuration or a raw SQL pool. |
| `NewPluginLoader` | Builds a store or loader over a raw SQL pool. |
| `NewPostgresStore` | Builds a store or loader over a raw SQL pool. |
| `NewPostgresStoreFactory` | Builds a dialect-specific store factory from connection configuration or a raw SQL pool. |
| `NewQueryBuilder` | Builds SQL text for the supplied dialect. |
| `NewQueueStore` | Builds a store or loader over a raw SQL pool. |
| `NewSecretStore` | Builds a SQL secret store over a pool and dialect. |
| `NewSecretStoreWithReloadableRing` | Builds a SQL secret store over a pool and dialect. |
| `NewSecretStoreWithRing` | Builds a SQL secret store over a pool and dialect. |
| `NewShardedStore` | Routes operations to initialized, migrated SQL shard stores. |
| `NewTenantFlusherRegistry` | Builds batched INSERT machinery over a SQL pool. |
| `NewVaultCredentialProvider` | Creates a provider for SQL database connection credentials. |
| `PublishLibraryBundle` | Lists or publishes SQL-backed library bundles through a pool or shard set. |
| `PublishLibraryBundleToShards` | Lists or publishes SQL-backed library bundles through a pool or shard set. |
| `RegistrySplit` | Splits the database registry access into separate admission and override-recording seams. |
| `ResolvePlugins` | Resolves dependency constraints against stored plugin definitions through a raw SQL pool. |
| `StoreErrorIsTransient` | Classifies retryable SQL store failures such as deadlocks and serialization failures. |
| `TenantSuspended` | Obtains the suspension decision for the tier’s stored tenant policy and fails closed when it cannot be established. |
| `ValidateLibraryRef` | Validates identifiers or requests for the SQL-backed library catalogue. |
| `ValidatePublishLibraryRequest` | Validates identifiers or requests for the SQL-backed library catalogue. |
| `WithDB` | Supplies the engine with a raw SQL pool. |
| `WithSchema` | Sets the SQL schema used by the engine. |

## Internal-by-intent (106 types, 177 functions)

### Types

#### Engine/app/runtime machinery

| Identifier | Why |
|---|---|
| `App` | Wires the engine, worker app, or WASM execution backend. |
| `AppConfig` | Wires the engine, worker app, or WASM execution backend. |
| `ComponentCompileRefusedError` | Wires the engine, worker app, or WASM execution backend. |
| `ComponentPrecompile` | Wires the engine, worker app, or WASM execution backend. |
| `Engine` | Wires the engine, worker app, or WASM execution backend. |
| `EngineOption` | Wires the engine, worker app, or WASM execution backend. |
| `ExecResult` | Carries results from the engine’s WASM execution backend. |
| `GenerationKey` | Wires the engine, worker app, or WASM execution backend. |
| `HostHandler` | Wires host functions into the wazero runtime. |
| `Runtime` | Wires the engine, worker app, or WASM execution backend. |
| `StartOptions` | Wires the engine, worker app, or WASM execution backend. |
| `WASMCache` | Wires the engine, worker app, or WASM execution backend. |
| `WasmBackend` | Wires the engine, worker app, or WASM execution backend. |
| `WasmDiskCache` | Wires the engine, worker app, or WASM execution backend. |
| `WasmtimeOption` | Wires the engine, worker app, or WASM execution backend. |
| `WorkflowFilter` | Wires the engine, worker app, or WASM execution backend. |
| `WorkflowState` | Wires the engine, worker app, or WASM execution backend. |

#### Streaming and residency

| Identifier | Why |
|---|---|
| `LiveChunk` | Manages live stream delivery or resident workflow instances in a worker. |
| `ResidencyConfig` | Manages live stream delivery or resident workflow instances in a worker. |
| `ResidentRun` | Manages live stream delivery or resident workflow instances in a worker. |
| `ResidentRunInfo` | Manages live stream delivery or resident workflow instances in a worker. |
| `ResidentSet` | Manages live stream delivery or resident workflow instances in a worker. |
| `StreamHub` | Manages live stream delivery or resident workflow instances in a worker. |
| `StreamSub` | Manages live stream delivery or resident workflow instances in a worker. |

#### Crypto components and stored-cipher form

| Identifier | Why |
|---|---|
| `KeyRing` | Implements engine payload encryption, key handling, or ciphertext representation. |
| `PayloadEncryption` | Implements engine payload encryption, key handling, or ciphertext representation. |
| `PayloadEncryptionState` | Implements engine payload encryption, key handling, or ciphertext representation. |
| `PayloadForm` | Describes the key form used by stored ciphertext. |
| `ReloadResult` | Implements engine payload encryption, key handling, or ciphertext representation. |
| `ReloadableKeyRing` | Implements engine payload encryption, key handling, or ciphertext representation. |
| `VersionedKey` | Implements engine payload encryption, key handling, or ciphertext representation. |

#### Seams the worker injects

| Identifier | Why |
|---|---|
| `AmbiguityResolver` | Defines a service or fetch seam used by the worker to execute host calls. |
| `Fetcher` | Defines a service or fetch seam used by the worker to execute host calls. |
| `IdempotencyKeyReplayer` | Defines a service or fetch seam used by the worker to execute host calls. |
| `IdempotentCaller` | Defines a service or fetch seam used by the worker to execute host calls. |
| `ServiceCaller` | Defines a service or fetch seam used by the worker to execute host calls. |
| `ServiceError` | Carries the worker’s Go-side classification of an outbound service response. |

#### Egress guarding

| Identifier | Why |
|---|---|
| `EgressGuard` | Configures or enforces process-local egress policy. |
| `EgressRangeClass` | Configures or enforces process-local egress policy. |
| `HostAllowlist` | Configures or enforces process-local egress policy. |

#### Plugin registry, guard, observer

| Identifier | Why |
|---|---|
| `CloseablePlugin` | Tracks or controls plugin calls in a worker. |
| `PluginCallGuard` | Tracks or controls plugin calls in a worker. |
| `PluginCallObserver` | Tracks or controls plugin calls in a worker. |
| `PluginRegistry` | Tracks or controls plugin calls in a worker. |
| `PluginStreamRegistry` | Tracks or controls plugin calls in a worker. |

#### Replay/debug, control flow and admin-verb results

| Identifier | Why |
|---|---|
| `ExecutionResult` | Carries engine execution control, CLI replay debugging, plugin admission, or admin-operation state. |
| `PluginConstraint` | Carries version constraints for the engine’s current plugin admission hook. |
| `ReplayPolicy` | Configures the engine’s current plugin replay hook. |
| `ReplayStepAction` | Controls the CLI’s step-by-step replay. |
| `ReplayStepCallback` | Lets the CLI decide whether to continue stepping through replay. |
| `SettleReceipt` | Reports which run an admin operation settled and whether it forwarded along a run chain. |
| `SuspendError` | Carries engine execution control, CLI replay debugging, plugin admission, or admin-operation state. |
| `SuspendResult` | Carries engine execution control, CLI replay debugging, plugin admission, or admin-operation state. |

#### Compaction

| Identifier | Why |
|---|---|
| `CompactedChild` | Represents the engine’s compacted history format. |
| `CompactedDefer` | Represents the engine’s compacted history format. |
| `CompactedEvent` | Represents the engine’s compacted history format. |
| `CompactionState` | Represents the engine’s compacted history format. |
| `TruncationSummary` | Represents the engine’s compacted history format. |

#### Module-boundary identity and typed Go errors

| Identifier | Why |
|---|---|
| `Caller` | Passes caller identity across the module boundary without importing the auth package. |
| `ErrExposureLoosened` | Carries Go-side identity or error details for the worker or CLI to translate. |
| `ErrExposurePublicNotOptedIn` | Carries Go-side identity or error details for the worker or CLI to translate. |
| `MissingPlugin` | Carries Go-side identity or error details for the worker or CLI to translate. |
| `UnmetCapabilitiesError` | Carries Go-side identity or error details for the worker or CLI to translate. |
| `UnmetPluginDepsError` | Carries Go-side identity or error details for the worker or CLI to translate. |
| `WorkflowNotOpenError` | Carries Go-side identity or error details for the worker or CLI to translate. |

#### Version GC

| Identifier | Why |
|---|---|
| `GCOptions` | Configures version garbage collection or reports its results. |
| `GCResult` | Configures version garbage collection or reports its results. |

#### The 11 primary store interfaces

| Identifier | Why |
|---|---|
| `ChildWorkflowStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `ConcurrencyKeyStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `DeferPhaseStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `PromiseStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `SettleReceiptStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `SignalIdempotencyStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `SignalReceiptStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `SignalStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `UpdateOutcomeStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `UpdateStore` | Defines a storage-neutral persistence seam that a backend implements. |
| `WorkflowStore` | Defines a storage-neutral persistence seam that a backend implements. |

#### Narrow admission/registry seams

| Identifier | Why |
|---|---|
| `CapabilityCheckReleaser` | Defines a replaceable capability or plugin admission seam. |
| `CapabilityOverrideRecorder` | Defines a replaceable capability or plugin admission seam. |
| `CapabilityRecordAccess` | Defines a replaceable capability or plugin admission seam. |
| `CapabilitySource` | Defines a replaceable capability or plugin admission seam. |
| `EventWriteFailureCounter` | Defines a replaceable capability or plugin admission seam. |
| `OverrideRecorder` | Defines a replaceable capability or plugin admission seam. |
| `PluginCheckReleaser` | Defines a replaceable capability or plugin admission seam. |
| `PluginRegistryAccess` | Defines a replaceable capability or plugin admission seam. |
| `PluginSource` | Defines a replaceable capability or plugin admission seam. |

#### Narrow row/DTO store seams

| Identifier | Why |
|---|---|
| `CallerRecordingStore` | Lets handlers optionally record caller identity through the same pattern as `SignalIdempotencyStore`. |
| `DefExposureReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `DeferPhaseFailureMarker` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `EventChecksumReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `HeldRunMarker` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `NoTenantSuspensionMarker` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `QueryStateVersionReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `RetentionSweepRecorder` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `RunLimitsReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `StaleHolderReaper` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `StreamChunkTailReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantExposurePolicyReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantLister` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantPolicyBoundsReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantPolicyReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantPolicyWriter` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantSettingsReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `TenantSuspensionReader` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |
| `VersionStoreResolver` | Defines a narrow storage-neutral seam for a handler, worker, or maintenance operation. |

### Top-level functions

The other exported `With*` functions are internal engine options or context
helpers. `WithDB` supplies the pool and `WithSchema` supplies the SQL schema,
so both are listed in the database tier.

Use `go doc -all ./engine | grep -E '^func With'` to re-list those options.

| Identifier | Why |
|---|---|
| `BinaryPluginDeps` | Inspects a WASM artifact for dependencies or required calls during admission. |
| `CatchUpLimitOrDefault` | Implements schedule validation, defaults, or timing for the engine. |
| `CheckScheme` | Supports the worker’s process-local egress checks. |
| `CheckStaleVersions` | Supports version inventory, metrics, or alerts in the worker. |
| `CheckWasmInstanceTimeoutFloor` | Validates or bounds timeouts for the execution runtime. |
| `ClampToCeiling` | Validates or bounds timeouts for the execution runtime. |
| `CodeID` | Derives an identifier or digest for WASM bytes used by engine tooling. |
| `CollectVersionMetrics` | Supports version inventory, metrics, or alerts in the worker. |
| `CommandLineActor` | Supplies CLI audit identity or deployment output. |
| `CompactWorkflowHistory` | Runs the engine’s history-compaction operation against a workflow store. |
| `CompiledComponentSizeEstimate` | Supports memory budgeting and residency decisions inside the worker. |
| `CompiledSizeEstimate` | Supports memory budgeting and residency decisions inside the worker. |
| `DearestResidentInstanceBytes` | Supports memory budgeting and residency decisions inside the worker. |
| `DeclaredExposureFromSchemas` | Resolves deployment exposure from the artifact declaration, request, or tenant policy. |
| `DefaultGCOptions` | Supports version retirement and garbage collection tooling. |
| `DefaultResidencyConfig` | Supports memory budgeting and residency decisions inside the worker. |
| `DeferralsFromHistory` | Reconstructs the engine’s registered deferrals from replay history. |
| `DurableCallIdempotencyKey` | Derives engine-local keys or input digests for durable-call dispatch. |
| `EventWriteBackoff` | Calculates the worker’s backoff after an event write failure. |
| `ForceComplete` | Implements or checks control flow for worker and CLI admin operations. |
| `ForceFail` | Implements or checks control flow for worker and CLI admin operations. |
| `FreshCallCount` | Exposes internal runtime instrumentation. |
| `FreshStepCount` | Exposes internal runtime instrumentation. |
| `GarbageCollectVersions` | Supports version retirement and garbage collection tooling. |
| `IdempotencyInputDigest` | Derives engine-local keys or input digests for durable-call dispatch. |
| `InterruptStats` | Exposes internal runtime instrumentation. |
| `IsEmptyStreamMarker` | Identifies the engine’s placeholder for a stream that returned no chunks. |
| `IsRedrivableStatus` | Implements or checks control flow for worker and CLI admin operations. |
| `KeyVersionFromEnv` | Loads or assembles engine encryption key material. |
| `LoadRedactPatterns` | Implements shared worker and CLI redaction. |
| `LoadScheduleLocation` | Implements schedule validation, defaults, or timing for the engine. |
| `LogStaleAlerts` | Supports version inventory, metrics, or alerts in the worker. |
| `MasterKeyFromEnv` | Loads or assembles engine encryption key material. |
| `MeasureInterrupt` | Exposes internal runtime instrumentation. |
| `MisfirePolicyOrDefault` | Implements schedule validation, defaults, or timing for the engine. |
| `NewAmbiguousError` | Constructs an engine error wrapper around the contract error code. |
| `NewApp` | Assembles execution components for the worker or embedded runner. |
| `NewCancelledError` | Constructs an engine error wrapper around the contract error code. |
| `NewEngine` | Assembles execution components for the worker or embedded runner. |
| `NewHostAllowlist` | Supports the worker’s process-local egress checks. |
| `NewKeyRing` | Loads or assembles engine encryption key material. |
| `NewPayloadEncryption` | Constructs the engine’s payload encryption component. |
| `NewPayloadEncryptionWithReloadableRing` | Constructs the engine’s payload encryption component. |
| `NewPayloadEncryptionWithRing` | Constructs the engine’s payload encryption component. |
| `NewPermanentError` | Constructs an engine error wrapper around the contract error code. |
| `NewPluginCallGuard` | Sets up process-local plugin call control or dispatch. |
| `NewPluginDeploymentSecrets` | Adapts engine secret or payload access to the plugin runtime. |
| `NewPluginPayloads` | Adapts engine secret or payload access to the plugin runtime. |
| `NewPluginRegistry` | Sets up process-local plugin call control or dispatch. |
| `NewPluginSecrets` | Adapts engine secret or payload access to the plugin runtime. |
| `NewPluginStreamRegistry` | Sets up process-local plugin call control or dispatch. |
| `NewReloadableKeyRing` | Loads or assembles engine encryption key material. |
| `NewResidentSet` | Supports memory budgeting and residency decisions inside the worker. |
| `NewRetriesExhaustedError` | Constructs an engine error wrapper around the contract error code. |
| `NewRuntime` | Selects or initializes WASM execution and caching machinery. |
| `NewScopedPluginDeploymentSecrets` | Adapts engine secret or payload access to the plugin runtime. |
| `NewStreamHub` | Sets up in-process delivery to live stream subscribers. |
| `NewTimeoutError` | Constructs an engine error wrapper around the contract error code. |
| `NewTransientError` | Constructs an engine error wrapper around the contract error code. |
| `NewWASMCache` | Selects or initializes WASM execution and caching machinery. |
| `NewWasmDiskCache` | Selects or initializes WASM execution and caching machinery. |
| `NewWasmtimeBackend` | Selects or initializes WASM execution and caching machinery. |
| `NextCronTime` | Implements schedule validation, defaults, or timing for the engine. |
| `NextCronTimeIn` | Implements schedule validation, defaults, or timing for the engine. |
| `NonExemptibleRanges` | Supports the worker’s process-local egress checks. |
| `OverlapPolicyOrDefault` | Implements schedule validation, defaults, or timing for the engine. |
| `ParseServiceError` | Converts an outbound service response to the worker’s internal Go error. |
| `PurgeVersions` | Supports version retirement and garbage collection tooling. |
| `ReReplay` | Implements or checks control flow for worker and CLI admin operations. |
| `Redact` | Implements shared worker and CLI redaction. |
| `RedactEventRecordForEgress` | Implements shared worker and CLI redaction. |
| `RedactEventRecordsForEgress` | Implements shared worker and CLI redaction. |
| `RedactMap` | Implements shared worker and CLI redaction. |
| `RedactWorkflowInstanceForEgress` | Implements shared worker and CLI redaction. |
| `RegisterVersionHandler` | Supports version inventory, metrics, or alerts in the worker. |
| `ReplayStepCount` | Exposes internal runtime instrumentation. |
| `RequiredCallIDs` | Inspects a WASM artifact for dependencies or required calls during admission. |
| `ResetPatterns` | Implements shared worker and CLI redaction. |
| `ResolveDeployableExposure` | Resolves deployment exposure from the artifact declaration, request, or tenant policy. |
| `ResolveExposure` | Resolves deployment exposure from the artifact declaration, request, or tenant policy. |
| `ResolveSecretRefs` | Handles secret placeholders for engine callers. |
| `ResolveStep` | Implements or checks control flow for worker and CLI admin operations. |
| `ResultRejectionMessage` | Extracts the reason the worker uses when rejecting a workflow result. |
| `RetiredAt` | Supports version retirement and garbage collection tooling. |
| `RetryWorkflow` | Implements or checks control flow for worker and CLI admin operations. |
| `RunSerializeComponentChild` | Runs the worker’s component serialization subprocess entry point. |
| `RunsOnWasmtime` | Selects or initializes WASM execution and caching machinery. |
| `SecretKeyRingFromEnv` | Loads or assembles engine encryption key material. |
| `SecretRefNames` | Handles secret placeholders for engine callers. |
| `StaticVersionStore` | Supports version inventory, metrics, or alerts in the worker. |
| `UpdateNowMs` | Updates the engine clock snapshot used in execution. |
| `ValidateCronExpr` | Implements schedule validation, defaults, or timing for the engine. |
| `ValidateMisfirePolicy` | Implements schedule validation, defaults, or timing for the engine. |
| `ValidateOverlapPolicy` | Implements schedule validation, defaults, or timing for the engine. |
| `ValidateParentClosePolicy` | Validates engine inputs for workflow scheduling and lifecycle. |
| `ValidatePriority` | Validates engine inputs for workflow scheduling and lifecycle. |
| `ValidateTimezone` | Implements schedule validation, defaults, or timing for the engine. |
| `ValidateVersionCompatibility` | Checks deployment compatibility of old and new definitions for the worker. |
| `VersionSatisfies` | Evaluates constraints for the engine’s current plugin admission hook. |
| `WASMDigest` | Derives an identifier or digest for WASM bytes used by engine tooling. |
| `WithAllowVersionMismatch` | Configures workflow execution or injects a dependency into the engine. |
| `WithAmbiguityResolver` | Configures workflow execution or injects a dependency into the engine. |
| `WithBackend` | Configures workflow execution or injects a dependency into the engine. |
| `WithBackends` | Configures workflow execution or injects a dependency into the engine. |
| `WithCanStartNewWork` | Configures workflow execution or injects a dependency into the engine. |
| `WithCancellationCheckInterval` | Configures workflow execution or injects a dependency into the engine. |
| `WithChildBindingOverride` | Configures workflow execution or injects a dependency into the engine. |
| `WithChildBindingPolicy` | Configures workflow execution or injects a dependency into the engine. |
| `WithChildWorkflowStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithClock` | Configures workflow execution or injects a dependency into the engine. |
| `WithCompactionState` | Configures workflow execution or injects a dependency into the engine. |
| `WithCompactionTailChecksum` | Configures workflow execution or injects a dependency into the engine. |
| `WithConcurrencyKeyStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithContinueAsNewHandler` | Configures workflow execution or injects a dependency into the engine. |
| `WithDefName` | Configures workflow execution or injects a dependency into the engine. |
| `WithDefVersion` | Configures workflow execution or injects a dependency into the engine. |
| `WithDefaultWorkflowTimeout` | Configures workflow execution or injects a dependency into the engine. |
| `WithDeferPassBudget` | Configures workflow execution or injects a dependency into the engine. |
| `WithDeferPhase` | Configures workflow execution or injects a dependency into the engine. |
| `WithEncryption` | Configures workflow execution or injects a dependency into the engine. |
| `WithFetcher` | Configures workflow execution or injects a dependency into the engine. |
| `WithFlushRetryWindow` | Configures workflow execution or injects a dependency into the engine. |
| `WithFlusherRegistry` | Injects the optional event flusher into engine wiring. |
| `WithGeneration` | Configures workflow execution or injects a dependency into the engine. |
| `WithHardStopSignal` | Configures workflow execution or injects a dependency into the engine. |
| `WithHeldReclaimAfter` | Passes held-run reclamation timing through an internal context. |
| `WithHostRetryBudget` | Configures workflow execution or injects a dependency into the engine. |
| `WithIdempotencyKeyOps` | Configures workflow execution or injects a dependency into the engine. |
| `WithIdempotencyKeyReplayer` | Configures workflow execution or injects a dependency into the engine. |
| `WithIdempotencyKeyRetention` | Configures workflow execution or injects a dependency into the engine. |
| `WithInitialEventCount` | Configures workflow execution or injects a dependency into the engine. |
| `WithLogger` | Configures workflow execution or injects a dependency into the engine. |
| `WithMaxQuotaChildren` | Configures workflow execution or injects a dependency into the engine. |
| `WithMaxQuotaConcurrencyKeys` | Configures workflow execution or injects a dependency into the engine. |
| `WithMaxQuotaEvents` | Configures workflow execution or injects a dependency into the engine. |
| `WithMaxQuotaSchedules` | Configures workflow execution or injects a dependency into the engine. |
| `WithMaxRetryAttempts` | Configures workflow execution or injects a dependency into the engine. |
| `WithNoPerStepFlush` | Configures workflow execution or injects a dependency into the engine. |
| `WithPluginCallGuard` | Configures workflow execution or injects a dependency into the engine. |
| `WithPluginCallObserver` | Configures workflow execution or injects a dependency into the engine. |
| `WithPluginRegistry` | Configures workflow execution or injects a dependency into the engine. |
| `WithPluginStreamRegistry` | Configures workflow execution or injects a dependency into the engine. |
| `WithPromiseStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithQueryStatePublisher` | Configures workflow execution or injects a dependency into the engine. |
| `WithReplayStepCallback` | Configures workflow execution or injects a dependency into the engine. |
| `WithRequireSignalAuth` | Configures workflow execution or injects a dependency into the engine. |
| `WithResidency` | Configures workflow execution or injects a dependency into the engine. |
| `WithShutdownSignal` | Configures workflow execution or injects a dependency into the engine. |
| `WithSignalAuthCheck` | Configures workflow execution or injects a dependency into the engine. |
| `WithSignalStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithStopAtLastStoppable` | Configures workflow execution or injects a dependency into the engine. |
| `WithStreamHub` | Configures workflow execution or injects a dependency into the engine. |
| `WithTenantID` | Configures workflow execution or injects a dependency into the engine. |
| `WithTraceID` | Configures workflow execution or injects a dependency into the engine. |
| `WithUpdateStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithVersionValidation` | Configures workflow execution or injects a dependency into the engine. |
| `WithWASMInstanceTimeout` | Configures workflow execution or injects a dependency into the engine. |
| `WithWasmCumulativeAllocationMax` | Configures workflow execution or injects a dependency into the engine. |
| `WithWasmWallClockCeiling` | Configures workflow execution or injects a dependency into the engine. |
| `WithWasmtimeCompileHeadroom` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeComponentPrecompile` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeComponentPrecompileFallbackHook` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeDeferBudget` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeExecutionTimeout` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeInstructionLimit` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeLogger` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeMemoryLimits` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeModuleCacheMaxBytes` | Configures the worker’s wasmtime backend. |
| `WithWasmtimeModuleCacheMaxEntries` | Configures the worker’s wasmtime backend. |
| `WithWorkerID` | Configures workflow execution or injects a dependency into the engine. |
| `WithWorkflowEventVerifier` | Configures workflow execution or injects a dependency into the engine. |
| `WithWorkflowID` | Configures workflow execution or injects a dependency into the engine. |
| `WithWorkflowStartTime` | Configures workflow execution or injects a dependency into the engine. |
| `WithWorkflowState` | Configures workflow execution or injects a dependency into the engine. |
| `WithWorkflowStore` | Configures workflow execution or injects a dependency into the engine. |
| `WithWriteAheadIntentOps` | Configures workflow execution or injects a dependency into the engine. |
| `WorkflowDefUnchangedCLIOutput` | Supplies CLI audit identity or deployment output. |

## Methods (1007)

Methods inherit the class of their receiver. The exception is
`(*Engine).DB()`, which is database-tier only because it returns the raw
`*sql.DB` pool. `(*MySQLStoreFactory).CreateTenantDatabase` and
`(*MySQLStoreFactory).TenantDB` also return raw pools and inherit their
receiver’s database-tier class. Exported fields and interface members
inherit the class of their enclosing type.

## Constants and variables

A constant or variable takes the class of its declaration block, including
standalone declarations. A typed vocabulary block takes its type’s class,
including members with an implicit type. The untyped blocks and families
listed below take their class from the vocabulary or storage mechanism they
express. Other untyped declarations are internal-by-intent.

| Declaration block or family | Class | Why |
|---|---|---|
| `AmbiguityOutcome`, `CallSemantics`, `IdempotencyReplayOutcome` | Contract-neutral | Durable call and replay vocabulary. |
| `ErrorCode`, `EventType`, `ExposureClass` | Contract-neutral | Wire error, history, and deployment vocabulary. |
| `CapabilityCodeTierLacks`, `CapabilityCodeDisabledByDeployment` | Contract-neutral | Missing-capability codes carried in the deployment refusal. |
| `Dialect`, `FaultType`, `ReadLoggingLevel` | Database-tier only | SQL dialects, SQL fault injection, and tenant row policy. |
| `CapabilityServed`, `CapabilityDisabled` | Database-tier only | States persisted by the SQL capability registry. |
| `EventCode*` | Database-tier only | Compact event encoding for JSONB storage. |
| `DefaultBatchFlush*` | Database-tier only | Batch defaults for SQL INSERTs. |
| `RetentionArm*`, `SecretKeyLiveWindow`, `EncryptedEventColumns` | Database-tier only | SQL retention sweep arms, key gate liveness, and encrypted event columns. |
| `ErrNoDeploymentSecretDB`, `ErrNoSecretDB`, `ErrCapabilityRecordUnavailable` | Database-tier only | Missing raw handles or unreadable pool capability records. |
| `ErrChangeFeedCursorExpired`, `ErrChangeFeedDisabled` | Database-tier only | SQL change feed cursor and availability failures. |
| `ErrLibraryBundleConflict`, `ErrLibraryBundleNotFound`, `ErrLibraryDefinitionCollision`, `ErrLibraryMemberConflict`, `ErrLibraryMemberDigestMismatch`, `ErrLibraryPublishRefused` | Database-tier only | SQL library catalogue failures. |
| `ErrWorkflowDefDeployInProgress`, `ErrWorkflowDefInUse`, `ErrWorkflowDefIsLibraryMember`, `ErrWorkflowDefUnchanged`, `ErrWorkflowNameUnderLibraryPrefix` | Database-tier only | SQL deployment conflicts and refusals. |
| `EgressRangeClass`, `PayloadForm`, `ReplayStepAction` | Internal-by-intent | Worker egress rules, stored ciphertext form, and CLI replay controls. |

## Not done

The pool fields, raw-handle signatures, and all other exports remain available
as before. No narrowing is proposed, consistent with #4882. The legacy package
comments, a cross-reference from the implementation-boundary inventory,
the wasmtest export work (#4938), and declared response shapes (#4935) are
outside this inventory.

## References

- [#4882, package stability](https://github.com/cleat-team/cleat/issues/4882)
- [#4930, developer contract](https://github.com/cleat-team/cleat/issues/4930)
- [#4941, surface classification](https://github.com/cleat-team/cleat/issues/4941)
- [#4976, capability records](https://github.com/cleat-team/cleat/issues/4976)
- [Implementation boundary](../design/implementation-boundary.md), section 2.4
