package main

// cleat#4877, child C3: the core/admin/infrastructure wire surface's guards.
//
// Everything here is tier 1: no database, no environment, no skip.
//
// The four questions this file answers, and the shape of each answer:
//
//   - does every operation this child owns carry the component it claims?
//     TestEveryCoreOperationCarriesItsComponent reads the SLOT, keyed by
//     (method, template), so a missing fill and a wrong $ref both red.
//   - do the request mirrors declare the requiredness the endpoints enforce?
//     TestTheCoreRequestMirrorsRequireExactlyWhatTheEndpointEnforces pins each
//     component's required list; TestTheRequestBodyRequirednessIsWhatTheEndpointEnforces
//     reads the per-OPERATION requestBody out of the rendered operation object.
//   - do the served bodies have the shape the components declare? The probes
//     drive the real handlers through the real router and compare BOTH ways:
//     every served key is a component property, and every required property is
//     served.
//   - do the components have the shape this file wrote down? The written-out
//     literals are independent of the emitter, so a tag rename reds here rather
//     than moving both sides of a decode together.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/migration"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// coreOpRow is one row of the operation table: the schema every 2XX must carry,
// whether the operation documents Cache-Control, and the request body it takes.
type coreOpRow struct {
	method, template string
	mediaType        string // "" means application/json
	schema           map[string]any
	noStore          bool
	request          string // request component name; "" means no requestBody
	requestRequired  bool
}

// coreOperations is the operations this child owns, keyed the way the route
// set keys them. It is the one list the slot and requestBody tests share, so the
// two cannot drift.
func coreOperations() []coreOpRow {
	ref := refSchema
	arr := refArray
	status := func() map[string]any { return ref("StatusReplyWire") }
	rows := []coreOpRow{
		{method: http.MethodGet, template: "/livez", schema: ref("HealthWire")},
		{method: http.MethodGet, template: "/readyz", schema: ref("HealthWire")},
		{method: http.MethodGet, template: "/healthz", schema: ref("HealthWire")},
		{method: http.MethodGet, template: "/metrics", mediaType: "text/plain", schema: ref("MetricsText")},
		{method: http.MethodGet, template: "/api/admin/health", schema: map[string]any{"anyOf": []any{ref("AdminHealthWire"), ref("AdminHealthTenantWire")}}},
		{method: http.MethodGet, template: "/api/admin/capabilities", schema: ref("ServedAdvertisement")},
		{method: http.MethodGet, template: "/api/admin/drain", schema: ref("DrainStatusWire")},
		{method: http.MethodPost, template: "/api/admin/drain", schema: ref("DrainStatusWire")},
		{
			method: http.MethodPost, template: "/api/admin/tenants", schema: ref("ProvisionTenantReply"), noStore: true,
			request: "ProvisionTenantRequest", requestRequired: true,
		},
		{
			method: http.MethodPost, template: "/api/admin/retention/sweep", schema: ref("RetentionSweepResult"),
			request: "RetentionSweepRequest", requestRequired: false,
		},
		{method: http.MethodGet, template: "/api/keys", schema: ref("KeyListWire"), noStore: true},
		{
			method: http.MethodPost, template: "/api/keys", schema: ref("MintKeyReplyWire"), noStore: true,
			request: "MintKeyRequest", requestRequired: false,
		},
		{method: http.MethodDelete, template: "/api/keys/{key_id}", schema: ref("RevokeKeyReplyWire")},
		{method: http.MethodGet, template: "/api/tenant/policy", schema: ref("TenantPolicyWire"), noStore: true},
		{
			method: http.MethodPut, template: "/api/tenant/policy", schema: ref("TenantPolicyWire"), noStore: true,
			request: "TenantPolicyWriteRequest", requestRequired: true,
		},
		{method: http.MethodGet, template: "/api/schedules", schema: arr("ScheduleWire")},
		{
			method: http.MethodPost, template: "/api/schedules", schema: ref("ScheduleCreateReplyWire"),
			request: "ScheduleCreateRequest", requestRequired: true,
		},
		{method: http.MethodPost, template: "/api/schedules/{name}/enable", schema: status()},
		{method: http.MethodPost, template: "/api/schedules/{name}/disable", schema: status()},
		{method: http.MethodPost, template: "/api/schedules/{name}/set-enabled-guarded", schema: ref("GuardedScheduleReplyWire"), request: "SetScheduleEnabledGuardedRequest", requestRequired: true},
		{method: http.MethodDelete, template: "/api/schedules/{name}", schema: status()},
		{method: http.MethodGet, template: "/api/definitions", schema: arr("WorkflowDefSummaryWire")},
		{
			method: http.MethodPost, template: "/api/definitions",
			schema:  map[string]any{"anyOf": []any{ref("CreateDefinitionReplyWire"), ref("UnchangedReplyWire")}},
			request: "CreateDefRequest", requestRequired: true,
		},
		{
			method: http.MethodPost, template: "/api/libraries/{library}/install", schema: ref("InstallLibraryResultWire"),
			request: "LibraryInstallRequest", requestRequired: true,
		},
		{method: http.MethodGet, template: "/api/library-installs", schema: ref("LibraryInstallsReplyWire")},
		{method: http.MethodGet, template: "/api/libraries", schema: ref("LibraryBundlesReplyWire")},
		{method: http.MethodGet, template: "/api/openapi.json", schema: ref("OpenAPIDocumentWire")},
		{method: http.MethodGet, template: "/api/versions", schema: ref("VersionMetricsSummaryWire")},
		{method: http.MethodGet, template: "/api/versions/stale", schema: arr("StaleVersionAlertWire")},
		{method: http.MethodPost, template: "/api/versions/gc", schema: ref("GCResultWire")},
		{method: http.MethodGet, template: "/api/versions/{name}", schema: arr("WorkflowDefWire")},
		{method: http.MethodGet, template: "/api/versions/by-name/{name}", schema: arr("WorkflowDefWire")},
		{method: http.MethodGet, template: "/api/versions/by-name/{name}/tags", schema: ref("WorkflowTagsWire")},
		{method: http.MethodPost, template: "/api/versions/{name}/{version}/deprecate", schema: status()},
		{method: http.MethodPost, template: "/api/versions/{name}/{version}/restore", schema: status()},
		{method: http.MethodPost, template: "/api/versions/{name}/{version}/purge", schema: status()},
	}
	for _, prefix := range []string{
		"/api/admin/instances",
		"/api/admin/tenants/{tenant}/instances",
	} {
		rows = append(rows,
			coreOpRow{method: http.MethodPost, template: prefix + "/{id}/force-complete", schema: status(), request: "ForceCompleteRequest", requestRequired: true},
			coreOpRow{method: http.MethodPost, template: prefix + "/{id}/force-fail", schema: status(), request: "ForceFailRequest", requestRequired: true},
			coreOpRow{method: http.MethodPost, template: prefix + "/{id}/re-replay", schema: status(), request: "ReReplayRequest", requestRequired: true},
			coreOpRow{method: http.MethodPost, template: prefix + "/{id}/reset", schema: ref("ResetRunReplyWire"), request: "ResetRunRequest", requestRequired: true},
			coreOpRow{method: http.MethodPost, template: prefix + "/{id}/steps/{step}/resolve", schema: ref("ResolveStepReplyWire"), request: "ResolveStepRequest", requestRequired: true},
		)
	}
	rows = append(rows,
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/confirm", schema: ref("ConfirmTenantReplyWire"), request: "ConfirmTenantRequest", requestRequired: true},
		coreOpRow{method: http.MethodGet, template: "/api/admin/tenants/{tenant}/drop-plan", schema: ref("DropPlan")},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/suspend", schema: ref("SuspendTenantReplyWire")},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/resume", schema: ref("SuspendTenantReplyWire")},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/suspend-drained", schema: ref("DrainedTenantReplyWire"), request: "DrainedRequest", requestRequired: true},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/drop-drained", schema: ref("GuardedDropTenantReplyWire"), request: "DrainedRequest", requestRequired: true},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/resume-drained", schema: ref("DrainedTenantReplyWire"), request: "ResumeDrainedRequest", requestRequired: true},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/recovery-key", schema: ref("RecoveryKeyReplyWire"), noStore: true, request: "RecoveryKeyRequest", requestRequired: true},
		coreOpRow{method: http.MethodDelete, template: "/api/admin/tenants/{tenant}/tombstone", schema: ref("TombstoneDeleteReplyWire")},
		coreOpRow{method: http.MethodDelete, template: "/api/admin/tenants/{tenant}", schema: ref("DropTenantReplyWire")},
		coreOpRow{method: http.MethodPost, template: "/api/admin/tenants/{tenant}/drop-checked", schema: ref("DropTenantReplyWire")},
	)
	return rows
}

// responseBody digs the response body schema out of one rendered operation's
// responses, for the media type given ("" means application/json). It is local
// to this file because C1's componentResponseSchema hard-requires
// application/json and the /metrics row is text/plain.
func responseBody(t *testing.T, op *apiOperation, code, mediaType string) map[string]any {
	t.Helper()
	if mediaType == "" {
		mediaType = "application/json"
	}
	slot, ok := op.responses[code].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no %s response slot", op.method, op.template, code)
	}
	content, ok := slot["content"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s %s response has no content", op.method, op.template, code)
	}
	media, ok := content[mediaType].(map[string]any)
	if !ok {
		t.Fatalf("%s %s %s response has no %s content", op.method, op.template, code, mediaType)
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s %s response has no schema", op.method, op.template, code)
	}
	return schema
}

// componentProperties returns a component's declared property names, sorted.
func componentProperties(component string) []string {
	schema := componentSchema(component)
	props, _ := schema["properties"].(map[string]any)
	out := make([]string, 0, len(props))
	for name := range props {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// componentRequired returns a component's declared required list.
func componentRequired(component string) []string {
	req, _ := componentSchema(component)["required"].([]string)
	if req == nil {
		return []string{}
	}
	return req
}

// checkServedShape asserts one decoded body against one component, BOTH ways:
// every served key is a declared property, and every required property is
// served. A component-side rename and a handler-side rename each red here.
func checkServedShape(t *testing.T, where, component string, body map[string]any) {
	t.Helper()
	props := componentProperties(component)
	if len(props) == 0 {
		t.Fatalf("%s: component %s has no properties, so this probe measured nothing", where, component)
	}
	declared := make(map[string]bool, len(props))
	for _, name := range props {
		declared[name] = true
	}
	served := make([]string, 0, len(body))
	for name := range body {
		served = append(served, name)
		if !declared[name] {
			t.Errorf("%s: the handler served %q, which %s does not declare", where, name, component)
		}
	}
	sort.Strings(served)
	for _, name := range componentRequired(component) {
		if _, ok := body[name]; !ok {
			t.Errorf("%s: %s declares %q required, but the handler did not serve it (served: %v)",
				where, component, name, served)
		}
	}
}

// ---------------------------------------------------------------------------
// 1. Every operation carries the component it claims
// ---------------------------------------------------------------------------

func TestEveryCoreOperationCarriesItsComponent(t *testing.T) {
	rows := coreOperations()
	if len(rows) == 0 {
		t.Fatal("the operation table is empty, so this guard checked nothing")
	}
	seen := map[string]bool{}
	for _, row := range rows {
		row := row
		key := row.method + " " + row.template
		if seen[key] {
			t.Errorf("%s appears twice in the operation table", key)
		}
		seen[key] = true

		t.Run(key, func(t *testing.T) {
			op := findStaticOp(t, row.method, row.template)
			got := responseBody(t, op, "2XX", row.mediaType)
			if !reflect.DeepEqual(got, row.schema) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(row.schema)
				t.Fatalf("2XX body schema is %s, want %s", gotJSON, wantJSON)
			}

			slot := op.responses["2XX"].(map[string]any)
			headers, _ := slot["headers"].(map[string]any)
			_, documented := headers["Cache-Control"]
			if documented != row.noStore {
				t.Errorf("Cache-Control documented = %v, want %v", documented, row.noStore)
			}
		})
	}
}

// TestTheHealthProbesDescribeTheUnhealthyBodyToo pins the 503 entries: a table
// that reads only 2XX bodies cannot red a 503 pointed at a wrong-but-valid
// $ref.
func TestTheHealthProbesDescribeTheUnhealthyBodyToo(t *testing.T) {
	for _, template := range []string{"/livez", "/readyz", "/healthz"} {
		op := findStaticOp(t, http.MethodGet, template)
		got := responseBody(t, op, "503", "")
		if want := refSchema("HealthWire"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s 503 body schema is %v, want %v", template, got, want)
		}
	}

	op := findStaticOp(t, http.MethodGet, "/metrics")
	slot, ok := op.responses["503"].(map[string]any)
	if !ok {
		t.Fatal("/metrics documents no 503, but the handler answers one when no registry is wired")
	}
	content, _ := slot["content"].(map[string]any)
	media, _ := content["text/plain"].(map[string]any)
	schema, _ := media["schema"].(map[string]any)
	if schema["type"] != "string" {
		t.Errorf("/metrics 503 body is %v; the handler writes plain text, not the shared JSON Error", schema)
	}
}

// ---------------------------------------------------------------------------
// 2. The request mirrors' required lists
// ---------------------------------------------------------------------------

func TestTheCoreRequestMirrorsRequireExactlyWhatTheEndpointEnforces(t *testing.T) {
	want := map[string][]string{
		// server.go's create-definition handler 400s an absent name and
		// wasm_bytes_base64 (handleCreateDefinition's two required checks).
		"CreateDefRequest": {"name", "wasm_bytes_base64"},
		// server.go's schedule-create handler: "name, cron, and def_name are required".
		"ScheduleCreateRequest": {"cron", "def_name", "name"},
		// api_admin_provision.go's confirm handler parses key_id.
		"ConfirmTenantRequest": {"key_id"},
		// api_tenant_policy.go's apply() refuses a missing revision.
		"TenantPolicyWriteRequest": {"revision"},
		// api_admin_recovery_key.go validates a non-empty reason.
		"RecoveryKeyRequest": {"reason"},
		// api_admin_suspend.go: suspend-drained and drop-drained 400 an absent not_after and a non-positive
		// incarnation; `fence` is optional because ABSENT is the 409 fence_required, not a 400.
		"DrainedRequest":       {"incarnation", "not_after"},
		"ResumeDrainedRequest": {"incarnation"},
		// server.go's decodeSetEnabledGuarded 400s an absent or null enabled and incarnation (a zero value would be a
		// different request: a disable, or an incarnation no tenant has).
		"SetScheduleEnabledGuardedRequest": {"enabled", "incarnation"},
		// engine.ValidateLibraryRef refuses an absent bundle_version.
		"LibraryInstallRequest": {"bundle_version"},
		// The tolerated bodies and the generation-only ones enforce nothing at
		// the JSON level: an empty object is a supported call.
		"RetentionSweepRequest":  {},
		"MintKeyRequest":         {},
		"ProvisionTenantRequest": {},
		"ForceCompleteRequest":   {},
		"ForceFailRequest":       {},
		"ReReplayRequest":        {},
		"ResolveStepRequest":     {},
		"ResetRunRequest":        {"step"},
	}

	if len(want) == 0 {
		t.Fatal("the required-list table is empty")
	}
	for component, expected := range want {
		got := componentRequired(component)
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s requires %v, want %v", component, got, expected)
		}
	}
}

// ---------------------------------------------------------------------------
// 3. requestBody.required per OPERATION
// ---------------------------------------------------------------------------

// TestTheRequestBodyRequirednessIsWhatTheEndpointEnforces reads each operation's
// requestBody out of the RENDERED operation object, so a missing slot reds as
// well as a wrong boolean. An absent or empty body is a 400 for a strict decode
// (required true); the two tolerated bodies (mint, retention sweep) are false.
func TestTheRequestBodyRequirednessIsWhatTheEndpointEnforces(t *testing.T) {
	bodyOps := 0
	for _, row := range coreOperations() {
		op := findStaticOp(t, row.method, row.template)
		rendered := operationObject(op, "probe")
		raw, present := rendered["requestBody"]

		if row.request == "" {
			if present {
				t.Errorf("%s %s documents a requestBody but takes no body", row.method, row.template)
			}
			continue
		}
		bodyOps++
		if !present {
			t.Errorf("%s %s has no requestBody; the handler decodes one", row.method, row.template)
			continue
		}
		body, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("%s %s requestBody is not an object", row.method, row.template)
		}
		if got := body["required"]; got != row.requestRequired {
			t.Errorf("%s %s requestBody.required = %v, want %v", row.method, row.template, got, row.requestRequired)
		}
		content, _ := body["content"].(map[string]any)
		media, _ := content["application/json"].(map[string]any)
		schema, _ := media["schema"].(map[string]any)
		if want := refSchema(row.request); !reflect.DeepEqual(schema, want) {
			t.Errorf("%s %s request body schema is %v, want %v", row.method, row.template, schema, want)
		}
	}

	// The arithmetic, stated once: twenty-one required (fifteen, the
	// suspend-drained, drop-drained and resume-drained routes, set-enabled-guarded, and the reset in each of its two families) and two tolerated.
	if bodyOps != 23 {
		t.Errorf("the operation table has %d body-taking operations, want 23", bodyOps)
	}
}

// ---------------------------------------------------------------------------
// 4. The components have the shape this file wrote down
// ---------------------------------------------------------------------------

// TestTheCoreComponentsHaveTheWrittenOutShape pins the extracted and
// hand-declared components' property sets and required lists against literals.
//
// The literals are the point: reading the shape back off the type would move
// with the code it checks, and decoding a served body into the same type the
// handler writes moves both sides together. This table is the component-side
// half; the probes below are the handler-side half.
func TestTheCoreComponentsHaveTheWrittenOutShape(t *testing.T) {
	properties := map[string][]string{
		"HealthWire":              {"degraded", "ok", "reason", "reasons"},
		"AdminHealthWire":         {"database", "degraded", "draining", "live", "loops_blocked_on_database", "memory_pressure", "not_ready", "plugins", "ready", "schema", "stale_loops"},
		"AdminHealthTenantWire":   {"degraded", "draining", "live", "not_ready", "ready"},
		"AdminHealthDatabaseWire": {"consecutive_failures", "known", "last_error", "last_probe_ms", "last_success", "reachable", "unreachable_since"},
		"AdminHealthSchemaWire":   {"behind", "last_error", "latest_applied", "latest_shipped", "pending"},
		"KeyListWire":             {"keys", "live_only"},
		"MintKeyReplyWire":        {"key"},
		"RevokeKeyReplyWire":      {"already_revoked", "key_id", "revoked"},
		"TenantKeyWire":           {"act_on_behalf", "created_at", "description", "disabled_at", "expires_at", "key_id", "provisional", "secret", "status"},
		"OnBehalfGrantWire":       {"audience", "issuer", "max_age_seconds"},
		"TenantPolicyWire": {
			"audit_read_logging", "bounds", "effect_notice", "in_effect", "revision",
			"retention_completed_days", "retention_completed_forever",
			"retention_dead_letter_days", "retention_dead_letter_forever",
			"retention_events_days", "retention_events_forever",
		},
		"TenantPolicyBoundsWire": {
			"audit_read_floor",
			"retention_completed_ceiling_days", "retention_completed_floor_days",
			"retention_dead_letter_ceiling_days", "retention_dead_letter_floor_days",
			"retention_events_ceiling_days", "retention_events_floor_days",
		},
		"DrainStatusWire":            {"complete", "draining", "in_flight"},
		"WorkflowDefSummaryWire":     {"abi_version", "active_instances", "created_at", "deprecated", "memory", "min_version", "name", "version"},
		"ResolveStepReplyWire":       {"resolved_by", "status", "step"},
		"ResetStepRefWire":           {"event_type", "op", "service", "step"},
		"ResetDroppedWire":           {"children", "pending_signals_left", "promises", "signals"},
		"ResetRunReplyWire":          {"cancel_request_dropped", "dropped", "new_run_id", "old_closed", "old_run_id", "old_status", "reexecutes_from", "status", "step"},
		"ConfirmTenantReplyWire":     {"already_confirmed", "confirmed", "key_id", "tenant_id"},
		"SuspendTenantReplyWire":     {"suspended", "tenant_id"},
		"RecoveryKeyReplyWire":       {"expires_at", "key_id", "next", "provisional", "secret", "tenant_id", "valid_for_seconds"},
		"DrainedTenantReplyWire":     {"fence", "guarded", "incarnation", "suspended", "tenant_id"},
		"DrainedErrorWire":           {"detail", "error", "guarded", "unsettled"},
		"GuardedDropTenantReplyWire": {"already_dropped", "audit_chain", "audit_chains", "audit_domain_chain", "audit_expectation", "audit_unchained_loss", "dropped", "dropped_at", "dropped_by", "guarded", "incarnation", "tenant_id"},
		"AuditChainWire":             {"hash", "seq"},
		"DropTenantReplyWire":        {"already_dropped", "audit_chain", "audit_chains", "audit_domain_chain", "audit_expectation", "audit_unchained_loss", "dropped", "dropped_at", "dropped_by", "incarnation", "tenant_id"},
		"TombstoneWire":              {"audit_chain", "audit_domain_chain", "created_by", "dropped_at", "dropped_by", "name", "org_id", "tenant_id"},
		"TombstoneDeleteReplyWire":   {"tenant_id", "tombstone", "tombstone_deleted"},
		"LibraryInstallsReplyWire":   {"installs"},
		"LibraryBundlesReplyWire":    {"bundles"},
		"ScheduleCreateReplyWire":    {"idempotent_replay", "status"},
		"CreateDefinitionReplyWire":  {"capability_check", "created", "name", "plugin_deps", "sortable_state_keys", "version"},
		"UnchangedReplyWire":         {"capability_check", "name", "source_digest", "status", "sortable_state_keys", "version"},
		"CapabilityCheckWire":        {"reason", "status"},

		// The components over a type that IS the served wire shape. A tag
		// rename cannot drift these (the handler serialises the same type), but
		// registering the WRONG type under the name would publish a plausible
		// schema with nothing else redding, so their property names are pinned
		// too. Requiredness is not listed: it follows the served type.
		"ServedAdvertisement":      {"capabilities", "deployment_tier", "disabled", "implementation", "limits", "registry_version", "schema_version", "unavailable"},
		"DropPlan":                 {"fence", "incarnation", "name", "now", "plugin_tables", "retained", "skipped_plugin_tables", "suspended", "tables", "tenant_id", "total_rows", "uncounted_plugin_tables", "unsettled_internal_runs", "unsettled_runs"},
		"DropPlanRowCount":         {"rows", "table"},
		"DropPlanRetainedTable":    {"reason", "table"},
		"RetentionSweepResult":     {"compaction_state_cleared", "completed_workflows_deleted", "dead_lettered_workflows_deleted", "dry_run", "errors", "events_deleted", "skipped", "windows"},
		"ProvisionTenantReply":     {"key", "outcome", "tenant"},
		"GuardedScheduleReplyWire": {"guarded", "status"},

		// The request mirrors' property names, so a tag rename on an OPTIONAL
		// field -- which the required-list table cannot see -- reds here. The
		// concrete handler test that pins each one's meaning is named in the PR
		// body's per-extraction table.
		"CreateDefRequest":                 {"allow_missing_capabilities", "allow_missing_plugins", "allow_no_entry_point", "entry_point_schemas", "entry_points", "max_history_length", "max_memory_mb", "name", "plugin_deps", "sortable_state_keys", "task_queue", "version", "wasm_bytes_base64"},
		"ScheduleCreateRequest":            {"catch_up_limit", "cron", "def_name", "entry_point", "input", "misfire_policy", "name", "overlap_policy", "timezone"},
		"RetentionSweepRequest":            {"dry_run", "older_than"},
		"ConfirmTenantRequest":             {"key_id"},
		"TenantPolicyWriteRequest":         {"audit_read_logging", "retention_completed_days", "retention_completed_forever", "retention_dead_letter_days", "retention_dead_letter_forever", "retention_events_days", "retention_events_forever", "revision"},
		"RecoveryKeyRequest":               {"incarnation", "reason"},
		"DrainedRequest":                   {"fence", "incarnation", "not_after"},
		"ResumeDrainedRequest":             {"incarnation"},
		"SetScheduleEnabledGuardedRequest": {"enabled", "incarnation"},
		"LibraryInstallRequest":            {"bundle_version"},
		"MintKeyRequest":                   {"act_on_behalf", "description", "expires_at"},
		"ProvisionTenantRequest":           {"display_name", "key", "name", "org_id", "org_name", "tenant_id"},
		"ForceCompleteRequest":             {"generation", "result"},
		"ForceFailRequest":                 {"error_code", "error_message", "generation"},
		"ReReplayRequest":                  {"generation"},
		"ResolveStepRequest":               {"response"},
		"ResetRunRequest":                  {"generation", "step"},
	}
	required := map[string][]string{
		"DropPlan":                {"fence", "name", "now", "retained", "suspended", "tables", "tenant_id", "total_rows", "unsettled_runs"},
		"HealthWire":              {"ok"},
		"AdminHealthWire":         {"database", "degraded", "draining", "live", "loops_blocked_on_database", "memory_pressure", "not_ready", "plugins", "ready", "schema", "stale_loops"},
		"AdminHealthTenantWire":   {"degraded", "draining", "live", "not_ready", "ready"},
		"AdminHealthDatabaseWire": {"consecutive_failures", "known", "last_error", "last_probe_ms", "reachable"},
		"AdminHealthSchemaWire":   {"behind"},
		"KeyListWire":             {"keys"},
		"MintKeyReplyWire":        {"key"},
		"RevokeKeyReplyWire":      {"already_revoked", "key_id", "revoked"},
		"TenantKeyWire":           {"act_on_behalf", "created_at", "description", "disabled_at", "expires_at", "key_id", "provisional", "status"},
		"OnBehalfGrantWire":       {"audience", "issuer", "max_age_seconds"},
		"TenantPolicyWire": {
			"audit_read_logging", "bounds", "effect_notice", "in_effect", "revision",
			"retention_completed_days", "retention_completed_forever",
			"retention_dead_letter_days", "retention_dead_letter_forever",
			"retention_events_days", "retention_events_forever",
		},
		"TenantPolicyBoundsWire": {
			"audit_read_floor",
			"retention_completed_ceiling_days", "retention_completed_floor_days",
			"retention_dead_letter_ceiling_days", "retention_dead_letter_floor_days",
			"retention_events_ceiling_days", "retention_events_floor_days",
		},
		"DrainStatusWire":            {"draining", "in_flight"},
		"WorkflowDefSummaryWire":     {"abi_version", "active_instances", "created_at", "deprecated", "min_version", "name", "version"},
		"ResolveStepReplyWire":       {"resolved_by", "status", "step"},
		"ResetStepRefWire":           {"event_type", "step"},
		"ResetDroppedWire":           {"children", "pending_signals_left", "promises", "signals"},
		"ResetRunReplyWire":          {"cancel_request_dropped", "dropped", "new_run_id", "old_closed", "old_run_id", "old_status", "status", "step"},
		"ConfirmTenantReplyWire":     {"already_confirmed", "confirmed", "key_id", "tenant_id"},
		"SuspendTenantReplyWire":     {"suspended", "tenant_id"},
		"RecoveryKeyReplyWire":       {"expires_at", "key_id", "next", "provisional", "secret", "tenant_id", "valid_for_seconds"},
		"DrainedTenantReplyWire":     {"fence", "guarded", "incarnation", "suspended", "tenant_id"},
		"DrainedErrorWire":           {"error", "guarded"},
		"GuardedDropTenantReplyWire": {"already_dropped", "audit_chain", "audit_domain_chain", "dropped", "dropped_at", "dropped_by", "guarded", "tenant_id"},
		"AuditChainWire":             {"hash", "seq"},
		"DropTenantReplyWire":        {"already_dropped", "audit_chain", "audit_domain_chain", "dropped", "dropped_at", "dropped_by", "tenant_id"},
		"TombstoneWire":              {"audit_chain", "audit_domain_chain", "created_by", "dropped_at", "dropped_by", "name", "org_id", "tenant_id"},
		"TombstoneDeleteReplyWire":   {"tenant_id", "tombstone", "tombstone_deleted"},
		"LibraryInstallsReplyWire":   {"installs"},
		"LibraryBundlesReplyWire":    {"bundles"},
		"ScheduleCreateReplyWire":    {"idempotent_replay", "status"},
		"CreateDefinitionReplyWire":  {"created", "name", "plugin_deps", "sortable_state_keys", "version"},
		"UnchangedReplyWire":         {"name", "status", "sortable_state_keys", "version"},
		"CapabilityCheckWire":        {"reason", "status"},
	}

	for component, want := range properties {
		got := componentProperties(component)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s declares properties %v, want %v", component, got, want)
		}
	}
	for component, want := range required {
		got := componentRequired(component)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s requires %v, want %v", component, got, want)
		}
	}

	// The two opaque components' emitted schema, stated directly.
	if got := componentSchema("MetricsText"); !reflect.DeepEqual(got, map[string]any{"type": "string"}) {
		t.Errorf("MetricsText is %v, want {\"type\":\"string\"}", got)
	}
	if got := componentSchema("OpenAPIDocumentWire"); !reflect.DeepEqual(got, map[string]any{
		"type": "object", "properties": map[string]any{},
	}) {
		t.Errorf("OpenAPIDocumentWire is %v, want an empty object", got)
	}

	// The NESTED $refs, asserted directly. A nested component is otherwise
	// "referenced by nothing" if its parent field is typed with the storage type
	// instead of the wire type: the field would inline the storage struct and
	// this component would sit in components.schemas with no reader. That is
	// exactly the failure mode a presence-only guard cannot see.
	nested := []struct {
		component, property string
		want                map[string]any
	}{
		// *WorkflowMemoryStatsWire is the nullable $ref (anyOf).
		{"WorkflowDefSummaryWire", "memory", map[string]any{"anyOf": []any{
			refSchema("WorkflowMemoryStatsWire"), map[string]any{"type": "null"},
		}}},
		// *UnmeasuredCapabilitySet is the nullable $ref, which is what keeps
		// CapabilityCheckWire reachable.
		{"CreateDefinitionReplyWire", "capability_check", map[string]any{"anyOf": []any{
			refSchema("CapabilityCheckWire"), map[string]any{"type": "null"},
		}}},
		{"UnchangedReplyWire", "capability_check", map[string]any{"anyOf": []any{
			refSchema("CapabilityCheckWire"), map[string]any{"type": "null"},
		}}},
		// cleat#5260: an install says the same thing when a member's required set was not judged.
		{"InstallLibraryResultWire", "capability_check", map[string]any{"anyOf": []any{
			refSchema("CapabilityCheckWire"), map[string]any{"type": "null"},
		}}},
		{"KeyListWire", "live_only", map[string]any{"type": "boolean"}},
		// The three presence-explicit schema keys (cleat#4996): pointer fields, so nullable.
		{"AdminHealthSchemaWire", "latest_shipped", map[string]any{"type": []any{"integer", "null"}}},
		{"AdminHealthSchemaWire", "latest_applied", map[string]any{"type": []any{"integer", "null"}}},
		{"AdminHealthSchemaWire", "pending", map[string]any{"type": []any{"array", "null"}, "items": map[string]any{"type": "string"}}},
		{"KeyListWire", "keys", map[string]any{"type": []any{"array", "null"}, "items": refSchema("TenantKeyWire")}},
		{"MintKeyReplyWire", "key", refSchema("TenantKeyWire")},
		{"TenantPolicyWire", "bounds", refSchema("TenantPolicyBoundsWire")},
		{"LibraryInstallsReplyWire", "installs", map[string]any{"type": []any{"array", "null"}, "items": refSchema("InstalledLibraryWire")}},
		{"LibraryBundlesReplyWire", "bundles", map[string]any{"type": []any{"array", "null"}, "items": refSchema("LibraryBundleSummaryWire")}},
		{"LibraryBundleSummaryWire", "members", map[string]any{"type": []any{"array", "null"}, "items": refSchema("LibraryMemberSummaryWire")}},
		{"InstallLibraryResultWire", "members", map[string]any{"type": []any{"array", "null"}, "items": refSchema("InstalledLibraryMemberWire")}},
		{"VersionMetricsSummaryWire", "workflows", map[string]any{"type": []any{"array", "null"}, "items": refSchema("VersionMetricsWire")}},
		{"DropTenantReplyWire", "audit_chain", map[string]any{"anyOf": []any{
			refSchema("AuditChainWire"), map[string]any{"type": "null"},
		}}},
		// The create-definition request's optional properties (cleat#4878 S2), pinned as
		// literals. entry_point_schemas has no inner "required": the handler accepts an
		// entry with no params or result.
		{"CreateDefRequest", "sortable_state_keys", map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		{"CreateDefinitionReplyWire", "sortable_state_keys", map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		{"UnchangedReplyWire", "sortable_state_keys", map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
		{"CreateDefRequest", "task_queue", map[string]any{"type": "string"}},
		{"CreateDefRequest", "max_history_length", map[string]any{"type": "integer"}},
		{"CreateDefRequest", "max_memory_mb", map[string]any{"type": "integer"}},
		{"WorkflowDefWire", "max_memory_mb", map[string]any{"type": "integer"}},
		{"CreateDefRequest", "entry_point_schemas", map[string]any{
			"type": []any{"object", "null"},
			"additionalProperties": map[string]any{"type": "object", "properties": map[string]any{
				"params": map[string]any{}, "result": map[string]any{}, "exposure": map[string]any{"type": "string"},
			}},
		}},
	}
	for _, c := range nested {
		props := componentSchema(c.component)["properties"].(map[string]any)
		got, _ := props[c.property].(map[string]any)
		if !reflect.DeepEqual(got, c.want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(c.want)
			t.Errorf("%s.%s is %s, want the nested $ref %s", c.component, c.property, gotJSON, wantJSON)
		}
	}
}

// TestTheCoreMirrorRequiredListsAreTheWrittenOutOnes pins the requiredness the
// emitter derives from the mirrors' tags. The two-way tag row compares the
// mirror against the storage type; a change made on BOTH sides would pass it, so
// these literals are the independent reading.
func TestTheCoreMirrorRequiredListsAreTheWrittenOutOnes(t *testing.T) {
	want := map[string][]string{
		"ScheduleWire": {"cron_expression", "def_name", "entry_point", "input", "misfire_policy", "name", "next_run_at", "overlap_policy", "tenant_id", "timezone", "catch_up_limit"},
		"WorkflowDefWire": {
			"abi_version", "created_at", "exposure", "gc_eligible", "min_version", "name", "version",
		},
		"InstalledLibraryWire":       {"bundle_version", "installed_at", "library"},
		"InstalledLibraryMemberWire": {"exposure", "name", "version"},
		"InstallLibraryResultWire":   {"bundle_version", "library", "members"},
		"LibraryBundleSummaryWire":   {"bundle_version", "library", "members", "published_at"},
		"LibraryMemberSummaryWire":   {"exposure", "name", "version", "wasm_length", "wasm_sha256"},
		"VersionMetricsSummaryWire":  {"active_versions", "deprecated", "total_active_instances", "total_versions", "workflows"},
		"VersionMetricsWire":         {"abi_version", "active_instances", "age", "created_at", "deprecated", "min_version", "name", "version"},
		"StaleVersionAlertWire":      {"active_instances", "days_since_created", "deprecated", "message", "name", "version"},
		"WorkflowMemoryStatsWire":    {"avg_bytes", "def_name", "max_bytes", "min_bytes", "p10", "p25", "p50", "p75", "p90", "p99", "sample_count"},
		"GCResultWire":               {"VersionsRemoved", "VersionsSkipped", "Errors"},
	}
	for component, expected := range want {
		got := componentRequired(component)
		sort.Strings(expected)
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s requires %v, want %v", component, got, expected)
		}
	}
}

// ---------------------------------------------------------------------------
// 5. The served bodies, driven through the real router
// ---------------------------------------------------------------------------

// TestTheExtractedAndMirroredRepliesServeTheirComponents drives the handlers this
// child extracted types from (or whose reply it $refs as a mirror) and compares
// the served body against the component in both directions.
//
// Each drive names the store or fake it needs. The shapes no drive here reaches
// are named in the PR body's per-extraction table together with the test that
// does cover them; the hand-declared replies are the probes below this one.
func TestTheExtractedAndMirroredRepliesServeTheirComponents(t *testing.T) {
	type drive struct {
		name      string
		component string
		element   bool              // the body is an array of the component
		nested    map[string]string // property -> nested component
		run       func(t *testing.T) (*httptest.ResponseRecorder, int)
	}

	// A tenant-scoped store with what the library routes assert.
	libraryAPI := func() *apiServer {
		ls := &libraryCatalogueStore{
			mockStore: &mockStore{},
			installs: []engine.InstalledLibrary{{
				Library: "lib-a", BundleVersion: "1.0.0", InstalledAt: time.Unix(0, 0).UTC(), InstalledBy: "svc",
			}},
			bundles: []engine.LibraryBundleSummary{{
				Library: "lib-a", BundleVersion: "1.0.0", PublishedAt: time.Unix(0, 0).UTC(), PublishedBy: "op",
				Members: []engine.LibraryMemberSummary{{Name: "lib-a.m", Version: 1, WasmSHA256: "abc", WasmLength: 3}},
			}},
		}
		return &apiServer{store: ls, worker: newTestWorker(ls.mockStore), maxBodySize: 1 << 20,
			factory: &fakeStoreFactory{fallback: ls}, requireAuth: true}
	}

	policyAPI := func() *apiServer {
		ps := &policyCapableStore{mockStore: &mockStore{}}
		return &apiServer{store: ps, worker: newTestWorker(ps.mockStore), maxBodySize: 1 << 20,
			factory: &fakeStoreFactory{fallback: ps}, requireAuth: true}
	}

	// plainAPI is a server with no auth: the handlers that reach s.store.
	plainAPI := func(ms *mockStore) *apiServer { return newTestAPIServer(ms) }

	serve := func(api *apiServer, req *http.Request) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		registerRoutes(mux, api)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	tenantReq := func(method, path, body string) *http.Request {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		}
		return asTenant(r, tenantA)
	}
	adminReq := func(method, path, body, confirm string) *http.Request {
		var r *http.Request
		if body == "" {
			r = httptest.NewRequest(method, path, nil)
		} else {
			r = httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
		}
		if confirm != "" {
			r.Header.Set("X-Confirm", confirm)
		}
		return r
	}

	defs := func(ms *mockStore) *mockStore {
		ms.listWorkflowDefsFn = func(context.Context, string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{{Name: "demo", Version: 1, ABIVersion: 1, MinVersion: 1, CreatedAt: time.Unix(0, 0).UTC()}}, nil
		}
		ms.getActiveInstanceCountsByVersionFn = func(context.Context) (map[string]int, error) {
			return map[string]int{"demo:1": 2}, nil
		}
		ms.loadMemoryStatsFn = func(context.Context) ([]engine.WorkflowMemoryStats, error) {
			return []engine.WorkflowMemoryStats{{DefName: "demo", MinBytes: 1, SampleCount: 2}}, nil
		}
		ms.countActiveInstancesFn = func(context.Context, string, int) (int, error) { return 2, nil }
		return ms
	}

	drives := []drive{
		{name: "GET /livez", component: "HealthWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(plainAPI(&mockStore{}), tenantReq(http.MethodGet, "/livez", "")), http.StatusOK
		}},
		{name: "GET /api/admin/health (auth off)", component: "AdminHealthWire",
			nested: map[string]string{"database": "AdminHealthDatabaseWire", "schema": "AdminHealthSchemaWire"},
			run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
				enableAdminRoutes(t)
				return serve(plainAPI(&mockStore{}), tenantReq(http.MethodGet, "/api/admin/health", "")), http.StatusOK
			}},
		{name: "GET /api/admin/health (tenant key, auth on)", component: "AdminHealthTenantWire",
			run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
				enableAdminRoutes(t)
				api := plainAPI(&mockStore{})
				api.requireAuth = true
				return serve(api, tenantReq(http.MethodGet, "/api/admin/health", "")), http.StatusOK
			}},
		{name: "GET /api/admin/drain (auth off)", component: "DrainStatusWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			enableAdminRoutes(t)
			return serve(plainAPI(&mockStore{}), tenantReq(http.MethodGet, "/api/admin/drain", "")), http.StatusOK
		}},
		{name: "POST /api/admin/drain (auth off)", component: "DrainStatusWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			enableAdminRoutes(t)
			return serve(plainAPI(&mockStore{}), tenantReq(http.MethodPost, "/api/admin/drain", "")), http.StatusAccepted
		}},
		{name: "GET /api/keys", component: "KeyListWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			api := plainAPI(&mockStore{})
			api.requireAuth = true
			api.keys = &fakeKeys{listed: []auth.TenantKey{{KeyID: uuid.New(), Description: "ci", CreatedAt: time.Unix(0, 0).UTC()}}}
			return serve(api, tenantReq(http.MethodGet, "/api/keys", "")), http.StatusOK
		}},
		{name: "GET /api/keys?live=true", component: "KeyListWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			api := plainAPI(&mockStore{})
			api.requireAuth = true
			api.keys = &fakeKeys{liveListed: []auth.TenantKey{{KeyID: uuid.New(), CreatedAt: time.Unix(0, 0).UTC()}}}
			w := serve(api, tenantReq(http.MethodGet, "/api/keys?live=true", ""))
			var body map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || string(body["live_only"]) != "true" {
				t.Errorf("live key listing did not carry live_only: true: %s (decode error %v)", w.Body.String(), err)
			}
			return w, http.StatusOK
		}},
		{name: "POST /api/keys", component: "MintKeyReplyWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			api := plainAPI(&mockStore{})
			api.requireAuth = true
			api.keys = &fakeKeys{}
			return serve(api, tenantReq(http.MethodPost, "/api/keys", "")), http.StatusCreated
		}},
		{name: "DELETE /api/keys/{key_id}", component: "RevokeKeyReplyWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			api := plainAPI(&mockStore{})
			api.requireAuth = true
			api.keys = &fakeKeys{}
			return serve(api, tenantReq(http.MethodDelete, "/api/keys/"+uuid.NewString(), "")), http.StatusOK
		}},
		{name: "GET /api/tenant/policy", component: "TenantPolicyWire",
			nested: map[string]string{"bounds": "TenantPolicyBoundsWire"},
			run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
				return serve(policyAPI(), tenantReq(http.MethodGet, "/api/tenant/policy", "")), http.StatusOK
			}},
		{name: "PUT /api/tenant/policy", component: "TenantPolicyWire",
			nested: map[string]string{"bounds": "TenantPolicyBoundsWire"},
			run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
				return serve(policyAPI(), tenantReq(http.MethodPut, "/api/tenant/policy", `{"revision":null}`)), http.StatusOK
			}},
		{name: "GET /api/schedules", component: "ScheduleWire", element: true, run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			ms := &mockStore{listSchedulesFn: func(context.Context) ([]engine.Schedule, error) {
				return []engine.Schedule{{Name: "s", DefName: "demo", CronExpression: "* * * * *", NextRunAt: time.Unix(0, 0).UTC()}}, nil
			}}
			return serve(plainAPI(ms), tenantReq(http.MethodGet, "/api/schedules", "")), http.StatusOK
		}},
		{name: "POST /api/schedules", component: "ScheduleCreateReplyWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(plainAPI(&mockStore{}), tenantReq(http.MethodPost, "/api/schedules", `{"name":"s","cron":"* * * * *","def_name":"demo"}`)), http.StatusCreated
		}},
		{name: "GET /api/definitions", component: "WorkflowDefSummaryWire", element: true, run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(plainAPI(defs(&mockStore{})), tenantReq(http.MethodGet, "/api/definitions", "")), http.StatusOK
		}},
		{name: "GET /api/library-installs", component: "LibraryInstallsReplyWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(libraryAPI(), tenantReq(http.MethodGet, "/api/library-installs", "")), http.StatusOK
		}},
		{name: "GET /api/libraries", component: "LibraryBundlesReplyWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(libraryAPI(), tenantReq(http.MethodGet, "/api/libraries", "")), http.StatusOK
		}},
		{name: "GET /api/versions", component: "VersionMetricsSummaryWire", run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(plainAPI(defs(&mockStore{})), tenantReq(http.MethodGet, "/api/versions", "")), http.StatusOK
		}},
		{name: "GET /api/versions/stale", component: "StaleVersionAlertWire", element: true, run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			// The fixture's definition is dated 1970, so it is always stale and the
			// element shape IS measured. A test that returned no alert would fatal
			// in the element check rather than pass vacuously.
			return serve(plainAPI(defs(&mockStore{})), tenantReq(http.MethodGet, "/api/versions/stale", "")), http.StatusOK
		}},
		{name: "GET /api/versions/{name}", component: "WorkflowDefWire", element: true, run: func(t *testing.T) (*httptest.ResponseRecorder, int) {
			return serve(plainAPI(defs(&mockStore{})), tenantReq(http.MethodGet, "/api/versions/demo", "")), http.StatusOK
		}},
	}

	for _, d := range drives {
		d := d
		t.Run(d.name, func(t *testing.T) {
			rec, wantStatus := d.run(t)
			if rec.Code != wantStatus {
				t.Fatalf("%s answered %d, want %d: %s", d.name, rec.Code, wantStatus, rec.Body.String())
			}
			if d.element {
				var items []map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
					t.Fatalf("%s did not answer an array: %v\n%s", d.name, err, rec.Body.String())
				}
				if len(items) == 0 {
					t.Fatalf("%s answered an empty array, so the element shape was not measured", d.name)
				}
				for _, item := range items {
					checkServedShape(t, d.name, d.component, item)
				}
				return
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("%s did not answer an object: %v\n%s", d.name, err, rec.Body.String())
			}
			checkServedShape(t, d.name, d.component, body)
			for field, component := range d.nested {
				nested, ok := body[field].(map[string]any)
				if !ok {
					t.Fatalf("%s served %q as %T, want an object", d.name, field, body[field])
				}
				checkServedShape(t, d.name+"."+field, component, nested)
			}
		})
	}

	// The admin-instance half: one drive per reply shape, through the real
	// router, with the store the id-only family uses when auth is off.
	for _, tc := range []struct {
		path, confirm, body, component string
	}{
		{"/api/admin/instances/wf-1/force-complete", "force-complete", `{"generation":1,"result":"{}"}`, "StatusReplyWire"},
		{"/api/admin/instances/wf-1/force-fail", "force-fail", `{"generation":1,"error_message":"x","error_code":"timeout"}`, "StatusReplyWire"},
		{"/api/admin/instances/wf-1/re-replay", "re-replay", `{"generation":1}`, "StatusReplyWire"},
	} {
		tc := tc
		t.Run("POST "+tc.path, func(t *testing.T) {
			enableAdminRoutes(t)
			rec := serve(plainAPI(&mockStore{}), adminReq(http.MethodPost, tc.path, tc.body, tc.confirm))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s answered %d: %s", tc.path, rec.Code, rec.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			checkServedShape(t, tc.path, tc.component, body)
		})
	}
}

// ---------------------------------------------------------------------------
// 6. The hand-declared replies
// ---------------------------------------------------------------------------

// TestTheHandDeclaredRepliesServeTheirComponents is the response-shape probe for
// the components the handlers are NOT compiled against.
//
// The one-sided limit is stated per component, as the plan requires:
//
//   - ScheduleCreateReplyWire: both reply sites serve {status, idempotent_replay}
//     and the probe drives one of them; the shape is constant across branches.
//   - StatusReplyWire: the probe drives enable/disable/delete AND deprecate/
//     restore/purge, so every writer outside this child's api_admin.go region is
//     reached. (The six admin-instance operations are additionally COMPILED
//     against the component, above.)
//   - CreateDefinitionReplyWire / UnchangedReplyWire: the probe drives the 201
//     created and 200 unchanged paths WITH capability_check present, which is the
//     optional field a representative call would otherwise miss. Component-side
//     renames are pinned by the literal table above; this is the handler side.
func TestTheHandDeclaredRepliesServeTheirComponents(t *testing.T) {
	decode := func(t *testing.T, body []byte) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode served body: %v\n%s", err, body)
		}
		return out
	}

	t.Run("ScheduleCreateReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		rec := doBody(f, http.MethodPost, "/api/schedules", f.tenantAKey,
			`{"name":"s","cron":"* * * * *","def_name":"demo"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create schedule = %d: %s", rec.Code, rec.Body.String())
		}
		checkServedShape(t, "POST /api/schedules", "ScheduleCreateReplyWire", decode(t, rec.Body.Bytes()))
	})

	// The status writers outside api_admin.go: the schedule mutations and the
	// three engine version mutations.
	t.Run("StatusReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodPost, "/api/schedules/s-1/enable", ""},
			{http.MethodPost, "/api/schedules/s-1/disable", ""},
			{http.MethodDelete, "/api/schedules/s-1", ""},
			{http.MethodPost, "/api/versions/demo/1/deprecate", ""},
			{http.MethodPost, "/api/versions/demo/1/restore", ""},
			{http.MethodPost, "/api/versions/demo/1/purge", ""},
		} {
			var rec *httptest.ResponseRecorder
			if tc.body == "" {
				rec = doBody(f, tc.method, tc.path, f.tenantAKey, "")
			} else {
				rec = doBody(f, tc.method, tc.path, f.tenantAKey, tc.body)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s = %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
			}
			checkServedShape(t, tc.method+" "+tc.path, "StatusReplyWire", decode(t, rec.Body.Bytes()))
		}
	})

	t.Run("CreateDefinitionReplyWire", func(t *testing.T) {
		api, deploys := capAPI(t, nil, nil)
		code, body := postCapabilityDeploy(t, api, "wire-created", capComponentHeader(), false, "")
		if code != http.StatusCreated || *deploys != 1 {
			t.Fatalf("deploy = %d after %d writes: %s", code, *deploys, body)
		}
		served := decode(t, body)
		if _, ok := served["capability_check"]; !ok {
			t.Fatalf("the fixture did not reach the capability_check branch: %s", body)
		}
		checkServedShape(t, "POST /api/definitions (201)", "CreateDefinitionReplyWire", served)
	})

	t.Run("UnchangedReplyWire", func(t *testing.T) {
		api, _ := capAPI(t, nil, &engine.WorkflowDefUnchangedError{Name: "wire-unchanged", Version: 1, Digest: "d"})
		code, body := postCapabilityDeploy(t, api, "wire-unchanged", capComponentHeader(), false, "")
		if code != http.StatusOK {
			t.Fatalf("unchanged redeploy = %d: %s", code, body)
		}
		served := decode(t, body)
		if _, ok := served["capability_check"]; !ok {
			t.Fatalf("the fixture did not reach the capability_check branch: %s", body)
		}
		checkServedShape(t, "POST /api/definitions (200)", "UnchangedReplyWire", served)
	})
}

// ---------------------------------------------------------------------------
// 7. The tenant tails, through the chain
// ---------------------------------------------------------------------------

// TestTheTenantTailsServeTheirComponents drives confirm, suspend, resume,
// recovery-key, tombstone-delete and drop over the real chain with the fakes the
// existing tenant-lifecycle tests use. These replies are the ones whose previous
// shape was a map literal, so the drive is the decode-equality statement the
// extraction rule asks for.
func TestTheTenantTailsServeTheirComponents(t *testing.T) {
	const tenant = "aaaaaaaa-0000-4000-8000-000000000001"
	decode := func(t *testing.T, body []byte) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("decode served body: %v\n%s", err, body)
		}
		return out
	}

	t.Run("ConfirmTenantReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		fp := &fakeProvisioner{confirmResult: auth.ConfirmResult{Confirmed: 1}}
		f.api.provisioner = fp
		rec := doBody(f, http.MethodPost, "/api/admin/tenants/"+tenant+"/confirm", f.provisionKey, confirmBody)
		if rec.Code != http.StatusOK {
			t.Fatalf("confirm = %d: %s", rec.Code, rec.Body.String())
		}
		checkServedShape(t, "confirm", "ConfirmTenantReplyWire", decode(t, rec.Body.Bytes()))
	})

	t.Run("SuspendTenantReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		f.api.provisioner = &fakeProvisioner{}
		for _, tail := range []string{"suspend", "resume"} {
			rec := doBody(f, http.MethodPost, "/api/admin/tenants/"+tenant+"/"+tail, f.adminKey, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d: %s", tail, rec.Code, rec.Body.String())
			}
			checkServedShape(t, tail, "SuspendTenantReplyWire", decode(t, rec.Body.Bytes()))
		}
	})

	t.Run("RecoveryKeyReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		rp := &recoveryProvisioner{fakeProvisioner: &fakeProvisioner{}, key: auth.RecoveryKey{
			KeyID: uuid.MustParse("cccccccc-0000-4000-8000-0000000000aa"), Secret: recoverySecret, ValidFor: auth.ProvisionalKeyTTL,
		}}
		f.api.provisioner = rp
		req := httptest.NewRequest(http.MethodPost, "/api/admin/tenants/"+tenant+"/recovery-key",
			strings.NewReader(okBody("operator recovered a locked-out tenant")))
		req.Header.Set("Authorization", "Bearer "+f.adminKey)
		req.Header.Set("X-Confirm", tenant)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != http.StatusCreated {
			t.Fatalf("recovery-key = %d: %s", w.Code, w.Body.String())
		}
		checkServedShape(t, "recovery-key", "RecoveryKeyReplyWire", decode(t, w.Body.Bytes()))
	})

	t.Run("DrainedTenantReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		f.api.provisioner = newDrainedFake()
		soon := drainedBody(time.Now().Add(time.Hour), i64p(41), 7)
		for tail, body := range map[string]string{"suspend-drained": soon, "resume-drained": `{"incarnation":7}`} {
			rec := drainedDo(f, http.MethodPost, tail, f.adminKey, body)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s = %d: %s", tail, rec.Code, rec.Body.String())
			}
			checkServedShape(t, tail, "DrainedTenantReplyWire", decode(t, rec.Body.Bytes()))
		}
	})

	t.Run("GuardedDropTenantReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		f.api.provisioner = &drainedFake{fakeProvisioner: &fakeProvisioner{dropRes: droppedResult()}}
		rec := drainedDo(f, http.MethodPost, "drop-drained", f.adminKey, drainedBody(time.Now().Add(time.Hour), i64p(41), 7), dropDrainedHeaders...)
		if rec.Code != http.StatusOK {
			t.Fatalf("drop-drained = %d: %s", rec.Code, rec.Body.String())
		}
		checkServedShape(t, "drop-drained", "GuardedDropTenantReplyWire", decode(t, rec.Body.Bytes()))
	})

	t.Run("DrainedErrorWire", func(t *testing.T) {
		f := buildChain(t, false)
		d := newDrainedFake()
		d.suspendErr = &auth.DropRefusedError{Reason: auth.DropRefusedUnsettledRuns, Unsettled: 2}
		f.api.provisioner = d
		rec := drainedDo(f, http.MethodPost, "suspend-drained", f.adminKey, drainedBody(time.Now().Add(time.Hour), i64p(41), 7))
		if rec.Code != http.StatusConflict {
			t.Fatalf("suspend-drained = %d: %s", rec.Code, rec.Body.String())
		}
		checkServedShape(t, "suspend-drained 409", "DrainedErrorWire", decode(t, rec.Body.Bytes()))
	})

	t.Run("TombstoneDeleteReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		f.api.provisioner = &fakeProvisioner{tombstone: auth.Tombstone{
			TenantID: uuid.MustParse(tenant), Name: "acme", OrgID: uuid.New(), DroppedBy: "op", DroppedAt: time.Unix(0, 0).UTC(),
		}}
		req := httptest.NewRequest(http.MethodDelete, "/api/admin/tenants/"+tenant+"/tombstone", nil)
		req.Header.Set("Authorization", "Bearer "+f.adminKey)
		req.Header.Set("X-Confirm", tenant)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("tombstone = %d: %s", w.Code, w.Body.String())
		}
		served := decode(t, w.Body.Bytes())
		checkServedShape(t, "tombstone", "TombstoneDeleteReplyWire", served)
		nested, ok := served["tombstone"].(map[string]any)
		if !ok {
			t.Fatalf("tombstone body is %T, want an object", served["tombstone"])
		}
		checkServedShape(t, "tombstone.tombstone", "TombstoneWire", nested)
	})

	t.Run("DropTenantReplyWire", func(t *testing.T) {
		f := buildChain(t, false)
		seq := int64(7)
		hash := "abc"
		f.api.provisioner = &fakeProvisioner{dropRes: auth.DropResult{Tombstone: auth.Tombstone{
			TenantID: uuid.MustParse(tenant), Name: "acme", DroppedBy: "op", DroppedAt: time.Unix(0, 0).UTC(),
			AuditChainSeq: &seq, AuditChainHash: &hash,
		}}}
		req := httptest.NewRequest(http.MethodDelete, "/api/admin/tenants/"+tenant, nil)
		req.Header.Set("Authorization", "Bearer "+f.adminKey)
		req.Header.Set("X-Confirm", tenant)
		req.Header.Set("X-Audit-Loss", "accepted")
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("drop = %d: %s", w.Code, w.Body.String())
		}
		served := decode(t, w.Body.Bytes())
		checkServedShape(t, "drop", "DropTenantReplyWire", served)
		// Both chain objects are declared and independently nullable; this
		// fixture sets the access one and leaves the domain one null.
		if _, ok := served["audit_domain_chain"]; !ok {
			t.Error("the drop reply omitted audit_domain_chain instead of sending null")
		}
	})
	t.Run("checked drop", func(t *testing.T) {
		f := buildChain(t, false)
		inc := int64(7)
		result := droppedResult()
		result.Tombstone.Incarnation = &inc
		result.AuditExpectation, result.AuditUnchainedLoss = "matched", 2
		result.AuditCoverage = auditexpect.Expectation{Schemas: []auditexpect.Schema{{
			Schema: "public", Streams: []auditexpect.Stream{{Stream: "access", Seq: 4, Hash: chainHash, Events: 6, Unchained: 2}},
		}}}
		f.api.provisioner = &fakeProvisioner{dropRes: result}
		header, err := auditexpect.EncodeHeader(result.AuditCoverage.AcceptUnchainedLoss())
		if err != nil {
			t.Fatal(err)
		}
		w := checkedDropRequest(f, http.MethodPost, "/drop-checked", http.Header{
			"X-Tenant-Incarnation": {"7"}, "X-Audit-Expect": {header},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("checked drop = %d: %s", w.Code, w.Body.String())
		}
		body := decode(t, w.Body.Bytes())
		checkServedShape(t, "drop-checked", "DropTenantReplyWire", body)
		chains, ok := body["audit_chains"].([]any)
		if !ok || len(chains) != 1 || !reflect.DeepEqual(chains[0], map[string]any{
			"schema": "public", "stream": "access", "seq": float64(4), "hash": chainHash, "events": float64(6),
		}) || body["audit_unchained_loss"] != float64(2) || body["incarnation"] != float64(7) {
			t.Fatalf("unexpected checked wire body: %+v", body)
		}
	})
}

// ---------------------------------------------------------------------------
// 8. Response headers: the served set IS the documented set
// ---------------------------------------------------------------------------

// TestTheCoreDocumentedHeadersAreTheServedOnes is the two-way header guard for
// this child's six Cache-Control operations: a handler-side removal reds (the
// document promises a header the handler stopped setting) and a document-side
// invention reds (the handler sets one the document does not describe).
//
// Each row carries its own fixture seam -- the server constructor and the
// request -- because the six routes need different stores and credentials:
// keys need s.keys plus an authenticated tenant, policy needs a store
// implementing both policy interfaces, and the tenant tails need a provisioner
// and an operator key.
func TestTheCoreDocumentedHeadersAreTheServedOnes(t *testing.T) {
	const tenant = "aaaaaaaa-0000-4000-8000-000000000001"
	serve := func(api *apiServer, req *http.Request) *httptest.ResponseRecorder {
		mux := http.NewServeMux()
		registerRoutes(mux, api)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	tenantReq := func(method, path, body string) *http.Request {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		return asTenant(r, tenantA)
	}
	keysAPI := func() *apiServer {
		api := newTestAPIServer(&mockStore{})
		api.requireAuth = true
		api.keys = &fakeKeys{}
		return api
	}

	rows := []struct {
		method, template string
		run              func(t *testing.T) *httptest.ResponseRecorder
	}{
		{http.MethodGet, "/api/keys", func(t *testing.T) *httptest.ResponseRecorder {
			// The incarnation rides on the context the way the auth middleware puts it there (cleat#3552
			// S5e), so this row also serves X-Cleat-Tenant-Incarnation and the document's promise of it is
			// checked in both directions. It is a database-free positive control for
			// setTenantIncarnationHeader.
			req := tenantReq(http.MethodGet, "/api/keys", "")
			req = req.WithContext(auth.WithTenantIncarnation(req.Context(), 7))
			return serve(keysAPI(), req)
		}},
		{http.MethodPost, "/api/keys", func(t *testing.T) *httptest.ResponseRecorder {
			return serve(keysAPI(), tenantReq(http.MethodPost, "/api/keys", ""))
		}},
		{http.MethodPost, "/api/admin/tenants", func(t *testing.T) *httptest.ResponseRecorder {
			f := buildChain(t, false)
			f.api.provisioner = &fakeProvisioner{result: okResult(auth.ProvisionCreated, true)}
			return doBody(f, http.MethodPost, "/api/admin/tenants", f.provisionKey, `{"org_name":"acme"}`)
		}},
		{http.MethodPost, "/api/admin/tenants/{tenant}/recovery-key", func(t *testing.T) *httptest.ResponseRecorder {
			f := buildChain(t, false)
			f.api.provisioner = &recoveryProvisioner{fakeProvisioner: &fakeProvisioner{}, key: auth.RecoveryKey{
				KeyID: uuid.MustParse("cccccccc-0000-4000-8000-0000000000aa"), Secret: recoverySecret, ValidFor: auth.ProvisionalKeyTTL,
			}}
			req := httptest.NewRequest(http.MethodPost, "/api/admin/tenants/"+tenant+"/recovery-key",
				strings.NewReader(okBody("operator recovered a locked-out tenant")))
			req.Header.Set("Authorization", "Bearer "+f.adminKey)
			req.Header.Set("X-Confirm", tenant)
			w := httptest.NewRecorder()
			f.handler.ServeHTTP(w, req)
			return w
		}},
		{http.MethodGet, "/api/tenant/policy", func(t *testing.T) *httptest.ResponseRecorder {
			ps := &policyCapableStore{mockStore: &mockStore{}}
			api := &apiServer{store: ps, worker: newTestWorker(ps.mockStore), maxBodySize: 1 << 20,
				factory: &fakeStoreFactory{fallback: ps}, requireAuth: true}
			return serve(api, tenantReq(http.MethodGet, "/api/tenant/policy", ""))
		}},
		{http.MethodPut, "/api/tenant/policy", func(t *testing.T) *httptest.ResponseRecorder {
			ps := &policyCapableStore{mockStore: &mockStore{}}
			api := &apiServer{store: ps, worker: newTestWorker(ps.mockStore), maxBodySize: 1 << 20,
				factory: &fakeStoreFactory{fallback: ps}, requireAuth: true}
			return serve(api, tenantReq(http.MethodPut, "/api/tenant/policy", `{"revision":null}`))
		}},
	}

	for _, row := range rows {
		row := row
		t.Run(row.method+" "+row.template, func(t *testing.T) {
			rec := row.run(t)
			if rec.Code < 200 || rec.Code >= 300 {
				t.Fatalf("%s %s answered %d, so this probe measured nothing about headers: %s",
					row.method, row.template, rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("the handler answered Cache-Control %q, want no-store", got)
			}

			op := findStaticOp(t, row.method, row.template)
			slot, ok := op.responses["2XX"].(map[string]any)
			if !ok {
				t.Fatalf("%s %s has no 2XX slot", row.method, row.template)
			}
			documented := map[string]bool{}
			if headers, ok := slot["headers"].(map[string]any); ok {
				for name := range headers {
					documented[name] = true
				}
			}
			// Scoped to the headers this child documents (Cache-Control, and the keys listing's
			// X-Cleat-Tenant-Incarnation). The
			// middleware-set set (Content-Type, Date) is not per-operation
			// information and is not compared.
			served := map[string]bool{}
			for _, name := range []string{"Cache-Control", tenantIncarnationHeader} {
				if _, ok := rec.Header()[http.CanonicalHeaderKey(name)]; ok {
					served[name] = true
				}
			}
			if row.method == http.MethodGet && row.template == "/api/keys" && rec.Header().Get(tenantIncarnationHeader) != "7" {
				t.Errorf("GET /api/keys answered %s %q, want the context's incarnation 7", tenantIncarnationHeader, rec.Header().Get(tenantIncarnationHeader))
			}
			for name := range documented {
				if !served[name] {
					t.Errorf("the document promises header %q on %s %s, but the handler did not set it",
						name, row.method, row.template)
				}
			}
			for name := range served {
				if !documented[name] {
					t.Errorf("the handler sets header %q on %s %s, but the document does not describe it",
						name, row.method, row.template)
				}
			}
			if !documented["Cache-Control"] {
				t.Errorf("%s %s documents no Cache-Control, but the handler sets it", row.method, row.template)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// libraryCatalogueStore is a mockStore with the two library read interfaces the
// routes assert.
type libraryCatalogueStore struct {
	*mockStore
	installs []engine.InstalledLibrary
	bundles  []engine.LibraryBundleSummary
}

func (l *libraryCatalogueStore) ListInstalledLibraries(context.Context) ([]engine.InstalledLibrary, error) {
	return l.installs, nil
}

func (l *libraryCatalogueStore) ListPublishedLibraries(context.Context, string) ([]engine.LibraryBundleSummary, error) {
	return l.bundles, nil
}

// policyCapableStore is a mockStore that also implements both tenant-policy
// interfaces the handler type-asserts, so the policy pair is drivable without a
// database.
type policyCapableStore struct {
	*mockStore
	policy   engine.TenantPolicy
	revision engine.TenantPolicyRevision
	bounds   engine.TenantPolicyBounds
}

func (p *policyCapableStore) GetTenantPolicyBounds(context.Context) (engine.TenantPolicyBounds, error) {
	return p.bounds, nil
}

func (p *policyCapableStore) ReadTenantPolicyForUpdate(context.Context) (engine.TenantPolicy, engine.TenantPolicyRevision, error) {
	return p.policy, p.revision, nil
}

func (p *policyCapableStore) WriteTenantPolicy(_ context.Context, next engine.TenantPolicy, _ engine.TenantPolicyRevision) error {
	p.policy = next
	return nil
}

func TestWorkflowDefMemoryRequestJSON(t *testing.T) {
	for _, limit := range []int{0, 32} {
		b, err := json.Marshal(engine.WorkflowDef{MaxMemoryMB: limit})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(b, &fields); err != nil {
			t.Fatal(err)
		}
		raw, present := fields["max_memory_mb"]
		if limit == 0 && present || limit != 0 && string(raw) != "32" {
			t.Errorf("memory %d marshalled property %s (present=%v)", limit, raw, present)
		}
	}
}

// ---------------------------------------------------------------------------
// 7. The versions API serves its declared types; the health schema arm keeps its keys
// ---------------------------------------------------------------------------

// TestTheVersionsAPIServesItsDeclaredTypes pins that each versions-API component
// is the ENGINE's own type, not a copy of it (cleat#5005). Before that issue the
// document declared four hand-copied mirrors that a reflection test tied to the
// engine structs; now the handler encodes the type the document registers, so
// there is nothing to drift.
//
// The engine names are aliases of the versionwire types, so reflect.TypeOf over
// the engine value and over the registered value must be the SAME type. A
// regression that made an engine struct distinct again (a copy with identical
// fields, which compiles because only engine names it) reds here.
func TestTheVersionsAPIServesItsDeclaredTypes(t *testing.T) {
	rows := []struct {
		component string
		served    any
	}{
		{"VersionMetricsSummaryWire", engine.VersionMetricsSummary{}},
		{"VersionMetricsWire", engine.VersionMetrics{}},
		{"StaleVersionAlertWire", engine.StaleVersionAlert{}},
		{"GCResultWire", engine.GCResult{}},
	}
	for _, row := range rows {
		entry, ok := componentRegistry[row.component]
		if !ok {
			t.Errorf("component %s is not registered", row.component)
			continue
		}
		if entry.storage != nil {
			t.Errorf("%s is registered as a mirror over %v; the versions API declares the served type itself, so there is no second copy to mirror", row.component, entry.storage)
		}
		if got, want := reflect.TypeOf(entry.value), reflect.TypeOf(row.served); got != want {
			t.Errorf("%s declares %v but the engine serves %v: the document and the writer name different types", row.component, got, want)
		}
	}
}

// TestTheVersionsGCBodyMatchesItsComponent drives the versions route the table
// in TestTheExtractedAndMirroredRepliesServeTheirComponents does not: POST
// /api/versions/gc (the untagged GCResult, whose keys are the Go field names).
// The GC body's key set is asserted against a literal as well as against the
// component, because the component is derived from the same type the handler
// writes and would move with it.
func TestTheVersionsGCBodyMatchesItsComponent(t *testing.T) {
	ms := &mockStore{}
	ms.listWorkflowDefsFn = func(context.Context, string) ([]engine.WorkflowDef, error) {
		return []engine.WorkflowDef{{Name: "demo", Version: 1, ABIVersion: 1, MinVersion: 1, CreatedAt: time.Unix(0, 0).UTC()}}, nil
	}
	ms.getActiveInstanceCountsByVersionFn = func(context.Context) (map[string]int, error) {
		return map[string]int{"demo:1": 2}, nil
	}
	api := newTestAPIServer(ms)
	mux := http.NewServeMux()
	registerRoutes(mux, api)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/versions/gc?dry_run=true", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/versions/gc?dry_run=true answered %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the GC body is not an object: %v\n%s", err, rec.Body.String())
	}
	checkServedShape(t, "POST /api/versions/gc", "GCResultWire", body)
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if want := []string{"Errors", "VersionsRemoved", "VersionsSkipped"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("the GC body's keys are %v, want exactly %v (the untagged Go field names; renaming them is a wire break)", keys, want)
	}
}

// TestABehindSchemaWithZeroStateKeepsItsThreeKeys is the cleat#4996 regression:
// GET /api/admin/health's schema arm dropped latest_shipped, latest_applied and
// pending whenever they were zero or empty (omitempty on a value field), although
// `behind` was true. The worker here is behind with NOTHING applied and no
// pending list, which is exactly the zero state. It also pins the other half:
// when the worker is NOT behind none of the three is served (the pointer fields
// make omitempty mean "not behind", not "zero").
func TestABehindSchemaWithZeroStateKeepsItsThreeKeys(t *testing.T) {
	serveSchema := func(t *testing.T, behind bool) map[string]any {
		t.Helper()
		enableAdminRoutes(t)
		api := newTestAPIServer(&mockStore{})
		if behind {
			api.worker.schemaStateMu.Lock()
			api.worker.schemaLastErr = errors.New("schema is behind")
			api.worker.schemaLastCheck = migration.SchemaState{} // zero: nothing applied, nothing pending
			api.worker.schemaStateMu.Unlock()
			api.worker.schemaBehind.Store(true)
		}
		mux := http.NewServeMux()
		registerRoutes(mux, api)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/health", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/admin/health answered %d: %s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v\n%s", err, rec.Body.String())
		}
		schema, ok := body["schema"].(map[string]any)
		if !ok {
			t.Fatalf("schema is %T, want an object: %s", body["schema"], rec.Body.String())
		}
		return schema
	}

	t.Run("behind with the zero state", func(t *testing.T) {
		schema := serveSchema(t, true)
		if schema["behind"] != true {
			t.Fatalf("behind = %v, want true: %v", schema["behind"], schema)
		}
		for _, key := range []string{"latest_shipped", "latest_applied", "pending"} {
			if _, present := schema[key]; !present {
				t.Errorf("a schema-behind body with zero state dropped %q: %v", key, schema)
			}
		}
		if schema["latest_shipped"] != float64(0) || schema["latest_applied"] != float64(0) {
			t.Errorf("latest_shipped/latest_applied = %v/%v, want 0/0", schema["latest_shipped"], schema["latest_applied"])
		}
		if v, present := schema["pending"]; present && v != nil {
			t.Errorf("pending = %v, want null (the nil slice the handler always served)", v)
		}
	})
	t.Run("not behind", func(t *testing.T) {
		schema := serveSchema(t, false)
		for _, key := range []string{"latest_shipped", "latest_applied", "pending"} {
			if _, present := schema[key]; present {
				t.Errorf("a not-behind body served %q: %v", key, schema)
			}
		}
	})
}
