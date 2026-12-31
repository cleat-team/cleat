package main

// The wire components the core/admin/infrastructure surface owns (cleat#4877,
// child C3): the infrastructure probes, the worker-level admin routes, the
// tenant's key and policy routes, the schedule routes, the definition and
// library reads, the OpenAPI document, and the engine-installed version routes.
//
// # The rules this file follows (C1's, restated where C3 leans on them)
//
//   - MIRROR RULE. A mirror's fields are EXPORTED and its json tags are copied
//     FIELD FOR FIELD from the storage type, omitempty included. The schema
//     emitter derives a response field's requiredness from those tags, so a
//     dropped omitempty would publish a required field the server may omit. The
//     two-way comparison (wire_schema_test.go) reds by name if either side gains
//     a field the other lacks. Exported fields matter for a second reason:
//     scripts/check-test-only-code.sh runs staticcheck U1000 with -tests=false,
//     which exempts exported fields and reports unexported ones -- a
//     reflection-only mirror with lower-case fields is legal Go, correct at
//     runtime, and would add one deadcode-baseline entry per field.
//
//   - EXTRACTION RULE. A reply whose current shape is an anonymous struct or a
//     map literal becomes a named struct. Anonymous struct -> named struct keeps
//     the response bytes identical. Map -> struct does NOT: encoding/json sorts
//     map keys and emits struct fields in declaration order, so a map extraction
//     is proven by decode-equality, never byte equality. The two library
//     wrappers are the exception in the other direction -- an existing test
//     compares their whole bodies as strings -- so those structs keep the
//     storage types' declaration order and initialise their slices non-nil.
//
//   - $REF RULE. A component is registered once, by VALUE, and a field whose Go
//     type is a registered component's type emits a $ref instead of inlining it.
//     That is why WorkflowDefSummaryWire.Memory is *WorkflowMemoryStatsWire and
//     not *engine.WorkflowMemoryStats: with the storage type the emitter would
//     inline the storage struct and the nullable $ref would never appear.
//
//   - TWO REQUIREDNESS RULES. Responses (registerComponent/registerMirror)
//     derive requiredness from the ABSENCE of omitempty (plus the struct-kind
//     clause). Requests (registerRequest) take it from cleat:"required" alone,
//     because omitempty describes Go marshalling, not endpoint validation.
//
//   - UNTAGGED FIELDS emit their GO FIELD NAME as the property name
//     (wire_schema.go's fallback). versionwire.GCResult, which the handler serves
//     directly and the GCResultWire component is registered over, is untagged, so
//     GCResultWire publishes VersionsRemoved/VersionsSkipped/Errors -- not
//     snake_case, and no rename is permitted here. Errors []error emits
//     `array of {}` (measured 2026-12-12:
//     {"VersionsRemoved":2,"VersionsSkipped":1,"Errors":[{}]}).
//
// # The scalar landmine
//
// componentTypeNames() maps every registered Go type to its name and panics on a
// duplicate. Registering a bare `string` would make every string field in every
// component a $ref to it; a bare `struct{}` would capture every empty struct.
// MetricsText and OpenAPIDocumentWire are named types for exactly that reason --
// never register `string` or `struct{}`.
//
// # The hand-declared components
//
// MetricsText and OpenAPIDocumentWire have what C1's file calls a hand-declared
// shape. Their mechanical guard IS the slot-coverage table: the /metrics and
// /api/openapi.json rows assert that the 2XX body is that component's $ref, so a
// component registered and referenced by nothing cannot happen silently.

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/versionwire"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	"github.com/cleat-team/cleat/plugin"
)

// ---------------------------------------------------------------------------
// Mirrors over storage types (the only components with a two-way tag-test row)
// ---------------------------------------------------------------------------

// ScheduleWire is the wire shape of engine.Schedule.
//
// IdempotencyKey is deliberately absent: the storage type carries it as
// `json:"-"`, so it is never on the wire and the two-way row skips it.
type ScheduleWire struct {
	Name           string          `json:"name"`
	DefName        string          `json:"def_name"`
	EntryPoint     string          `json:"entry_point"`
	CronExpression string          `json:"cron_expression"`
	Input          json.RawMessage `json:"input"`
	DisabledAt     *time.Time      `json:"disabled_at,omitempty"`
	NextRunAt      time.Time       `json:"next_run_at"`
	LastRunAt      *time.Time      `json:"last_run_at,omitempty"`
	Timezone       string          `json:"timezone"`
	MisfirePolicy  string          `json:"misfire_policy"`
	CatchUpLimit   int             `json:"catch_up_limit"`
	OverlapPolicy  string          `json:"overlap_policy"`
	LastRunID      string          `json:"last_run_id,omitempty"`
	// TenantID identifies the tenant that owns the schedule.
	TenantID string `json:"tenant_id"`
}

// WorkflowDefWire describes a deployed version in the OpenAPI document.
// ReplaceUnderOpenRuns is absent because the storage type tags it `json:"-"`.
type WorkflowDefWire struct {
	SortableStateKeys       []string                           `json:"sortable_state_keys,omitempty"`
	Name                    string                             `json:"name"`
	Version                 int                                `json:"version"`
	WASMBytes               []byte                             `json:"wasm_bytes,omitempty"`
	ABIVersion              int                                `json:"abi_version"`
	MinVersion              int                                `json:"min_version"`
	PluginDeps              map[string]string                  `json:"plugin_deps,omitempty"`
	CreatedAt               time.Time                          `json:"created_at"`
	EntryPointSchemas       map[string]engine.EntryPointSchema `json:"entry_point_schemas,omitempty"`
	InputValidationDisabled bool                               `json:"input_validation_disabled,omitempty"`
	Exposure                engine.ExposureClass               `json:"exposure"`
	DisabledAt              *time.Time                         `json:"disabled_at,omitempty"`
	// Non-contract: the database tier uses this flag to decide version collection.
	// A second implementation may omit it.
	GCEligible       bool `json:"gc_eligible"`
	MaxHistoryLength int  `json:"max_history_length,omitempty"`
	MaxMemoryMB      int  `json:"max_memory_mb,omitempty"`
}

// InstalledLibraryWire is the wire shape of engine.InstalledLibrary.
type InstalledLibraryWire struct {
	Library       string    `json:"library"`
	BundleVersion string    `json:"bundle_version"`
	InstalledAt   time.Time `json:"installed_at"`
	// InstalledBy identifies the operator that installed the bundle.
	InstalledBy string `json:"installed_by,omitempty"`
}

// InstalledLibraryMemberWire is the wire shape of engine.InstalledLibraryMember.
// It has its OWN row: the one-level comparison reads a nested slice as
// array-of-object on both sides, so a field added to this nested storage struct
// would otherwise red nothing.
type InstalledLibraryMemberWire struct {
	Name     string               `json:"name"`
	Version  int                  `json:"version"`
	Exposure engine.ExposureClass `json:"exposure"`
}

// InstallLibraryResultWire is the wire shape of engine.InstallLibraryResult.
type InstallLibraryResultWire struct {
	Library               string                       `json:"library"`
	BundleVersion         string                       `json:"bundle_version"`
	PreviousBundleVersion string                       `json:"previous_bundle_version,omitempty"`
	Members               []InstalledLibraryMemberWire `json:"members"`
	// CapabilityCheck is present when a member's required capability set could not be
	// judged and it was admitted without that check (cleat#5260, the deploy's §9.10 body).
	CapabilityCheck *UnmeasuredCapabilitySet `json:"capability_check,omitempty"`
}

// LibraryBundleSummaryWire is the wire shape of engine.LibraryBundleSummary.
//
// Its declaration ORDER is load-bearing: TestTheLibraryReadBodiesArePinnedForTheClient
// compares the whole served body as a string, and the two-way tag row compares
// tags rather than order, so this test is the only guard on the order.
type LibraryBundleSummaryWire struct {
	Library       string    `json:"library"`
	BundleVersion string    `json:"bundle_version"`
	PublishedAt   time.Time `json:"published_at"`
	// PublishedBy identifies the publisher. The tenant route blanks it.
	PublishedBy string                     `json:"published_by,omitempty"`
	Members     []LibraryMemberSummaryWire `json:"members"`
}

// LibraryMemberSummaryWire is the wire shape of engine.LibraryMemberSummary,
// with its own row for the nested-member reason above.
type LibraryMemberSummaryWire struct {
	Name       string               `json:"name"`
	Version    int                  `json:"version"`
	WasmSHA256 string               `json:"wasm_sha256"`
	WasmLength int64                `json:"wasm_length"`
	Exposure   engine.ExposureClass `json:"exposure"`
}

// PluginInfoWire is the plugin descriptor in the discovery response.
type PluginInfoWire struct {
	Name           string                `json:"name"`
	Version        string                `json:"version"`
	Description    string                `json:"description"`
	Author         string                `json:"author,omitempty"`
	Requires       []string              `json:"requires,omitempty"`
	DatabaseAccess plugin.DatabaseAccess `json:"database_access,omitempty"`
}

// PluginStatusWire is one /api/plugins element. The descriptor is embedded
// to keep its fields at the same level as the health fields.
type PluginStatusWire struct {
	PluginInfoWire
	Healthy bool   `json:"healthy"`
	Error   string `json:"error,omitempty"`
}

// WorkflowMemoryStatsWire is the wire shape of engine.WorkflowMemoryStats. It is
// registered as a VALUE so *WorkflowMemoryStatsWire emits the nullable $ref the
// definitions list requires.
type WorkflowMemoryStatsWire struct {
	DefName     string  `json:"def_name"`
	MinBytes    int64   `json:"min_bytes"`
	AvgBytes    float64 `json:"avg_bytes"`
	MaxBytes    int64   `json:"max_bytes"`
	P10         int64   `json:"p10"`
	P25         int64   `json:"p25"`
	P50         int64   `json:"p50"`
	P75         int64   `json:"p75"`
	P90         int64   `json:"p90"`
	P99         int64   `json:"p99"`
	SampleCount int     `json:"sample_count"`
}

// ---------------------------------------------------------------------------
// Extracted handler replies and hand-declared components
// ---------------------------------------------------------------------------

// HealthWire is the unauthenticated health body (health.go's publicBody). ok is
// always present; the rest appear only when there is something to say.
type HealthWire struct {
	OK       bool     `json:"ok"`
	Degraded bool     `json:"degraded,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Reasons  []string `json:"reasons,omitempty"`
}

// AdminHealthWire is GET /api/admin/health for an operator credential: the facts the public bodies leave out.
type AdminHealthWire struct {
	Live                   bool                    `json:"live"`
	Ready                  bool                    `json:"ready"`
	NotReady               []string                `json:"not_ready"`
	Degraded               []string                `json:"degraded"`
	StaleLoops             []string                `json:"stale_loops"`
	LoopsBlockedOnDatabase bool                    `json:"loops_blocked_on_database"`
	Plugins                map[string]string       `json:"plugins"`
	MemoryPressure         float64                 `json:"memory_pressure"`
	Draining               bool                    `json:"draining"`
	Database               AdminHealthDatabaseWire `json:"database"`
	Schema                 AdminHealthSchemaWire   `json:"schema"`
}

// AdminHealthTenantWire is GET /api/admin/health for a caller that is not an operator (cleat#5297): the facts
// /livez and /readyz already publish, and none of AdminHealthWire's detail. It is a separate type rather than
// AdminHealthWire with fields zeroed, because a zero database.reachable of false would be a lie.
type AdminHealthTenantWire struct {
	Live     bool     `json:"live"`
	Ready    bool     `json:"ready"`
	NotReady []string `json:"not_ready"`
	Degraded []string `json:"degraded"`
	Draining bool     `json:"draining"`
}

// AdminHealthDatabaseWire is the database arm of AdminHealthWire.
type AdminHealthDatabaseWire struct {
	Known               bool   `json:"known"`
	Reachable           bool   `json:"reachable"`
	ConsecutiveFailures int64  `json:"consecutive_failures"`
	LastError           string `json:"last_error"`
	LastProbeMs         int64  `json:"last_probe_ms"`
	LastSuccess         string `json:"last_success,omitempty"`
	UnreachableSince    string `json:"unreachable_since,omitempty"`
}

// AdminHealthSchemaWire is the schema arm of AdminHealthWire.
type AdminHealthSchemaWire struct {
	Behind    bool   `json:"behind"`
	LastError string `json:"last_error,omitempty"`
	// LatestShipped, LatestApplied and Pending are present if and only if
	// behind is true, and then ALWAYS -- a zero count and a nil pending list
	// included (`pending` is then null). They are pointers so that omitempty
	// means "not behind" and not "zero": with plain int/[]string fields a
	// schema-behind worker that had applied nothing lost the keys (cleat#4996).
	// The document types them nullable because they are pointers; the handler
	// never sends null for the two counts.
	LatestShipped *int      `json:"latest_shipped,omitempty"`
	LatestApplied *int      `json:"latest_applied,omitempty"`
	Pending       *[]string `json:"pending,omitempty"`
}

// KeyListWire carries the tenant keys and marks a complete live-only listing.
type KeyListWire struct {
	Keys     []tenantKeyJSON `json:"keys"`
	LiveOnly bool            `json:"live_only,omitempty"`
}

// MintKeyReplyWire is {"key": {...}} (api_keys.go). tenantKeyJSON is the ITEM
// component; this is the wrapper.
type MintKeyReplyWire struct {
	Key tenantKeyJSON `json:"key"`
}

// RevokeKeyReplyWire is the DELETE /api/keys/{key_id} reply.
type RevokeKeyReplyWire struct {
	KeyID          string `json:"key_id"`
	Revoked        bool   `json:"revoked"`
	AlreadyRevoked bool   `json:"already_revoked"`
}

// TenantPolicyWire is the GET/PUT /api/tenant/policy body. The nullable fields
// are nullable because the handler emits an explicit null for "cleared", which
// is a different statement from an absent key.
type TenantPolicyWire struct {
	Revision                   *string                  `json:"revision"`
	InEffect                   bool                     `json:"in_effect"`
	EffectNotice               string                   `json:"effect_notice"`
	AuditReadLogging           *engine.ReadLoggingLevel `json:"audit_read_logging"`
	RetentionEventsDays        *int                     `json:"retention_events_days"`
	RetentionEventsForever     *bool                    `json:"retention_events_forever"`
	RetentionCompletedDays     *int                     `json:"retention_completed_days"`
	RetentionCompletedForever  *bool                    `json:"retention_completed_forever"`
	RetentionDeadLetterDays    *int                     `json:"retention_dead_letter_days"`
	RetentionDeadLetterForever *bool                    `json:"retention_dead_letter_forever"`
	Bounds                     TenantPolicyBoundsWire   `json:"bounds"`
}

// TenantPolicyBoundsWire is the bounds arm of TenantPolicyWire.
type TenantPolicyBoundsWire struct {
	AuditReadFloor                 engine.ReadLoggingLevel `json:"audit_read_floor"`
	RetentionEventsFloorDays       *int                    `json:"retention_events_floor_days"`
	RetentionEventsCeilingDays     *int                    `json:"retention_events_ceiling_days"`
	RetentionCompletedFloorDays    *int                    `json:"retention_completed_floor_days"`
	RetentionCompletedCeilingDays  *int                    `json:"retention_completed_ceiling_days"`
	RetentionDeadLetterFloorDays   *int                    `json:"retention_dead_letter_floor_days"`
	RetentionDeadLetterCeilingDays *int                    `json:"retention_dead_letter_ceiling_days"`
}

// DrainStatusWire is both drain replies. complete is optional because only the
// status read sets it (draining with nothing in flight); the start reply never
// does.
type DrainStatusWire struct {
	Draining bool `json:"draining"`
	InFlight int  `json:"in_flight"`
	Complete bool `json:"complete,omitempty"`
}

// WorkflowDefSummaryWire is one row of GET /api/definitions (server.go's
// defResponse). Memory is a POINTER to the wire type so the emitter publishes a
// nullable $ref rather than inlining the storage struct.
type WorkflowDefSummaryWire struct {
	Name            string                   `json:"name"`
	Version         int                      `json:"version"`
	ABIVersion      int                      `json:"abi_version"`
	MinVersion      int                      `json:"min_version"`
	CreatedAt       time.Time                `json:"created_at"`
	Deprecated      bool                     `json:"deprecated"`
	ActiveInstances int                      `json:"active_instances"`
	Memory          *WorkflowMemoryStatsWire `json:"memory,omitempty"`
}

// ResolveStepReplyWire is the admin resolve-step reply.
type ResolveStepReplyWire struct {
	Status     string `json:"status"`
	Step       int    `json:"step"`
	ResolvedBy string `json:"resolved_by"`
}

// ConfirmTenantReplyWire is the tenant confirm tail.
type ConfirmTenantReplyWire struct {
	TenantID         string `json:"tenant_id"`
	KeyID            string `json:"key_id"`
	Confirmed        int64  `json:"confirmed"`
	AlreadyConfirmed bool   `json:"already_confirmed"`
}

// SuspendTenantReplyWire is the tenant suspend/resume tail.
type SuspendTenantReplyWire struct {
	TenantID  string `json:"tenant_id"`
	Suspended bool   `json:"suspended"`
}

// DrainedTenantReplyWire is the 200 body of suspend-drained and resume-drained: the tenant's suspension as
// it is after the write, with the tenant's fence and incarnation, which is what a caller carries into its next
// guarded request. `guarded` is always true; a reply without it came from a worker that has no such route.
type DrainedTenantReplyWire struct {
	TenantID    string `json:"tenant_id"`
	Suspended   bool   `json:"suspended"`
	Fence       int64  `json:"fence"`
	Incarnation int64  `json:"incarnation"`
	Guarded     bool   `json:"guarded"`
}

// GuardedDropTenantReplyWire is the 200 body of drop-drained: DropTenantReplyWire, plus `guarded`.
type GuardedDropTenantReplyWire struct {
	DropTenantReplyWire
	Guarded bool `json:"guarded"`
}

// DrainedErrorWire is the error body of the three drained routes: {"error"} as every error body, `detail`
// where the refusal has a machine-readable name, `unsettled` for unsettled_runs, and `guarded`, always true.
// An audit refusal of drop-drained carries drop-checked's own keys as well (`reason`, `observed`, ...).
type DrainedErrorWire struct {
	Error     string `json:"error"`
	Detail    string `json:"detail,omitempty"`
	Unsettled *int64 `json:"unsettled,omitempty"`
	Guarded   bool   `json:"guarded"`
}

// RecoveryKeyReplyWire is the tenant recovery-key tail. The secret appears here
// and nowhere else.
type RecoveryKeyReplyWire struct {
	TenantID        string `json:"tenant_id"`
	KeyID           string `json:"key_id"`
	Secret          string `json:"secret"`
	Provisional     bool   `json:"provisional"`
	ExpiresAt       string `json:"expires_at"`
	ValidForSeconds int    `json:"valid_for_seconds"`
	Next            string `json:"next"`
}

// AuditChainWire is one audit chain head: a position and a hash.
type AuditChainWire struct {
	Seq  int64  `json:"seq"`
	Hash string `json:"hash"`
}

// DropAuditChainWire describes the compared head and row count for one audit stream.
type DropAuditChainWire struct {
	Schema string `json:"schema"`
	Stream string `json:"stream"`
	Seq    int64  `json:"seq"`
	Hash   string `json:"hash"`
	Events int64  `json:"events"`
}

// DropTenantReplyWire is the tenant drop tail. Both chain objects are nullable
// and independent: a tenant can have a head in one stream and not the other.
type DropTenantReplyWire struct {
	Incarnation        *int64               `json:"incarnation,omitempty"`
	AuditChains        []DropAuditChainWire `json:"audit_chains,omitempty"`
	AuditExpectation   string               `json:"audit_expectation,omitempty"`
	AuditUnchainedLoss int64                `json:"audit_unchained_loss,omitempty"`
	TenantID           string               `json:"tenant_id"`
	Dropped            bool                 `json:"dropped"`
	AlreadyDropped     bool                 `json:"already_dropped"`
	DroppedAt          string               `json:"dropped_at"`
	DroppedBy          string               `json:"dropped_by"`
	AuditChain         *AuditChainWire      `json:"audit_chain"`
	AuditDomainChain   *AuditChainWire      `json:"audit_domain_chain"`
}

// TombstoneWire is everything a tombstone row holds (api_admin_tombstone.go).
// created_by is null when the tombstone recorded none.
type TombstoneWire struct {
	TenantID         string          `json:"tenant_id"`
	Name             string          `json:"name"`
	OrgID            string          `json:"org_id"`
	CreatedBy        *string         `json:"created_by"`
	DroppedBy        string          `json:"dropped_by"`
	DroppedAt        string          `json:"dropped_at"`
	AuditChain       *AuditChainWire `json:"audit_chain"`
	AuditDomainChain *AuditChainWire `json:"audit_domain_chain"`
}

// TombstoneDeleteReplyWire is the tenant tombstone-delete tail.
type TombstoneDeleteReplyWire struct {
	TenantID         string        `json:"tenant_id"`
	TombstoneDeleted bool          `json:"tombstone_deleted"`
	Tombstone        TombstoneWire `json:"tombstone"`
}

// LibraryInstallsReplyWire is {"installs": [...]}.
type LibraryInstallsReplyWire struct {
	Installs []InstalledLibraryWire `json:"installs"`
}

// LibraryBundlesReplyWire is {"bundles": [...]}.
type LibraryBundlesReplyWire struct {
	Bundles []LibraryBundleSummaryWire `json:"bundles"`
}

// ScheduleCreateReplyWire is the POST /api/schedules reply. It stays
// withReplayFlag(map[string]any{"status": "created"}, ...) at the handler, per
// the foundation's ruling, so this component is HAND-DECLARED: the handler is
// not compiled against it and its red is the response-shape probe in
// wire_core_test.go. Every branch serves exactly these two keys.
type ScheduleCreateReplyWire struct {
	Status           string `json:"status"`
	IdempotentReplay bool   `json:"idempotent_replay"`
}

// CreateDefinitionReplyWire is the 201 body of POST /api/definitions. It is
// hand-declared: the reply site is outside this child's server.go regions, so
// the handler is not compiled against it.
type CreateDefinitionReplyWire struct {
	SortableStateKeys sortableStateKeyList     `json:"sortable_state_keys"`
	Name              string                   `json:"name"`
	Version           int                      `json:"version"`
	PluginDeps        map[string]string        `json:"plugin_deps"`
	Created           bool                     `json:"created"`
	CapabilityCheck   *UnmeasuredCapabilitySet `json:"capability_check,omitempty"`
}

// UnchangedReplyWire is the 200 body of a redeploy whose source digest matches.
// Hand-declared for the same reason as CreateDefinitionReplyWire.
type UnchangedReplyWire struct {
	SortableStateKeys sortableStateKeyList     `json:"sortable_state_keys"`
	Status            string                   `json:"status"`
	Name              string                   `json:"name"`
	Version           int                      `json:"version"`
	SourceDigest      string                   `json:"source_digest,omitempty"`
	CapabilityCheck   *UnmeasuredCapabilitySet `json:"capability_check,omitempty"`
}

// MetricsText is the Prometheus-format body. A named string type on purpose:
// registering a bare string would make every string field in every component a
// $ref to this one.
type MetricsText string

// OpenAPIDocumentWire is the JSON document body. A named empty struct on purpose:
// a bare struct{} would capture every empty struct.
type OpenAPIDocumentWire struct{}

// ---------------------------------------------------------------------------
// Request mirrors (rule (b): cleat:"required" only where the endpoint enforces)
// ---------------------------------------------------------------------------

// ScheduleCreateRequest is the POST /api/schedules body.
type ScheduleCreateRequest struct {
	Name          string          `json:"name" cleat:"required"`
	Cron          string          `json:"cron" cleat:"required"`
	DefName       string          `json:"def_name" cleat:"required"`
	EntryPoint    string          `json:"entry_point"`
	Input         json.RawMessage `json:"input"`
	Timezone      string          `json:"timezone"`
	MisfirePolicy string          `json:"misfire_policy"`
	CatchUpLimit  int             `json:"catch_up_limit"`
	OverlapPolicy string          `json:"overlap_policy"`
}

// RetentionSweepRequest is the POST /api/admin/retention/sweep body. Neither
// field is required: an absent or empty body means "use the configured windows".
type RetentionSweepRequest struct {
	OlderThan string `json:"older_than"`
	// DryRun reports what the sweep would remove and removes nothing (cleat#1457).
	DryRun bool `json:"dry_run"`
}

// ConfirmTenantRequest is the tenant confirm body.
type ConfirmTenantRequest struct {
	KeyID string `json:"key_id" cleat:"required"`
}

// LibraryInstallRequest is the install body. It is deliberately NOT named
// InstallLibraryRequest: engine.InstallLibraryRequest already exists and is a
// different thing (the store input, not the JSON body).
type LibraryInstallRequest struct {
	BundleVersion string `json:"bundle_version" cleat:"required"`
}

// ForceCompleteRequest is the admin force-complete body.
type ForceCompleteRequest struct {
	Generation int64  `json:"generation"`
	Result     string `json:"result"`
}

// ForceFailRequest is the admin force-fail body.
type ForceFailRequest struct {
	Generation int64  `json:"generation"`
	ErrorMsg   string `json:"error_message"`
	ErrorCode  string `json:"error_code"`
}

// ReReplayRequest is the admin re-replay body.
type ReReplayRequest struct {
	Generation int64 `json:"generation"`
}

// ResetRunRequest is the admin reset body (cleat#1985). Step is the event step that runs again; it has no default, so it is a pointer and a missing one is a 400.
type ResetRunRequest struct {
	Generation int64 `json:"generation"`
	Step       *int  `json:"step" cleat:"required"`
}

// ResetStepRefWire names the event the new run executes first.
type ResetStepRefWire struct {
	Step      int    `json:"step"`
	EventType string `json:"event_type"`
	Service   string `json:"service,omitempty"`
	Op        string `json:"op,omitempty"`
}

// ResetDroppedWire counts what the reset did not carry to the new run.
type ResetDroppedWire struct {
	Signals            int `json:"signals"`
	PendingSignalsLeft int `json:"pending_signals_left"`
	Promises           int `json:"promises"`
	Children           int `json:"children"`
}

// ResetRunReplyWire is the admin reset reply.
type ResetRunReplyWire struct {
	Status               string            `json:"status"`
	NewRunID             string            `json:"new_run_id"`
	OldRunID             string            `json:"old_run_id"`
	OldStatus            string            `json:"old_status"`
	OldClosed            bool              `json:"old_closed"`
	Step                 int               `json:"step"`
	ReexecutesFrom       *ResetStepRefWire `json:"reexecutes_from,omitempty"`
	CancelRequestDropped bool              `json:"cancel_request_dropped"`
	Dropped              ResetDroppedWire  `json:"dropped"`
}

// ResolveStepRequest is the admin resolve-step body. The step itself is a path
// parameter, not part of the body.
type ResolveStepRequest struct {
	Response string `json:"response"`
}

func init() {
	// Mirrors: the only components with a two-way tag-test row.
	registerMirror("ScheduleWire", ScheduleWire{}, engine.Schedule{})
	registerMirror("WorkflowDefWire", WorkflowDefWire{}, engine.WorkflowDef{})
	registerMirror("InstalledLibraryWire", InstalledLibraryWire{}, engine.InstalledLibrary{})
	registerMirror("InstalledLibraryMemberWire", InstalledLibraryMemberWire{}, engine.InstalledLibraryMember{})
	registerMirror("InstallLibraryResultWire", InstallLibraryResultWire{}, engine.InstallLibraryResult{})
	registerMirror("LibraryBundleSummaryWire", LibraryBundleSummaryWire{}, engine.LibraryBundleSummary{})
	registerMirror("LibraryMemberSummaryWire", LibraryMemberSummaryWire{}, engine.LibraryMemberSummary{})
	registerMirror("WorkflowMemoryStatsWire", WorkflowMemoryStatsWire{}, engine.WorkflowMemoryStats{})

	// The versions API's declared types are NOT mirrors: engine/version_handler.go
	// encodes these very types (through engine's aliases), so there is no second
	// copy for a mirror row to compare (cleat#5005). The component names are
	// unchanged because $refs and tests key on them.
	registerComponent("VersionMetricsSummaryWire", versionwire.MetricsSummary{})
	registerComponent("VersionMetricsWire", versionwire.Metrics{})
	registerComponent("StaleVersionAlertWire", versionwire.StaleAlert{})
	registerComponent("GCResultWire", versionwire.GCResult{})

	// Extracted handler replies and hand-declared components.
	registerComponent("HealthWire", HealthWire{})
	registerComponent("AdminHealthWire", AdminHealthWire{})
	registerComponent("AdminHealthTenantWire", AdminHealthTenantWire{})
	registerComponent("AdminHealthDatabaseWire", AdminHealthDatabaseWire{})
	registerComponent("AdminHealthSchemaWire", AdminHealthSchemaWire{})
	registerComponent("KeyListWire", KeyListWire{})
	registerComponent("MintKeyReplyWire", MintKeyReplyWire{})
	registerComponent("RevokeKeyReplyWire", RevokeKeyReplyWire{})
	registerComponent("TenantKeyWire", tenantKeyJSON{})
	registerComponent("OnBehalfGrantWire", onBehalfJSON{})
	registerComponent("TenantPolicyWire", TenantPolicyWire{})
	registerComponent("TenantPolicyBoundsWire", TenantPolicyBoundsWire{})
	registerComponent("DrainStatusWire", DrainStatusWire{})
	registerComponent("WorkflowDefSummaryWire", WorkflowDefSummaryWire{})
	registerComponent("ResolveStepReplyWire", ResolveStepReplyWire{})
	registerComponent("ResetStepRefWire", ResetStepRefWire{})
	registerComponent("ResetDroppedWire", ResetDroppedWire{})
	registerComponent("ResetRunReplyWire", ResetRunReplyWire{})
	registerComponent("ConfirmTenantReplyWire", ConfirmTenantReplyWire{})
	registerComponent("SuspendTenantReplyWire", SuspendTenantReplyWire{})
	registerComponent("RecoveryKeyReplyWire", RecoveryKeyReplyWire{})
	registerComponent("DrainedTenantReplyWire", DrainedTenantReplyWire{})
	registerComponent("GuardedDropTenantReplyWire", GuardedDropTenantReplyWire{})
	registerComponent("DrainedErrorWire", DrainedErrorWire{})
	registerComponent("AuditChainWire", AuditChainWire{})
	registerComponent("DropTenantReplyWire", DropTenantReplyWire{})
	registerComponent("TombstoneWire", TombstoneWire{})
	registerComponent("TombstoneDeleteReplyWire", TombstoneDeleteReplyWire{})
	registerComponent("LibraryInstallsReplyWire", LibraryInstallsReplyWire{})
	registerComponent("LibraryBundlesReplyWire", LibraryBundlesReplyWire{})
	registerComponent("ScheduleCreateReplyWire", ScheduleCreateReplyWire{})
	registerComponent("CreateDefinitionReplyWire", CreateDefinitionReplyWire{})
	registerComponent("UnchangedReplyWire", UnchangedReplyWire{})
	registerComponent("CapabilityCheckWire", UnmeasuredCapabilitySet{})
	registerComponent("MetricsText", MetricsText(""))
	registerComponent("OpenAPIDocumentWire", OpenAPIDocumentWire{})

	// Components over types that are ALREADY the declared wire shape: the
	// handler serialises the type whole, so there is nothing to mirror and no
	// tag drift is possible.
	registerComponent("ServedAdvertisement", contract.ServedAdvertisement{})
	registerComponent("DropPlan", tenantdrop.Plan{})
	registerComponent("DropPlanRowCount", tenantdrop.RowCount{})
	registerComponent("DropPlanRetainedTable", tenantdrop.RetainedTable{})
	registerComponent("RetentionSweepResult", retentionSweepResult{})
	registerComponent("ProvisionTenantReply", provisionTenantResponse{})

	// Request mirrors.
	registerRequest("CreateDefRequest", createDefRequest{})
	registerRequest("ScheduleCreateRequest", ScheduleCreateRequest{})
	registerRequest("RetentionSweepRequest", RetentionSweepRequest{})
	registerRequest("ConfirmTenantRequest", ConfirmTenantRequest{})
	registerRequest("TenantPolicyWriteRequest", tenantPolicyWriteRequest{})
	registerRequest("RecoveryKeyRequest", recoveryKeyRequest{})
	registerRequest("DrainedRequest", drainedRequestBody{})
	registerRequest("ResumeDrainedRequest", resumeDrainedRequestBody{})
	registerRequest("SetScheduleEnabledGuardedRequest", setEnabledGuardedRequest{})
	registerRequest("LibraryInstallRequest", LibraryInstallRequest{})
	registerRequest("MintKeyRequest", mintKeyRequest{})
	registerRequest("ProvisionTenantRequest", provisionTenantRequest{})
	registerRequest("ForceCompleteRequest", ForceCompleteRequest{})
	registerRequest("ForceFailRequest", ForceFailRequest{})
	registerRequest("ReReplayRequest", ReReplayRequest{})
	registerRequest("ResolveStepRequest", ResolveStepRequest{})
	registerRequest("ResetRunRequest", ResetRunRequest{})

	// The 15 operations built by the two route constructors carry no slot
	// parameter, so their fills happen here rather than in a literal.
	applyConstructedCoreSlots()
}

// ---------------------------------------------------------------------------
// Slot helpers
// ---------------------------------------------------------------------------

// optionalJSONRequestBody is the whole requestBody object for an operation that
// tolerates an absent or empty body. Two operations in this child are in that
// class: POST /api/keys (an empty body is a mint with nothing set) and POST
// /api/admin/retention/sweep ("use the configured windows").
func optionalJSONRequestBody(component string) map[string]any {
	return map[string]any{
		"required": false,
		"content": map[string]any{
			"application/json": map[string]any{"schema": refSchema(component)},
		},
	}
}

// anyOfBody is a 2XX response whose body is one of several declared components:
// POST /api/definitions answers 201 created or 200 unchanged.
func anyOfBody(description string, components ...string) map[string]any {
	refs := make([]any, 0, len(components))
	for _, name := range components {
		refs = append(refs, refSchema(name))
	}
	return jsonBodyResponse(description, map[string]any{"anyOf": refs}, nil)
}

// refBodyResponse is a 2XX response whose body is a component under a media type
// other than application/json. Two call sites: /metrics (text/plain) and
// /api/openapi.json (application/json, whose component is an opaque object).
func refBodyResponse(description, component, mediaType string) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			mediaType: map[string]any{"schema": refSchema(component)},
		},
	}
}

// textBodyResponse is a non-2XX body that is a plain string, not a component:
// /metrics answers 503 with "metrics not available" when no registry is wired.
func textBodyResponse(description string) map[string]any {
	return map[string]any{
		"description": description,
		"content": map[string]any{
			"text/plain": map[string]any{"schema": map[string]any{"type": "string"}},
		},
	}
}

// noStoreHeader is the response header set on the 2XX responses that must not be
// cached for a reason OTHER than carrying a secret: the key listing (which its
// own test asserts carries no secret) and the tenant policy (revision, windows
// and bounds). The description states only what is true of all of them.
func noStoreHeader() map[string]any {
	return map[string]any{
		"Cache-Control": headerObject("This response is never cached.", "string", true),
	}
}

// noStoreSecretHeader is the same header on the responses that DO carry a key
// secret: the mint, the provisioning reply and the recovery key. Those three are
// the only 2XX bodies in this child that can contain one.
func noStoreSecretHeader() map[string]any {
	return map[string]any{
		"Cache-Control": headerObject("This response may carry a key secret and is never cached.", "string", true),
	}
}

// statusOnlyResponse is the shared {status} reply C1 declares.
func statusOnlyResponse(description string) map[string]any {
	return jsonBodyResponse(description, refSchema("StatusReplyWire"), nil)
}

// applyConstructedCoreSlots fills the responses/requestBody of the operations
// adminInstanceOperations and tenantTailOperation build. They are keyed by
// (method, template) exactly like the literal fills, so the slot-coverage table
// can cover all 48 operations uniformly.
func applyConstructedCoreSlots() {
	fill := func(route *apiRoute, method, template string, responses map[string]any, requestBody map[string]any) {
		for _, op := range route.ops {
			if op.method != method || op.template != template {
				continue
			}
			op.responses = responses
			// op.requestBody is `any`: assigning a nil MAP boxes a non-nil
			// interface holding a nil map, which operationObject would then emit
			// as an empty requestBody. Say nil, not a typed nil.
			if requestBody == nil {
				op.requestBody = nil
			} else {
				op.requestBody = requestBody
			}
			return
		}
		panic("openapi: no constructed operation " + method + " " + template)
	}

	// The four operation shapes, applied to both families.
	for _, family := range []*apiRoute{adminInstancesRoute, adminTenantsSubtreeRoute} {
		for _, op := range family.ops {
			switch {
			case strings.HasSuffix(op.template, "/force-complete"):
				op.responses = map[string]any{"2XX": statusOnlyResponse("The run was force-completed.")}
				op.requestBody = jsonRequestBody("ForceCompleteRequest", true)
			case strings.HasSuffix(op.template, "/force-fail"):
				op.responses = map[string]any{"2XX": statusOnlyResponse("The run was force-failed.")}
				op.requestBody = jsonRequestBody("ForceFailRequest", true)
			case strings.HasSuffix(op.template, "/re-replay"):
				op.responses = map[string]any{"2XX": statusOnlyResponse("The run was queued for replay.")}
				op.requestBody = jsonRequestBody("ReReplayRequest", true)
			case strings.HasSuffix(op.template, "/reset"):
				op.responses = map[string]any{
					"2XX": jsonBodyResponse("A new run was started from the first N events and the old run was closed if it was open.",
						refSchema("ResetRunReplyWire"), nil),
				}
				op.requestBody = jsonRequestBody("ResetRunRequest", true)
			case strings.HasSuffix(op.template, "/resolve"):
				op.responses = map[string]any{
					"2XX": jsonBodyResponse("The outcome was recorded for the step.",
						refSchema("ResolveStepReplyWire"), nil),
				}
				op.requestBody = jsonRequestBody("ResolveStepRequest", true)
			}
		}
	}

	for _, op := range adminTenantsSubtreeRoute.ops {
		if op.template == adminQuotaTemplate {
			fillQuotaWireSlots(op)
		}
	}

	// Tenant lifecycle operations.
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/confirm", map[string]any{
		"2XX": jsonBodyResponse("The provisional key was made permanent.",
			refSchema("ConfirmTenantReplyWire"), nil),
	}, jsonRequestBody("ConfirmTenantRequest", true))
	fill(adminTenantsSubtreeRoute, "GET", "/api/admin/tenants/{tenant}/drop-plan", map[string]any{
		"2XX": jsonBodyResponse("What dropping the tenant would remove, and whether it may be dropped now.",
			refSchema("DropPlan"), nil),
	}, nil)
	checkedDropError := func(description string, reason map[string]any) map[string]any {
		return jsonBodyResponse(description, map[string]any{
			"type":       "object",
			"required":   []string{"error", "reason"},
			"properties": map[string]any{"error": map[string]any{"type": "string"}, "reason": reason},
		}, nil)
	}
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/drop-checked", map[string]any{
		"2XX": jsonBodyResponse("The tenant was dropped, or its matching tombstone was found.", refSchema("DropTenantReplyWire"), nil),
		"404": checkedDropError("The tenant or tombstone is absent or unavailable to the caller.",
			map[string]any{"const": "tenant_not_found"}),
		"409": checkedDropError("The tenant or audit preconditions changed, or unchained loss requires acceptance.",
			map[string]any{"enum": []string{"incarnation_moved", "audit_moved", "audit_unchained", "not_suspended", "unsettled_runs"}}),
	}, nil)
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/suspend", map[string]any{
		"2XX": jsonBodyResponse("The tenant is suspended.", refSchema("SuspendTenantReplyWire"), nil),
	}, nil)
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/resume", map[string]any{
		"2XX": jsonBodyResponse("The tenant is resumed.", refSchema("SuspendTenantReplyWire"), nil),
	}, nil)
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/suspend-drained", map[string]any{
		"2XX": jsonBodyResponse("The tenant is suspended and has no unsettled run.", refSchema("DrainedTenantReplyWire"), nil),
		"400": jsonBodyResponse("Invalid tenant id or request body (unknown field, bad not_after, absent incarnation).", refSchema("DrainedErrorWire"), nil),
		"404": jsonBodyResponse("The tenant is absent or unavailable to the caller.", refSchema("DrainedErrorWire"), nil),
		"409": jsonBodyResponse("The request no longer describes the tenant, or it has unsettled runs; `detail` names which.",
			refSchema("DrainedErrorWire"), nil),
	}, jsonRequestBody("DrainedRequest", true))
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/drop-drained", map[string]any{
		"2XX": jsonBodyResponse("The tenant was dropped, or the matching tombstone of this request's own fence was found.",
			refSchema("GuardedDropTenantReplyWire"), nil),
		"400": jsonBodyResponse("Invalid tenant id, header or request body (unknown field, bad not_after, absent incarnation, no audit disposition).", refSchema("DrainedErrorWire"), nil),
		"404": checkedDropError("The tenant or tombstone is absent or unavailable to the caller.",
			map[string]any{"const": "tenant_not_found"}),
		"409": jsonBodyResponse("The request no longer describes the tenant, or it is not drained; `detail` names which.",
			refSchema("DrainedErrorWire"), nil),
	}, jsonRequestBody("DrainedRequest", true))
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/resume-drained", map[string]any{
		"2XX": jsonBodyResponse("The tenant is resumed; `fence` is its new fence.", refSchema("DrainedTenantReplyWire"), nil),
		"400": jsonBodyResponse("Invalid tenant id or request body (unknown field, absent incarnation).", refSchema("DrainedErrorWire"), nil),
		"404": jsonBodyResponse("The tenant is absent.", refSchema("DrainedErrorWire"), nil),
		"409": jsonBodyResponse("The tenant is not the incarnation the request names (`incarnation_moved`).",
			refSchema("DrainedErrorWire"), nil),
	}, jsonRequestBody("ResumeDrainedRequest", true))
	fill(adminTenantsSubtreeRoute, "POST", "/api/admin/tenants/{tenant}/recovery-key", map[string]any{
		"2XX": jsonBodyResponse("A recovery key, its lifetime, and what to do next.",
			refSchema("RecoveryKeyReplyWire"), noStoreSecretHeader()),
		"409": jsonBodyResponse("The tenant has a live key, is suspended, or is not the incarnation the request names (`detail: incarnation_moved`, nothing minted).",
			map[string]any{"type": "object", "properties": map[string]any{
				"error": map[string]any{"type": "string"}, "reason": map[string]any{"type": "string"}, "detail": map[string]any{"type": "string"}, "live_keys": map[string]any{"type": "integer"}}}, nil),
	}, jsonRequestBody("RecoveryKeyRequest", true))
	fill(adminTenantsSubtreeRoute, "DELETE", "/api/admin/tenants/{tenant}/tombstone", map[string]any{
		"2XX": jsonBodyResponse("The tombstone was deleted, and here is what it held.",
			refSchema("TombstoneDeleteReplyWire"), nil),
	}, nil)
	fill(adminTenantsSubtreeRoute, "DELETE", "/api/admin/tenants/{tenant}", map[string]any{
		"2XX": jsonBodyResponse("The tenant was dropped, and here is where its audit chains ended.",
			refSchema("DropTenantReplyWire"), nil),
	}, nil)
}

func fillQuotaWireSlots(op *apiOperation) {
	schema := map[string]any{
		"type":                 "object",
		"required":             []string{"limit_count", "window_seconds", "enforce"},
		"additionalProperties": false,
		"properties": map[string]any{
			"limit_count":    map[string]any{"type": "integer", "format": "int64", "minimum": 1, "maximum": int64(1<<63 - 1)},
			"window_seconds": map[string]any{"type": "integer", "format": "int32", "minimum": 1, "maximum": 1<<31 - 1},
			"enforce":        map[string]any{"type": "boolean"},
		},
	}
	op.responses = map[string]any{
		"2XX": jsonBodyResponse("The current quota.", schema, map[string]any{
			"ETag":          map[string]any{"description": "Opaque strong revision tag.", "schema": map[string]any{"type": "string"}},
			"Cache-Control": map[string]any{"schema": map[string]any{"type": "string", "const": "no-store"}},
		}),
		"400": jsonBodyResponse("Invalid UUID or request body.", refSchema("Error"), nil),
		"403": jsonBodyResponse("Operator scope or credential refused.", refSchema("Error"), nil),
		"404": jsonBodyResponse("Tenant or quota not found.", refSchema("Error"), nil),
		"500": jsonBodyResponse("The quota store failed.", refSchema("Error"), nil),
		"501": jsonBodyResponse("The quota capability is unavailable.", refSchema("Error"), nil),
		"503": jsonBodyResponse("The quota store is temporarily unavailable.", refSchema("Error"), nil),
	}
	if op.method == "PUT" {
		op.parameters = []apiParameter{
			{name: "If-None-Match", in: "header", typ: "string"},
			{name: "If-Match", in: "header", typ: "string"},
		}
		op.requestBody = map[string]any{
			"required":    true,
			"description": "Supply If-None-Match: * to create or one strong If-Match tag to replace.",
			"content":     map[string]any{"application/json": map[string]any{"schema": schema}},
		}
		op.responses["412"] = jsonBodyResponse("The quota precondition failed.", refSchema("Error"), nil)
		op.responses["413"] = jsonBodyResponse("The body exceeds --max-body-size.", refSchema("Error"), nil)
		op.responses["428"] = jsonBodyResponse("A supported quota precondition is required.", refSchema("Error"), nil)
	}
}
