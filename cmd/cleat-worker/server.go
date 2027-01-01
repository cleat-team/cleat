package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/jsonschema"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/oauthprovider"
	"github.com/cleat-team/cleat/wasm"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
)

//go:embed web/dist
var webDist embed.FS

// signalMaxBodySize is the maximum request body size for the signal, cancel
// and update endpoints (64 KB). General endpoints use the configurable
// --max-body-size.
//
// CANCEL was missing from this list until cleat#1332, and from the operator
// documentation too, while being the site most likely to be hit in practice:
// its field is a free-text `reason`. Three call sites, all in this file --
// handleSignal, handleCancel, handleWorkflowUpdate.
//
// This is a compile-time const and --max-body-size is a flag, so raising the
// flag does NOT move this. That is a real asymmetry rather than an oversight
// to paper over, which is why bodyTooLargeFixed below says so in the response:
// an operator who raised the flag and still gets a 413 here can otherwise only
// discover it by reading this line.
const signalMaxBodySize = 65536

// globalWorker is set during worker startup for access from HTTP handlers
// that cannot easily receive a *Worker parameter (e.g. handleMetrics).
var globalWorker *Worker

// fetchRequest is the JSON payload for DurableFetch calls.
type fetchRequest struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

type sortableStateKeyList []string

func (keys *sortableStateKeyList) UnmarshalJSON(data []byte) error {
	var values []string
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	if values == nil {
		return fmt.Errorf("%w: expected an array", engine.ErrSortableStateKeysInvalid)
	}
	canonical, err := engine.CanonicalSortableStateKeys(values)
	*keys = canonical
	return err
}

type createDefRequest struct {
	SortableStateKeys sortableStateKeyList `json:"sortable_state_keys,omitempty"`
	Name              string               `json:"name" cleat:"required"`
	Version           int                  `json:"version,omitempty"`
	WASMBase64        string               `json:"wasm_bytes_base64" cleat:"required"`
	// EntryPoints is accepted and ignored: no handler has ever read it (design
	// deploy-targets.md §3), and #4935 left it in the declared surface, so an older
	// client that sends it still sends a valid request.
	EntryPoints []string          `json:"entry_points,omitempty"`
	PluginDeps  map[string]string `json:"plugin_deps,omitempty"`
	// TaskQueue is the queue new runs of this definition are claimed from. Empty or
	// omitted is the store's "unspecified" input (engine workflowDefTaskQueueParams):
	// a new row gets "default", and a redeploy keeps the row's current queue.
	// At most 255 UTF-16 code units, no NUL (validateUploadFields).
	TaskQueue string `json:"task_queue,omitempty"`
	// MaxHistoryLength is the per-run event cap, 0 for none, at most 2147483647.
	// Omitted writes 0, which is what every upload wrote before this field existed.
	MaxHistoryLength int `json:"max_history_length,omitempty"`
	// MaxMemoryMB is the requested guest linear-memory cap in MiB. Zero resets to the worker default.
	MaxMemoryMB int `json:"max_memory_mb,omitempty"`
	// EntryPointSchemas is the build's schema sidecar (<wasm>.schema.json), keyed by
	// entry point. Omitted stores none, as before. Each params must be readable by
	// the start-time validator, and the stored text must be within every dialect's
	// JSON column limits (validateUploadSchemas). It does not decide exposure.
	EntryPointSchemas map[string]engine.EntryPointSchema `json:"entry_point_schemas,omitempty"`
	// AllowMissingPlugins is the explicit override of the plugin-dependency check
	// (cleat#3600, owner D52): without it a definition naming a plugin that no worker
	// has ever registered is refused with 422. With it the deploy proceeds and the
	// missing names are logged at WARN. There is no such override on a library install.
	AllowMissingPlugins bool `json:"allow_missing_plugins,omitempty"`
	// AllowMissingCapabilities is the explicit override of the capability-admission check
	// (cleat#4946, design tier-capabilities.md §9.9): without it a definition whose module
	// requires a call.* id no worker in the pool has ever served is refused with 422. With it
	// the deploy proceeds, the missing ids are logged at WARN, and one append-only row is
	// written to admin.capability_admission_overrides. The docs spell this name exactly.
	// Until cleat#5318 the deploy body was decoded with decodeJSONBody, which does not
	// reject unknown fields, so a misspelt name silently meant false; it is now decoded
	// with decodeStrictJSONBody, so a misspelt name is a 400 that names it.
	AllowMissingCapabilities bool `json:"allow_missing_capabilities,omitempty"`
	// AllowNoEntryPoint is the explicit override of the entry-point check (cleat#5315): without
	// it a module whose cleat.metadata is readable but declares no entry point, and which exports
	// no handle_* function, is refused with 400, because a start that names no entry point cannot
	// run it. With it the deploy proceeds and the override is logged at WARN. It is not recorded:
	// there is no audit row for it. A module whose metadata cannot be read is never checked.
	AllowNoEntryPoint bool `json:"allow_no_entry_point,omitempty"`
}

// ---- HTTP API server ----

type apiServer struct {
	// store is the process-wide store, opened at startup against
	// engine.DefaultTenantUUID. It is NOT safe to serve authenticated requests
	// from: it is scoped to the default tenant, so every caller would read and
	// write that one tenant's data regardless of who they authenticated as.
	// Handlers must go through storeFor. See the storeFor doc comment.
	store             engine.WorkflowStore
	stateOrderMarkers sync.Map
	worker            *Worker
	maxBodySize       int64
	// maxDefinitionBodySize is --max-definition-body-size: the ceiling on POST /api/definitions, which carries a whole workflow component as
	// base64 inside JSON. 0 means the default, definitionMaxBodySize (cleat#4400).
	maxDefinitionBodySize int64
	db                    *sql.DB

	// guardedNoTenantTable is true on a MySQL worker: there is no admin.tenants row to lock, so the guarded routes answer 501 with no `detail` (D41). The zero value is false, so a
	// test server that does not set it takes the next refusal rather than skipping this one. It is the dialect test, not engine.NoTenantSuspensionMarker, which a counting decorator hides.
	//
	// guardedLockColocated is the core verdict of guardedLockVerdicts: this worker can take a tenant's admin.tenants row lock in the transaction that writes its schedules (not sharded,
	// not MySQL, and a store that implements engine.GuardedScheduleStore). Its zero value is false, which is a 501 `incarnation_lock_unavailable`, so a server that was never told
	// serves no guarded write. cancel-guarded and the schedule listing header read it too (cleat#3552 S5e-3, S5e-4).
	guardedNoTenantTable bool
	guardedLockColocated bool
	// acquireScheduleCoverage starts one listing request's observation of schedule coverage (cleat#3552 S5e-4): the
	// D-I gate behind plugin.ScheduleCoverage. Nil, the zero value, never marks X-Cleat-Schedules-Guarded.
	acquireScheduleCoverage func(context.Context) plugin.ScheduleCoverage

	// subjectVerifier verifies X-Cleat-Subject-Token (cleat#4514 S3). nil when the oauth-provider plugin is
	// not loaded and healthy, which the handlers answer 501.
	subjectVerifier subjectTokenVerifier

	// queryStateSearchWindow is how many of a tenant's most recent runs a published-state search examines
	// on a deployment that seals query_state (cleat#3775). 0 refuses that search, naming the flag.
	queryStateSearchWindow int

	// stateVersionWaiters counts the requests now parked in a min_state_version wait (cleat#4552), and stateVersionWaiterCap overrides how many may be (0 is the
	// constant maxStateVersionWaiters). Only a test sets the cap.
	stateVersionWaiters   atomic.Int64
	stateVersionWaiterCap int

	// promiseWaiters counts the requests now parked in a promise wait (cleat#4513), and promiseWaiterCap overrides how many may be (0 is the constant maxPromiseWaiters). A counter of
	// its own, not stateVersionWaiters, so neither kind of wait can starve the other. Only a test sets the cap.
	promiseWaiters   atomic.Int64
	promiseWaiterCap int

	// changeFeedWaiters counts the requests now parked in a change feed wait (cleat#4553 slice 4), and changeFeedWaiterCap overrides how many may be (0 is the
	// constant maxChangeFeedWaiters). A counter of its own, not promiseWaiters or stateVersionWaiters, so no kind of wait can starve another. Only a test sets the cap.
	changeFeedWaiters   atomic.Int64
	changeFeedWaiterCap int

	// libraryEntitlement is the one hook point for a per-tenant entitlement to install
	// a library (cleat#3540, D45). nil allows every tenant every library.
	libraryEntitlement libraryEntitlementCheck

	// pluginReg answers which plugin names are known to the deploy route's plugin-dependency
	// check and records an override (cleat#3600, D52). nil in production, where both use the
	// plugin-name registry in db; it exists so a test can supply them without registering a
	// real worker.
	pluginReg engine.PluginRegistryAccess

	// capabilityReg is the pool capability record the deploy gate reads and records an
	// override in (cleat#4946). nil in production, where capabilityRegistry() builds it from
	// db and the store factory's dialect; it exists so a test can inject a fake for the 501
	// and override-unwritable paths.
	capabilityReg engine.CapabilityRecordAccess

	// maxPriorityMagnitude mirrors --max-priority-magnitude and bounds the
	// `priority` field of a start request in either direction. 0 means the
	// operator set no bound. See engine.ValidatePriority for why the bound is
	// symmetric about the default rather than a floor of zero.
	maxPriorityMagnitude int

	// factory opens per-tenant stores. Every backend already implements the
	// tenant scoping this needs -- PostgreSQL sets cleat.tenant_id via
	// set_config so its RLS policies apply, SQL Server hands out a per-tenant
	// pool whose connector calls sp_set_session_context, and MySQL routes to a
	// per-tenant database. All three cache their pools, so opening a store per
	// request is a struct allocation and a map lookup, not a new connection.
	factory engine.StoreFactory

	// taskQueues is passed through to factory.OpenStore so a request-scoped
	// store polls the same queues as the process-wide one.
	taskQueues []string

	// keys serves POST/GET /api/keys and DELETE /api/keys/{key_id}: a tenant managing its own keys.
	// Nil answers 501. cleat#3552, B2c.
	keys tenantKeyManager

	// provisioner serves POST /api/admin/tenants and its confirm. Nil on a worker that cannot
	// provision (MySQL, which is single-tenant, and a sharded worker), where both routes answer 501.
	// cleat#3552.
	provisioner     tenantProvisioner
	adminQuota      adminQuotaStore
	tenantIsolation tenantIsolationMode
	// roleCreate is the dedicated PostgreSQL create/replay capability.
	roleCreate tenantRoleCreate

	// tenantCreationGuard refuses a tenant creation on a connection that is not subject to row-level
	// security, with 409. Nil on every dialect but PostgreSQL. cleat#3772, owner decision D82.
	tenantCreationGuard tenantCreationGuard

	// schema is the PostgreSQL schema holding this deployment's cleat tables, the worker's --schema. A
	// drop passes it to admin.drop_tenant, which refuses an empty one rather than resolve through search_path.
	schema string

	// readChangeFeedSwitch reads the change feed's database switch for the capabilities
	// route (cleat#4946). The route passes it to contract.BuildServed, which invokes it
	// lazily and only on an unsharded PostgreSQL worker. Production assigns
	// changeFeedSwitchReader(db, schema); a test assigns a fake and counts its calls.
	readChangeFeedSwitch func(context.Context) (bool, error)

	// requireAuth mirrors --require-auth. It decides what an unauthenticated
	// request means: with auth on, no tenant in context is a bug or a bypass
	// attempt and is refused; with auth off, there is only ever one tenant and
	// the default-tenant store is correct. See storeFor.
	requireAuth bool

	// run sets plugins to the worker's plugin discovery handler and spa to
	// the embedded web/dist handler. registerRoutes skips absent handlers.
	//
	// They are fields rather than registerRoutes parameters so that there is
	// one route table with one signature. The reason that matters is what this
	// pair of fields replaced: main() used to build its own mux inline and
	// registerRoutes was reached only from StartAPIServer, which nothing but
	// tests called. Two tables, one shipped and one tested, and the tested one
	// was the one with the instance and admin routes on it.
	plugins http.Handler
	spa     http.Handler

	// streamHub is the worker-local live tail for plugin stream chunks, shared
	// with the engines this worker builds. Nil when no worker is attached, in
	// which case /stream still serves event_history and says the tail is
	// absent rather than failing. cleat#1572.
	streamHub *engine.StreamHub

	// streamPollReaders counts readers currently following a run from
	// event_history rather than from the hub, and maxStreamPollReaders is what
	// they are counted against. cleat#1639.
	//
	// A SEPARATE BUDGET FROM --max-stream-readers, because the two bound
	// different resources and one number does not fit both. A hub subscriber
	// costs a buffer and a goroutine on this worker and no database work at
	// all; a poll reader costs no buffer and a steady query rate -- four round
	// trips per tick on PostgreSQL, of which one carries data. Sizing the
	// second against the first would either starve readers this worker could
	// serve for free or admit a query rate its database cannot take.
	//
	// Non-positive means unlimited, which is for tests rather than for a
	// worker -- the same convention, and the same reason, as NewStreamHub's.
	streamPollReaders    atomic.Int64
	maxStreamPollReaders int

	// streamPollInterval is the base gap between two reads of a followed run's
	// chunks. Zero means defaultStreamPollInterval.
	streamPollInterval time.Duration

	// streamStatusInterval is how often a followed run's STATUS is read, as
	// opposed to its chunks. Zero means streamHeartbeat, which is what the live
	// path's ticker already pays and is the reason there is no flag for it.
	//
	// It is a field rather than a constant because it bounds a real latency --
	// how long after a run ends WITHOUT a final chunk its readers are released
	// -- and a test that asserts that behaviour against a 15s constant takes
	// 15s to do it. A deployment that wants to differ can, but nothing here
	// argues it should.
	streamStatusInterval time.Duration
}

// errNoTenant is returned by storeFor when a request carries no authenticated
// tenant and the server is configured to require one.
var errNoTenant = errors.New("request has no authenticated tenant")

// storeFor returns a WorkflowStore scoped to the tenant that authenticated
// this request.
//
// This is the fix for the defect where callers authenticated per-tenant and
// were then all served from one hardcoded scope: apiServer.store is opened once
// at startup against engine.DefaultTenantUUID, so a handler using it directly
// reads and writes the default tenant's rows no matter who is calling. The real
// row-level security underneath is not bypassed by being defeated -- it is
// bypassed by being handed the wrong tenant, which it then enforces faithfully.
//
// Failure is closed. When --require-auth is on, a request that reached a
// handler without a tenant in its context does not fall back to the default
// tenant; it is refused. The fallback is what the bug was.
//
// When --require-auth is off there is no tenant to scope to and only one tenant
// exists, so the process-wide store is returned deliberately. That is the single
// documented path to the default scope, rather than the previous situation where
// every handler took it silently.
func (s *apiServer) storeFor(r *http.Request) (engine.WorkflowStore, error) {
	tid, ok := auth.TenantIDFromContext(r.Context())
	if !ok {
		if s.requireAuth {
			return nil, errNoTenant
		}
		return s.store, nil
	}

	// A tenant is present but nothing can scope to it. Refusing is the only
	// safe answer: returning s.store here would serve one tenant's request
	// from another tenant's data, which is the exact defect this function
	// exists to close.
	if s.factory == nil {
		return nil, fmt.Errorf("no store factory configured, cannot scope request to tenant %s", tid)
	}
	return s.openTenantStore(r, tid.String())
}

// openTenantStore opens a store scoped to tenant, and arranges for its lease to
// be released when the request ends.
//
// The tenant is a PARAMETER rather than read from the request context, and that
// is the whole point of the function existing separately from storeFor. cleat's
// operator credential has no tenant, and cleat#2169's tenant-named admin routes
// open a store for a tenant the caller is *not* -- so the tenant has to be
// passed in. What those routes must not do is scope by the caller as well, so
// nothing else about the request is consulted here, and the caller's own tenant
// is deliberately not merged in or checked.
//
// What makes that safe — rather than a cross-tenant read — is that the scope IS
// the authorization: a workflow the named tenant does not own is simply not
// visible, GetWorkflowByID returns nil, and the caller gets a 404.
//
// THAT IS THREE SEPARATE CLAIMS, one per dialect, and they are enforced by three
// different mechanisms rather than by one property this package can assume:
//
//	PostgreSQL  row-level security, with cleat.tenant_id set per transaction
//	            (engine/db.go's setRLSOnTx)
//	MySQL       no RLS at all — the tenant's rows live in a different physical
//	            database, so pointing the pool at it IS the scoping. The name is
//	            built by engine/mysql_store.go's MySQLTenantDatabaseName, and
//	            that file's OpenIsolatedStore comment is where the hazard is
//	            stated: a bare pool on the base DSN "silently reaches a database
//	            with none of the tenant's rows"
//	            (cleat#2009 is the time exactly that shipped)
//	SQL Server  SESSION_CONTEXT set per transaction, read by the shipped
//	            tenant-filter predicates
//	            (TestEveryShippedTenantPolicyExistsInTheBuiltDatabase)
//
// Each is established for the store's OWN reads, so every query below this point
// carries it; the engine's per-dialect isolation suites are where the enforcement
// itself is asserted, and this comment is deliberately not a substitute for
// them. What this package contributes is only that it names a tenant and does not
// also scope by the caller — which is the one way these routes could have been
// wrong.
func (s *apiServer) openTenantStore(r *http.Request, tenant string) (engine.WorkflowStore, error) {
	st, lease, err := s.factory.OpenStore(r.Context(), tenant, s.taskQueues...)
	if err != nil {
		return nil, fmt.Errorf("open store for tenant %s: %w", tenant, err)
	}
	// THE LEASE IS RELEASED WHEN THE REQUEST ENDS, not when this returns.
	//
	// On MySQL and SQL Server that closer holds the tenant's connection pool
	// open against the reaper (engine.TenantPoolReaper), and the handler is
	// about to use the store. Releasing here would leave it unleased for the
	// whole request; releasing in the caller would mean a release at each of
	// the thirty-odd scopedStore call sites, which is exactly the kind of
	// bookkeeping scopedStore exists so that nobody has to remember.
	//
	// net/http cancels the request context when ServeHTTP returns (or when the
	// client disconnects first), so AfterFunc gives request scope exactly, in
	// one place, and cannot be forgotten at a call site.
	context.AfterFunc(r.Context(), func() { _ = lease.Close() })
	return st, nil
}

// tenantFor returns the tenant ID a request's writes should be attributed to:
// the authenticated tenant when there is one, and the default tenant otherwise
// (which storeFor only permits when --require-auth is off).
//
// Handlers that pass a tenant to the store as a *value* need this rather than
// storeFor alone. Scoping the store is not sufficient for those: StartNewRun
// takes a tenantID argument, so a scoped store still writes wherever that
// argument says.
func (s *apiServer) tenantFor(r *http.Request) string {
	if tid, ok := auth.TenantIDFromContext(r.Context()); ok {
		return tid.String()
	}
	return engine.DefaultTenantUUID
}

// scopedStore resolves the request's tenant-scoped store and writes the error
// response itself when it cannot, returning ok=false. Handlers use this so the
// refusal is uniform and cannot be forgotten at an individual call site.
//
// The status codes distinguish the two failures: a missing tenant is the
// caller's problem (401), while a factory that cannot open a store for a tenant
// that did authenticate is the server's (500).
func (s *apiServer) scopedStore(w http.ResponseWriter, r *http.Request) (engine.WorkflowStore, bool) {
	st, err := s.storeFor(r)
	if err != nil {
		if errors.Is(err, errNoTenant) {
			s.writeError(w, http.StatusUnauthorized, "authentication required")
			return nil, false
		}
		s.writeStoreError(w, r, err)
		return nil, false
	}
	return st, true
}

func (s *apiServer) writeJSON(w http.ResponseWriter, status int, v any) {
	// THE CHOKE POINT FOR OBSERVABILITY. An event record leaves the worker only
	// through here, so redacting its type here covers a handler nobody has
	// written yet. The data-plane types (WorkflowInstance and friends) are
	// deliberately NOT in this switch: a tenant reading its own workflow's status
	// and result gets what the workflow produced (cleat#3581, D49-1a). A caller
	// that wants those redacted asks for it, see wantsRedaction.
	switch t := v.(type) {
	case []engine.EventRecord:
		v = eventRecordWiresFrom(engine.RedactEventRecordsForEgress(t))
	case engine.EventRecord:
		v = eventRecordWireFrom(engine.RedactEventRecordForEgress(t))
	case *engine.EventRecord:
		if t != nil {
			v = eventRecordWireFrom(engine.RedactEventRecordForEgress(*t))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// wantsRedaction reports whether the caller asked for the redacted view of a
// data-plane read, with ?redact=true. The dashboard does, because it is a place
// people look at what happened; a programmatic caller such as a service reading
// a workflow's result does not, and gets the data as stored.
//
// The flag can only ADD redaction. Absent, empty, "false" or anything but the
// exact word "true" is the data-plane default, so no value of it can be used to
// unredact an observability route: those do not read it at all.
func wantsRedaction(r *http.Request) bool { return r.URL.Query().Get("redact") == "true" }

// writeWorkflow writes one workflow instance, redacted when the caller asked.
func (s *apiServer) writeWorkflow(w http.ResponseWriter, r *http.Request, wf *engine.WorkflowInstance) {
	if wf != nil && wantsRedaction(r) {
		red := engine.RedactWorkflowInstanceForEgress(*wf)
		wf = &red
	}
	if wf == nil {
		s.writeJSON(w, 200, nil)
		return
	}
	s.writeJSON(w, 200, workflowInstanceWireFrom(*wf))
}

// writeWorkflows is writeWorkflow for a list.
func (s *apiServer) writeWorkflows(w http.ResponseWriter, r *http.Request, workflows []engine.WorkflowInstance) {
	if s.listedStateFits(w, workflows) {
		s.writeJSON(w, 200, workflowInstanceWiresFrom(workflows, wantsRedaction(r)))
	}
}

func (s *apiServer) listedStateFits(w http.ResponseWriter, workflows []engine.WorkflowInstance) bool {
	// cleat#4541: a listing that carries published state is bounded in bytes, not only in rows, because one
	// run's state can be megabytes. Refused rather than cut short, so a short page never reads as the end.
	if n := listedStateBytes(workflows); n > maxListedStateBytes {
		s.writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf(
			"this page carries %d bytes of published state, over the %d-byte limit on one response; ask for fewer runs with limit, or fewer keys with state_keys",
			n, maxListedStateBytes))
		return false
	}
	return true
}

// queryValueFor returns a published query value, redacted when the caller asked.
func queryValueFor(r *http.Request, value string) string {
	if wantsRedaction(r) {
		return engine.Redact(value)
	}
	return value
}

func (s *apiServer) writeError(w http.ResponseWriter, status int, msg string) {
	s.writeJSON(w, status, map[string]string{"error": msg})
}

// signalReplyBody is the body for a signal the store ACCEPTED (cleat#4340). It says "delivered" unless the target is a run that is settled but can be reopened under the same id (failed,
// terminated, dead_lettered: engine.IsRedrivableStatus): for those the signal is stored and the run reads it only if an operator retries or re-replays it, so claiming "delivered" would be a claim
// about something that has not happened. Same 200 and the same `status` key, so a client that only checks the code is unaffected; a client that reads `status` is told the truth, and `run_status` names
// the run's state.
//
// The lookup is ADVISORY and never an error: the store has already accepted the signal, so a failed or empty read falls back to the plain body rather than turning a stored signal into a failure. It
// reports the run's status at the moment of the reply, which can have moved since (a retry in between makes "stored" conservative, never wrong in the other direction).
func (s *apiServer) signalReplyBody(ctx context.Context, st engine.WorkflowStore, id string) map[string]any {
	wf, err := st.GetWorkflowByID(ctx, id)
	if err != nil || wf == nil || !engine.IsRedrivableStatus(wf.Status) {
		return map[string]any{"status": "delivered"}
	}
	return map[string]any{
		"status":     "stored",
		"run_status": wf.Status,
		"detail":     "stored; this run reads it only if it is retried or re-replayed",
	}
}

// writeSignalNotOpen answers a signal sent to a run that is no longer open with 409 and says what the caller needs: that it is the run's STATE that refuses, which state, and, for a run that
// continued as new, which run is the current one (cleat#4340). It reports whether err was that error.
//
// 409 and not 404 or 410: the run exists and the caller may see it, so "not found" would be a lie and would be indistinguishable from the foreign-tenant case that must stay one answer; the
// request is not at fault but the target's state is, which is what Conflict means. The body keeps the `error` key every other error response carries and adds fields a client can switch on.
// `continued_to` is omitted when the run simply finished, and is the END of the chain as of now when it continued, because a client holding the first run of a long chain would otherwise be
// refused once per link.
func (s *apiServer) writeSignalNotOpen(w http.ResponseWriter, err error) bool {
	var ne *engine.WorkflowNotOpenError
	if !errors.As(err, &ne) {
		return false
	}
	body := map[string]string{"error": ne.Error(), "detail": "workflow_not_open", "status": ne.Status}
	if ne.ContinuedTo != "" {
		body["continued_to"] = ne.ContinuedTo
	}
	s.writeJSON(w, http.StatusConflict, body)
	return true
}

// bodyTooLargeConfigured and bodyTooLargeFixed write the 413 for an oversized
// request body, naming the limit that was exceeded and which knob moves it.
//
// Both said only "request body too large" until cleat#1332. TWO different
// ceilings are in play on this server -- the configurable --max-body-size and
// the fixed signalMaxBodySize -- and a caller could not tell from the response
// which one it had hit, what its value was, or whether anything they control
// would change it. The worst case is not the missing number: it is an operator
// who raises --max-body-size, still gets 413 from /signal, and has no reason
// to suspect that endpoint does not use the flag.
//
// Two functions rather than one taking a description, so the choice of limit
// and the sentence describing it cannot drift apart at a call site. Getting
// that pairing wrong would be worse than saying nothing, because a caller who
// learns the body names the knob will believe it.
// bodyLimit is a request-body ceiling together with the sentence that tells a
// client how to change it.
//
// A type rather than an int64 because the second half is the part that makes a
// 413 actionable -- cleat#1332 -- and there are three different answers: a
// flag, a constant that the flag deliberately does not move, and the
// definition upload's own ceiling. A bare number in the message leaves the
// caller to guess which knob applies.
type bodyLimit struct {
	max int64
	// help completes "request body too large: the limit is N bytes, <help>".
	help string
}

// definitionMaxBodySize is the DEFAULT ceiling on a workflow definition upload, moved by --max-definition-body-size (cleat#4400).
//
// Named because cleat#1332's message has to name the thing that sets the limit, and this was an inline 10*1024*1024 with no name anywhere -- not in
// the flags, not in the docs, and not in the 400 it used to produce. It was a fixed 10 MiB until cleat#4400: a built Python component is about
// 19.5 MB and the body carries it as base64 inside JSON (wasm_bytes_base64, about a third larger), so a Python workflow could not be deployed through
// POST /api/definitions at all.
const definitionMaxBodySize int64 = 64 * 1024 * 1024

// terminateMaxBodySize is the ceiling on a dead-letter terminate's reason.
// Also previously an unnamed inline literal (int64(1<<10)).
const terminateMaxBodySize int64 = 1 << 10

func (s *apiServer) configuredBodyLimit() bodyLimit {
	return bodyLimit{s.maxBodySize, "set by --max-body-size"}
}

func signalBodyLimit() bodyLimit {
	return bodyLimit{int64(signalMaxBodySize), "fixed for the signal, cancel and " +
		"update endpoints and not changed by --max-body-size"}
}

// definitionBodyLimit is the ceiling on a definition upload: --max-definition-body-size, or the default when it was not set (a test server, or
// a flag of zero). It is NOT moved by --max-body-size, which is the 1 MiB ceiling of the ordinary endpoints, and the 413 says which flag does.
func (s *apiServer) definitionBodyLimit() bodyLimit {
	max := s.maxDefinitionBodySize
	if max <= 0 {
		max = definitionMaxBodySize
	}
	return bodyLimit{max, "set by --max-definition-body-size for the definition upload endpoint and " +
		"not changed by --max-body-size"}
}

func terminateBodyLimit() bodyLimit {
	return bodyLimit{terminateMaxBodySize, "fixed for the dead-letter terminate endpoint and " +
		"not changed by --max-body-size"}
}

// decodeJSONBody bounds the request body, decodes it into dst, and writes the
// response itself when either fails. It reports whether the caller should
// carry on.
//
// ONE FUNCTION BECAUSE SIXTEEN COPIES DRIFTED. Every handler bounded its body
// and then hand-wrote the translation from *http.MaxBytesError to a status.
// Seven of the sixteen never wrote the *http.MaxBytesError arm at all, so an
// oversized body came back as
//
//	400 {"error":"invalid JSON: http: request body too large"}
//
// -- a status saying the body was malformed, on a body that was never read,
// with the real reason buried in a string asserting the opposite. Among the
// seven was the WASM upload, which is the most legitimate 413 in the API and
// which additionally said "body too large" under a 400, contradicting itself
// in one response. cleat#1338.
//
// Seven more copies of the arm would have left the eighth handler free to make
// the same omission. TestEveryBoundedBodyGoesThroughTheHelper fails if a
// MaxBytesReader call appears outside this function.
func (s *apiServer) decodeJSONBody(w http.ResponseWriter, r *http.Request, lim bodyLimit, dst any) bool {
	return s.decodeBody(w, r, lim, dst, bodyDecodeOpts{})
}

// decodeOptionalJSONBody is decodeJSONBody where an EMPTY body is a supported
// call rather than a malformed one.
//
// Only the dead-letter terminate needs it: a terminate with no reason is
// legitimate and TestHandleDeadLetterTerminate_NoBody has asserted 200 for a
// nil body since before that handler had any error handling at all. http.NoBody
// decodes to exactly io.EOF; a TRUNCATED body is io.ErrUnexpectedEOF, which
// errors.Is(err, io.EOF) does not match -- cleat#1337 turns on those two being
// distinguishable, so the carve-out is for io.EOF only and stays that way.
func (s *apiServer) decodeOptionalJSONBody(w http.ResponseWriter, r *http.Request, lim bodyLimit, dst any) bool {
	return s.decodeBody(w, r, lim, dst, bodyDecodeOpts{allowEmpty: true})
}

// decodeStrictJSONBody is decodeJSONBody that also refuses an unknown field and
// anything after the JSON object.
//
// Only the deploy route (handleCreateDefinition) uses it, and it must stay that
// way until another route's clients have been audited: cleat#5318. A deploy body
// carries two safety overrides (allow_missing_plugins, allow_missing_capabilities)
// that default to false, so a misspelt override name decoded cleanly as false and
// the caller saw a refusal that contradicted their request. Here it is a 400 that
// names the field, and nothing has been stored.
//
// It is a mode of decodeBody rather than a second function because the body bound
// and its 413 translation live in decodeBody alone
// (TestEveryBoundedBodyGoesThroughTheHelper).
func (s *apiServer) decodeStrictJSONBody(w http.ResponseWriter, r *http.Request, lim bodyLimit, dst any) bool {
	return s.decodeBody(w, r, lim, dst, bodyDecodeOpts{strict: true})
}

// bodyDecodeOpts selects what decodeBody accepts beyond the default. Two bools
// would be indistinguishable at a call site.
type bodyDecodeOpts struct {
	// allowEmpty makes an empty body (io.EOF) a success.
	allowEmpty bool
	// strict refuses an unknown field and any data after the first JSON value.
	strict bool
}

// readBody bounds the request body and returns it unparsed, writing the
// response itself when the bound is exceeded.
//
// For the one endpoint that takes an opaque payload rather than JSON. It
// shares the bound and the 413 translation with decodeJSONBody and nothing
// else -- parsing that body would change what the signal carries.
func (s *apiServer) readBody(w http.ResponseWriter, r *http.Request, lim bodyLimit) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	r.Body = http.MaxBytesReader(w, r.Body, lim.max)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(
				"request body too large: the limit is %d bytes, %s", lim.max, lim.help))
			return nil, false
		}
		s.writeError(w, 400, "failed to read request body")
		return nil, false
	}
	return body, true
}

func (s *apiServer) decodeBody(w http.ResponseWriter, r *http.Request, lim bodyLimit, dst any, opts bodyDecodeOpts) bool {
	if r.Body == nil {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, lim.max)
	dec := json.NewDecoder(r.Body)
	if opts.strict {
		dec.DisallowUnknownFields()
	}
	err := dec.Decode(dst)
	if err == nil && opts.strict {
		// The same check the drained routes make (decodeCancelGuarded): a second
		// value after the object is not part of the request. Token skips trailing
		// whitespace and answers io.EOF for it. A limit reached inside that
		// whitespace surfaces here, as *http.MaxBytesError, and takes the 413 arm.
		if _, terr := dec.Token(); !errors.Is(terr, io.EOF) {
			err = terr
			if terr == nil || !errors.As(terr, new(*http.MaxBytesError)) {
				err = errors.New("unexpected data after the request object")
			}
		}
	}
	switch {
	case err == nil:
		return true
	case opts.allowEmpty && errors.Is(err, io.EOF):
		return true
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		s.writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(
			"request body too large: the limit is %d bytes, %s", lim.max, lim.help))
		return false
	}
	s.writeError(w, 400, "invalid JSON: "+err.Error())
	return false
}

// unhealthyPlugins returns, by plugin name, the message of every plugin whose Health() last reported
// a problem. It reads a cache: /healthz is unauthenticated and polled by every kubelet and load
// balancer, and Health() is the plugin's own code (pagerdutyalert's runs a cross-tenant SELECT), so
// running it per request would let an anonymous caller drive database load and tie /healthz latency to
// the plugin pool. pluginHealthLoop fills the cache off the request path. cleat#2168.
func (w *Worker) unhealthyPlugins() map[string]string {
	p := w.pluginHealth.Load()
	if p == nil {
		return nil
	}
	return *p
}

const pluginHealthInterval = 10 * time.Second

// pluginHealthCallTimeout is a variable so a test can shorten it.
var pluginHealthCallTimeout = 5 * time.Second

// refreshPluginHealth asks every plugin that implements plugin.HasHealth, and stores the answer.
// A plugin whose Init failed (!Healthy) is not asked: its state is not one Health() can describe,
// and it is already reported through Error. A call that does not answer within
// pluginHealthCallTimeout, or whose previous call is still running, is UNKNOWN: it keeps the last
// answer rather than degrading the worker on a slow answer or leaking a goroutine per tick.
func (w *Worker) refreshPluginHealth() {
	out := map[string]string{}
	prev := w.pluginHealth.Load()
	for _, lp := range w.plugList {
		if lp == nil || lp.Plugin == nil || !lp.Healthy {
			continue
		}
		h, ok := lp.Plugin.(plugin.HasHealth)
		if !ok {
			continue
		}
		name := lp.Plugin.Info().Name
		answered, err := w.callPluginHealth(name, h)
		switch {
		case !answered:
			if prev != nil {
				if msg, had := (*prev)[name]; had {
					out[name] = msg
				}
			}
		case err != nil:
			out[name] = err.Error()
		}
	}
	w.pluginHealth.Store(&out)
}

// callPluginHealth runs h.Health() on its own goroutine so a hung one cannot stall the refresh.
func (w *Worker) callPluginHealth(name string, h plugin.HasHealth) (answered bool, err error) {
	if _, running := w.pluginHealthRunning.LoadOrStore(name, struct{}{}); running {
		return false, nil
	}
	res := make(chan error, 1)
	go func() {
		defer w.pluginHealthRunning.Delete(name)
		plugin.RecoverGoroutine(name, nil, func() { res <- h.Health() })
	}()
	select {
	case err := <-res:
		return true, err
	case <-time.After(pluginHealthCallTimeout):
		w.logger.WarnContext(w.ctx, "plugin Health() did not answer in time; keeping its last reported state",
			"worker_id", w.id, "plugin", name, "timeout", pluginHealthCallTimeout)
		return false, nil
	}
}

// pluginHealthLoop refreshes the cache every pluginHealthInterval, starting immediately.
func (w *Worker) pluginHealthLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("plugin_health", pluginHealthInterval)
	w.refreshPluginHealth()
	w.healthTracker.recordRun("plugin_health")
	ticker := time.NewTicker(pluginHealthInterval)
	defer ticker.Stop()
	for {
		select {
		case <-w.getLoopCtx("plugin_health").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("plugin_health")
			w.refreshPluginHealth()
		}
	}
}

// handleDrain handles POST and GET /api/admin/drain for graceful worker drain.
//
// A method walk: the operations behind the one registration are told apart by
// method alone, and a method with no operation is the 405 the switch's default
// arm wrote (with no Allow header, as before).
func (s *apiServer) handleDrain(w http.ResponseWriter, r *http.Request) {
	s.walkMethod(drainRoute, w, r)
}

// handleDrainStart initiates a worker drain. It requires an operator credential (cleat#5297): a drain stops
// the whole worker taking work, so a tenant key is refused with 403 before anything is touched.
func (s *apiServer) handleDrainStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireWorkerOperator(w, r) {
		return
	}
	s.worker.draining.Store(true)

	count := 0
	s.worker.inflight.Range(func(_, _ any) bool {
		count++
		return true
	})

	s.writeJSON(w, 202, DrainStatusWire{
		Draining: true,
		InFlight: count,
	})
}

// handleDrainStatus returns the current drain status.
func (s *apiServer) handleDrainStatus(w http.ResponseWriter, r *http.Request) {
	draining := s.worker.draining.Load()

	count := 0
	s.worker.inflight.Range(func(_, _ any) bool {
		count++
		return true
	})

	resp := DrainStatusWire{
		Draining: draining,
		InFlight: count,
	}

	// READ-ONLY. This used to close the drain channel and cancel the worker when the drain was done, so a
	// drain only completed if something polled it, and a monitor polling the status stopped a worker that
	// had been asked to drain (cleat#2285). The dispatch loop and gracefulShutdown complete the drain now.
	if draining && count == 0 {
		resp.Complete = true
	}

	s.writeJSON(w, 200, resp)
}

// handleWorkflowsList handles GET /api/workflows (without trailing path).
func (s *apiServer) handleWorkflowsList(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, 405, "method not allowed")
		return
	}
	q := r.URL.Query()
	filter := engine.WorkflowFilter{
		Status:        q.Get("status"),
		InputContains: q.Get("input_contains"),
		// result_contains is the counterpart to input_contains. Both are
		// unindexed payload scans; `search` no longer covers them, so the
		// expensive question is now asked explicitly instead of being hidden
		// inside the cheap one.
		ResultContains: q.Get("result_contains"),
		ErrorContains:  q.Get("error_contains"),
		Search:         q.Get("search"),
		DefName:        q.Get("def_name"),
		ErrorCode:      q.Get("error_code"),
		IDPrefix:       q.Get("id_prefix"),
		// cleat#1172 measured this parameter being ACCEPTED and IGNORED:
		// `?concurrency_key=NONSENSE-XYZ` returned the same rows as the real
		// key and as no filter at all. A parameter that is read and discarded
		// is worse than one that 400s, because the caller reads the result as
		// an answer.
		ConcurrencyKey: q.Get("concurrency_key"),
	}

	// cleat#3775: find a run by what it published. Refused, not ignored, when it cannot be honoured.
	stateParams, stateErr := stateListParamsFromQuery(q)
	if stateErr != nil {
		s.writeError(w, 400, stateErr.Error())
		return
	}
	filter.QueryState = stateParams.Equal
	// cleat#4541: the operators, and the state each item carries.
	filter.QueryStateNe = stateParams.Ne
	filter.QueryStateIn = stateParams.In
	filter.QueryStateNotIn = stateParams.NotIn
	filter.IncludeState = stateParams.IncludeState
	filter.StateKeys = stateParams.StateKeys
	if filter.IncludeState {
		// The store stops scanning at the run that passes the bound, so the page is refused without being
		// read into memory first (writeWorkflows keeps the same bound over the response as a second check).
		filter.MaxStateBytes = maxListedStateBytes
	}

	// Paging, mirroring handleGetInstanceEvents: both parameters read from the
	// query, a server ceiling applied rather than assumed, and the total sent
	// as a header.
	//
	// Before this, Limit was hard-coded to 100 and Offset was never read, so a
	// tenant with more than 100 workflows saw 100 of them and nothing in the
	// response distinguished that from having exactly 100 (cleat#1182). A cap
	// pretending to be a default is worse than a small cap.
	filter.Limit = 100
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		filter.Limit = v
	}
	if filter.Limit > 1000 {
		filter.Limit = 1000
	}
	if v, err := strconv.Atoi(q.Get("offset")); err == nil && v >= 0 {
		filter.Offset = v
	}

	// cleat#4541 part b: the order, its direction, and a keyset position. Refused, not ignored, when it cannot be
	// honoured by the selected store.
	var tenantKey string
	if tid, ok := auth.TenantIDFromContext(r.Context()); ok {
		tenantKey = tid.String()
	}
	orderParams, orderErr := listOrderParamsFromQuery(q, tenantKey)
	if orderErr != nil {
		s.writeError(w, 400, orderErr.Error())
		return
	}
	filter.OrderBy = engine.ListOrderCreatedAt
	filter.OrderState = orderParams.StateKey
	filter.OrderAsc = orderParams.Asc
	filter.After = orderParams.After

	// A malformed time is refused rather than ignored. Dropping it would widen
	// the window silently, which for a time-bounded query means returning rows
	// the caller asked not to see.
	for _, tf := range []struct {
		param string
		dst   *time.Time
	}{
		{"started_after", &filter.StartedAfter},
		{"started_before", &filter.StartedBefore},
	} {
		raw := q.Get(tf.param)
		if raw == "" {
			continue
		}
		t, tErr := time.Parse(time.RFC3339, raw)
		if tErr != nil {
			s.writeError(w, 400, fmt.Sprintf("%s must be RFC3339, e.g. 2026-09-10T14:00:00Z: %v", tf.param, tErr))
			return
		}
		*tf.dst = t
	}

	// cleat#3009: the exclusion is applied BY THE QUERY, before the count and the
	// page, so both are computed over the same rows. The 2b workaround filtered
	// the fetched page instead, which is why pages came back short and the total
	// was approximate.
	internalNames, ierr := s.internalDefinitionNames(r.Context(), st)
	if ierr != nil {
		// Fail closed: an unreadable definition set cannot be excluded, and an
		// unfiltered list would show every internal run. 503 and a log line, as
		// every other access check answers (cleat#3785); it was a 500 carrying
		// the driver's text.
		s.writeAccessCheckUnavailable(w, r, "which definitions are internal", ierr)
		return
	}
	filter.ExcludeDefNames = internalNames

	if filter.OrderState != "" {
		s.listByPublishedState(w, r, st, filter, orderParams, tenantKey)
		return
	}

	// cleat#3775 part 2: where query_state is ciphertext the database cannot match it, so the worker does.
	if s.searchSealedQueryState(w, r, st, filter, orderParams.RawCursor) {
		return
	}

	total, err := st.CountWorkflows(r.Context(), filter)
	if err != nil {
		s.writeListWorkflowsError(w, r, err)
		return
	}
	workflows, err := st.ListWorkflows(r.Context(), filter)
	if err != nil {
		s.writeListWorkflowsError(w, r, err)
		return
	}
	// cleat#1986 slice 2b, moved into the query by cleat#3009: the internal
	// exclusion is now a filter (filter.ExcludeDefNames above), so it is applied
	// before offset and limit rather than to the page this handler fetched. Both
	// the count and the rows therefore see the same set, and X-Total-Count is
	// exact again.
	// Header rather than an envelope: the body stays a bare array, so no
	// existing caller breaks. handleGetInstanceEvents established this shape.
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	if workflows == nil {
		workflows = []engine.WorkflowInstance{}
	}
	if orderParams.Wanted && len(workflows) > 0 && len(workflows) >= filter.Limit {
		w.Header().Set(hdrNextCursor, nextListCursor(q, tenantKey, orderParams.Asc, workflows[len(workflows)-1]))
	}
	s.writeWorkflows(w, r, workflows)
}

// writeListWorkflowsError answers a failed listing. A published-state filter on a worker that seals
// query_state is the caller asking for something this deployment cannot do, which is 422 and says which
// flag (cleat#3775); a refusal as a 500 would read as a fault to retry. Everything else is the 500 it was.
func (s *apiServer) writeListWorkflowsError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, engine.ErrQueryStateFilterUnavailableUnderEncryption):
		s.writeError(w, http.StatusUnprocessableEntity, engine.ErrQueryStateFilterUnavailableUnderEncryption.Error())
	case errors.As(err, new(*engine.ListedStateTooLargeError)):
		s.writeError(w, http.StatusUnprocessableEntity, listedStateTooLargeMessage(err))
	case errors.Is(err, engine.ErrListOrderUnsupported), errors.Is(err, engine.ErrListCursorWithOffset):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, engine.ErrQueryStateWindowOrder):
		s.writeError(w, http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, engine.ErrQueryStateFilterTooManyValues), errors.Is(err, engine.ErrQueryStateFilterEmptySet):
		s.writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, engine.ErrQueryStateFilterTooManyPairs):
		s.writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.writeStoreError(w, r, err)
	}
}

// handleWorkflows routes /api/workflows/* requests.
//
// The arms are the operations of workflowsSubtreeRoute, matched in declaration
// order -- which is why "changes" is offered before the {id} catch-all, and
// promises/{p} before promises/{p}/resolve|reject. An empty remainder delegates
// to the list handler, the same delegation the mux makes for /api/workflows.
func (s *apiServer) handleWorkflows(w http.ResponseWriter, r *http.Request) {
	parts, ok := routeSegments(r, workflowsSubtreeRoute.pattern)
	if !ok {
		s.writeError(w, 404, "not found")
		return
	}
	if len(parts) == 0 {
		s.handleWorkflowsList(w, r)
		return
	}
	s.walkFamily(workflowsSubtreeRoute, w, r, parts, nil)
}

func (s *apiServer) handleGetWorkflow(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	// min_state_version (cleat#4552): wait until the run's published state is at least that new, then answer as always.
	waitedVersion, haveWaited, ok := s.awaitStateVersion(w, r, st, id)
	if !ok {
		return
	}
	// Check if this is a query state request.
	if key := r.URL.Query().Get("key"); key != "" {
		// The version is read BEFORE the state it is reported beside, so it can only be older than the state, never newer.
		version, haveVersion := waitedVersion, haveWaited
		if !haveVersion {
			version, haveVersion = s.currentStateVersion(r.Context(), st, id)
		}
		value, err := st.GetQueryState(r.Context(), id, key)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		s.writeStateReply(w, &QueryStateKeyWire{Key: key, Value: queryValueFor(r, value)}, version, haveVersion)
		return
	}

	// Return full workflow info.
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}
	s.writeWorkflow(w, r, wf)
}

// handleGetTerminalRun serves GET /api/workflows/:id/terminal -- the last run
// in this id's ContinueAsNew chain AS OF NOW. cleat#887.
//
// The run it returns may still be 'running' with an empty result: "terminal"
// names the end of the chain, not a terminal status, and while the workflow is
// working the last recorded link is the one executing. A client must poll on
// `status` rather than assume a 200 carries an outcome. This comment said
// otherwise until #904, and a test believed it.
//
// A SEPARATE route rather than a `?follow=1` on the handler above. Both were on
// the table; the sub-resource wins because the existing URL keeps returning
// exactly the row it names. Four call sites and the admin dashboard read
// through GetWorkflowByID, and a query parameter that changes which row comes
// back is the same hazard as making the follow implicit -- it just moves the
// surprise from "always" to "whenever someone sets the flag".
//
// A workflow that never continued is its own terminal run, so this is not an
// error case for the overwhelming majority of ids -- it returns the same row
// the plain GET does.
func (s *apiServer) handleGetTerminalRun(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	wf, err := st.GetTerminalRun(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}
	s.writeWorkflow(w, r, wf)
}

func (s *apiServer) handleStartWorkflow(w http.ResponseWriter, r *http.Request, name string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.worker.draining.Load() {
		s.writeError(w, 503, "worker is draining; cannot accept new workflows")
		return
	}
	if s.worker.memoryController != nil && !s.worker.memoryController.CanAcceptAPIWorkflows() {
		s.writeError(w, 503, "worker is under memory pressure; cannot accept new workflows")
		return
	}
	if s.worker.maxQueued > 0 {
		depth, err := s.worker.store.QueueDepth(r.Context())
		if err == nil && depth >= int64(s.worker.maxQueued) {
			s.writeError(w, 503, fmt.Sprintf("queue full (%d ready, max %d); retry later", depth, s.worker.maxQueued))
			return
		}
		_ = err
	}

	var input struct {
		Input          json.RawMessage `json:"input"`
		EntryPoint     string          `json:"entry_point"`
		ConcurrencyKey string          `json:"concurrency_key"`
		TenantID       string          `json:"tenant_id"`
		Namespace      string          `json:"namespace"` // deprecated; use tenant_id
		Priority       int             `json:"priority"`

		// Per-run limit overrides (cleat#1187). Each is clamped to this
		// tenant's setting and then to the operator's flag, so a value larger
		// than either is honoured only up to the smaller -- a run may tighten
		// its own bounds and never widen them.
		//
		// Milliseconds, matching tenant_settings' columns and the units the
		// guest APIs already speak. Zero or absent means no override.
		WasmInstanceTimeoutMs  int64 `json:"wasm_instance_timeout_ms"`
		WasmWallClockCeilingMs int64 `json:"wasm_wall_clock_ceiling_ms"`
		HostRetryBudgetMs      int64 `json:"host_retry_budget_ms"`

		// MaxWorkflowDurationMs bounds the WHOLE execution rather than one
		// invocation, which is what separates it from the three above
		// (cleat#1117). Same clamping rule, same units.
		MaxWorkflowDurationMs int64 `json:"max_workflow_duration_ms"`
	}
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &input) {
		return
	}
	if input.Input == nil {
		input.Input = json.RawMessage("{}")
	}

	// Before the tenant is resolved and before any database work, because this
	// is a pure check on the body: an out-of-range priority is wrong whether or
	// not the workflow exists, and validating it after ListVersions would
	// answer such a request with 404 for a name that is also unknown. Refused
	// rather than clamped -- see engine.ValidatePriority.
	if err := engine.ValidatePriority(input.Priority, s.maxPriorityMagnitude); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}

	// Resolve tenant_id: prefer tenant_id, fall back to deprecated namespace.
	//
	// The authenticated tenant is authoritative and overrides both. Before this,
	// tenantID came from the request body unchecked, so any authenticated caller
	// could start a workflow in any tenant by naming it in the JSON -- a
	// cross-tenant *write*, which scoping the store alone does not close because
	// StartNewRun takes the tenant as an argument.
	//
	// A body value that disagrees is refused rather than quietly overridden: a
	// caller that asked for another tenant has either misconfigured something or
	// is probing, and silently writing somewhere other than where they asked is
	// its own bug. When auth is off there is no authenticated tenant to compare
	// against and the body value stands, which is how single-tenant and local
	// deployments address a tenant at all.
	tenantID := input.TenantID
	if tenantID == "" {
		tenantID = input.Namespace
	}
	if authTenant, ok := auth.TenantIDFromContext(r.Context()); ok {
		if tenantID != "" && tenantID != authTenant.String() {
			s.writeError(w, http.StatusForbidden, "tenant_id does not match the authenticated tenant")
			return
		}
		tenantID = authTenant.String()
	} else if tenantID == "" {
		tenantID = engine.DefaultTenantUUID
	}

	// A suspended tenant may not start new work.
	//
	// 403, not 503: this is a decision about the caller rather than a
	// condition of the server, and a retry will not help until an operator
	// resumes the tenant. The draining and memory-pressure branches above are
	// 503 for exactly the opposite reason.
	//
	// READS ARE NOT AFFECTED, deliberately. A tenant suspended for
	// non-payment should still be able to see its own runs and history --
	// blocking that punishes the wrong thing and makes the state harder to
	// reason about, not easier.
	//
	// Costs one primary-key lookup on a small table per start, next to the
	// ListVersions call below that every start already makes.
	//
	// A store that can neither answer nor declare engine.NoTenantSuspensionMarker is a 500, not a
	// pass: the check used to be a bare type assertion, so a store that failed it was skipped without
	// a word (cleat#3552).
	suspended, serr := engine.TenantSuspended(r.Context(), st, tenantID)
	if serr != nil {
		if errors.Is(serr, engine.ErrTenantSuspensionUnanswerable) {
			// Our own configuration error, written for the operator: it names the store type that has to
			// implement the question. Not a store failure, so it keeps its text (cleat#3878).
			// error-text-ok: engine.ErrTenantSuspensionUnanswerable is our own sentence, naming the store type
			s.writeError(w, 500, serr.Error())
			return
		}
		s.writeStoreError(w, r, serr)
		return
	}
	if suspended {
		s.writeError(w, http.StatusForbidden,
			"tenant is suspended or has been dropped; no new workflows may be started. "+
				"Runs already executing finish normally, and reads are unaffected.")
		return
	}

	// Find the latest version of this workflow.
	versions, err := st.ListVersions(r.Context(), name)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if len(versions) == 0 {
		s.writeError(w, 404, "workflow definition not found")
		return
	}

	// Check A/B routing rules: if a routing rule matches, use the specified
	// version instead of the default latest.
	targetVersion := versions[0] // default: latest
	if routedVersion, routedErr := st.PickVersionByRouting(r.Context(), name); routedErr == nil && routedVersion > 0 {
		targetVersion = routedVersion
		slog.InfoContext(r.Context(), "A/B routing applied",
			"workflow", name,
			"routed_version", routedVersion,
			"latest_version", versions[0],
		)
	}

	// Refuse a deprecated version, cleat#889.
	//
	// Deprecation was already enforced for CHILD workflows (cmd/cleat/main.go:
	// "child workflow %q has no non-deprecated versions deployed") and for
	// plugins, but not here -- so a version could be marked deprecated and
	// still started by any API caller, which is the one path an operator
	// deprecating a version is actually trying to close.
	//
	// AFTER the routing block on purpose. A routing rule names a version
	// explicitly, so it can select a deprecated one; checking before would let
	// exactly the case an operator most wants refused through. The check is on
	// targetVersion, whatever chose it.
	//
	// 409, not 404: the definition exists and the caller is not wrong about
	// its name. This matches how a stale generation is refused on the admin
	// API -- the request is well-formed and the state says no.
	ok, vErr := st.ValidateVersion(r.Context(), name, targetVersion)
	if vErr != nil {
		s.writeStoreError(w, r, vErr)
		return
	}
	if !ok {
		s.writeError(w, 409, fmt.Sprintf(
			"version %d of %q is deprecated and cannot be started", targetVersion, name))
		return
	}

	// cleat#1986 slice 2b: an `internal` definition is not startable from the
	// external HTTP surface, and answers exactly what an undeployed name gets.
	//
	// AFTER routing and AFTER the deprecation check, on the same reasoning the
	// deprecation check uses: `targetVersion` is whatever actually chose the
	// version -- latest, or a routing rule naming one explicitly -- so checking
	// any earlier would test a version the request is not going to start. The
	// class is per VERSION, so this has to be the version that would run.
	//
	// Before every run-creating line below, so no run is created and then
	// abandoned.
	if s.refuseIfInternalDef(w, r, st, name, targetVersion, "workflow definition not found") {
		return
	}

	// Inject entry point into input if provided. plugin.MergeEntryPoint is the
	// one place this flat-merge shape is implemented -- cleat#2108 found this
	// handler WRAPPING instead of merging, and cleat#2114 gave the
	// event-triggers plugin's start path the same job, so it is a shared
	// helper rather than a second copy free to drift the way #2108's did.
	// See its doc comment for why the shape matters.
	in, err := plugin.MergeEntryPoint(input.Input, input.EntryPoint)
	if err != nil {
		s.writeError(w, 400, err.Error())
		return
	}

	// cleat#1981: validate the start input against the entry point's
	// build-time schema (cleat#1980), before any run is created.
	//
	// On by default for a definition that carries a schema for THIS entry
	// point -- the owner decision recorded on the issue. A definition with
	// no schema at all (a Rust or Java build, or a Go, Python, TypeScript or
	// C# build from before its language's emitter) starts untyped, exactly as it did before this feature
	// existed: EntryPointSchemas is nil for those, so the lookup below finds
	// nothing and validation is skipped, not refused. That is NOT the same
	// case as a schema that IS present but fails to decode -- jsonschema.Validate
	// returns an error (not a violation) for a corrupt stored schema, and
	// THAT fails closed with a 500 rather than silently passing the request
	// through: the schema is this server's own artifact, not the caller's
	// input, so its corruption is not something a 400 should describe.
	//
	// GetWorkflowDef resolves the entry point the SAME way execution does --
	// determineEntryPoint reads the merged input's __entry_point field (or
	// the WASM's single declared entry point) -- so validation and execution
	// can never disagree about which schema applies. An entry point this
	// cannot resolve is not refused HERE: it is refused identically whether
	// or not this feature exists, when determineEntryPoint runs again at
	// execution time.
	if def, defErr := st.GetWorkflowDef(r.Context(), name, targetVersion); defErr != nil {
		s.writeStoreError(w, r, defErr)
		return
	} else if def != nil && !def.InputValidationDisabled && len(def.EntryPointSchemas) > 0 {
		if entryPoint, epErr := determineEntryPoint(in, def.WASMBytes); epErr == nil {
			if schema, ok := def.EntryPointSchemas[entryPoint]; ok && len(schema.Params) > 0 {
				violation, schemaErr := jsonschema.Validate(schema.Params, input.Input)
				if schemaErr != nil {
					s.writeStoreErrorDuring(w, r, fmt.Sprintf("reading the stored input schema of entry point %q of %s v%d", entryPoint, name, targetVersion), schemaErr)
					return
				}
				if violation != nil {
					s.writeJSON(w, 400, map[string]string{
						"error": violation.Error(),
						"field": violation.Field,
						"rule":  violation.Rule,
					})
					return
				}
			}
		}
	}

	// Support Concurrency-Key header or JSON body field (Feature 5).
	concurrencyKey := r.Header.Get("Cleat-Concurrency-Key")
	if concurrencyKey == "" {
		concurrencyKey = input.ConcurrencyKey
	}

	// Support Idempotency-Key header for exactly-once semantics.
	idempotencyKey := r.Header.Get("Idempotency-Key")
	// The input is stored and delivered as sent. Redaction happens where data
	// leaves the system, not here: rewriting it on the way in changed the values
	// a workflow consumed while the caller got a 201 (cleat#3581).
	// The key is recorded BY THE INSERT when the store can do it, so the run is
	// never claimable-without-its-key even for an instant (cleat#1186). Stores
	// that cannot fall through to the plain StartNewRun and keep the old
	// acquire-or-refuse behaviour below.
	var runID string
	var alreadyExisted bool
	keyRecorded := false
	//
	// A NEGATIVE value is refused rather than clamped. Zero already means "no
	// override", so a negative cannot be expressed as a tightening at all --
	// and silently treating it as "unset" would answer a caller who asked for
	// something impossible with a run bounded by someone else's limits.
	if input.WasmInstanceTimeoutMs < 0 || input.WasmWallClockCeilingMs < 0 || input.HostRetryBudgetMs < 0 ||
		input.MaxWorkflowDurationMs < 0 {
		s.writeError(w, 400, "per-run limit overrides must be positive milliseconds; 0 or absent means no override")
		return
	}
	// The same floor as --wasm-instance-timeout and a tenant's wasm_instance_timeout_ms (cleat#3922): a run asking to be stopped
	// sooner than the soft kill can reach it would have its defers silently not run. Refused here, before any store work, so the
	// caller gets a 400 that says why; the stores check it too, for library callers.
	if err := (engine.StartOptions{RunLimits: engine.TenantSettings{
		WasmInstanceTimeout: time.Duration(input.WasmInstanceTimeoutMs) * time.Millisecond,
	}}).Validate(); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}
	startOpts := engine.StartOptions{
		ConcurrencyKey: concurrencyKey,
		RunLimits: engine.TenantSettings{
			WasmInstanceTimeout:  time.Duration(input.WasmInstanceTimeoutMs) * time.Millisecond,
			WasmWallClockCeiling: time.Duration(input.WasmWallClockCeilingMs) * time.Millisecond,
			HostRetryBudget:      time.Duration(input.HostRetryBudgetMs) * time.Millisecond,
			MaxWorkflowDuration:  time.Duration(input.MaxWorkflowDurationMs) * time.Millisecond,
		},
	}
	if starter, ok := st.(interface {
		StartNewRunWithOptions(context.Context, string, string, int, json.RawMessage, string, string, int, engine.StartOptions) (string, bool, error)
	}); ok && startOpts != (engine.StartOptions{}) {
		runID, alreadyExisted, err = starter.StartNewRunWithOptions(r.Context(), "", name, targetVersion, in, idempotencyKey, tenantID, input.Priority, startOpts)
		keyRecorded = err == nil && concurrencyKey != ""
	} else {
		runID, alreadyExisted, err = st.StartNewRun(r.Context(), "", name, targetVersion, in, idempotencyKey, tenantID, input.Priority)
	}
	if err != nil {
		// A rejected idempotency key is a CLIENT error and was reported as a
		// server fault (cleat#1170, and cleat#832's shape). 409: the request
		// conflicts with state that already exists -- the same status
		// writeScheduleError gives ErrScheduleExists, which is the same
		// situation. The `detail` field names the case so a client can branch
		// without parsing prose.
		switch {
		case errors.Is(err, engine.ErrIdempotencyKeyDefMismatch):
			s.writeJSON(w, 409, map[string]string{
				"error":  err.Error(),
				"detail": "idempotency_key_definition_mismatch",
			})
		case errors.Is(err, engine.ErrIdempotencyKeyInputMismatch):
			s.writeJSON(w, 409, map[string]string{
				"error":  err.Error(),
				"detail": "idempotency_key_input_mismatch",
			})
		default:
			s.writeStoreError(w, r, err)
		}
		return
	}
	if alreadyExisted {
		// Say what became of the winner. cleat#1151.
		//
		// The point of an idempotency key is to make a retry safe when the
		// caller does not know whether the first attempt landed -- and on
		// being told `already_started` the right next action differs: wait
		// for a winner that has not finished, fetch a finished one's result,
		// surface a failed one rather than wait for a result that will never
		// improve. These answers were byte-identical, so every caller needed
		// a second request to tell them apart and one that skipped it was
		// wrong.
		//
		// BRANCH ON TERMINAL vs NON-TERMINAL, NOT ON `running` (cleat#1325).
		// `status` is workflow_instances.status copied verbatim -- see
		// docs/reference/workflow-lifecycle.md for the full table -- and this
		// comment used to state the contract as a three-way `running` / `done`
		// / `failed` decision. That named the WRONG non-terminal value. A
		// workflow parked in a durable sleep is `ready`, not `running`: the
		// worker finalizes a suspending segment with finalStatus "ready" and a
		// next_wake_at, which is the documented model and was measured at
		// twenty consecutive `ready` samples across an 8s DurableSleepMs,
		// none of them `running`.
		//
		// So `ready` is the value a retrying caller MOST OFTEN sees -- any
		// workflow that sleeps, awaits a child, waits on a signal or backs off
		// a retry is `ready` for nearly all of its life, and `running` covers
		// only the slices when a worker holds it. The three-way table had no
		// branch for the common case.
		//
		//	terminal (done, failed, terminated, dead_lettered)
		//	    -> the outcome is final; fetch it or surface it
		//	non-terminal (ready, running, terminating)
		//	    -> still outstanding; poll or wait. `ready` here means either
		//	       "not yet claimed" or "sleeping until next_wake_at", and
		//	       next_wake_at is what distinguishes them.
		//	unknown
		//	    -> the winner could not be read; see below
		//
		// READ FROM THE RUN, not from idempotency_keys.error_msg. That column
		// is written at start time and has no production reader; the run row
		// is written at failure time and is the live truth. Two sources for
		// one fact is the shape cleat#1213 was -- GetChildResult and
		// GetChildCount holding two definitions of "terminal" forty lines
		// apart, only one of them deciding anything.
		//
		// THE ORIGINAL RESPONSE PLUS A FLAG, which is cleat#1169's policy
		// folding the shape this comment used to say it would fold later.
		//
		// `id`, not `workflow_id`: the original answered `{"id":X}` and the
		// duplicate answered `{"workflow_id":X}`, so a caller reading only
		// `id` got nothing from a deduplicated response and concluded its
		// retry had started a SECOND workflow. `already_started` is gone; the
		// standard flag says the same thing in the same place on every
		// work-creating endpoint.
		//
		// The outcome fields below are a SUPERSET of the original response,
		// not a byte-for-byte replay, and that is deliberate: the original
		// `{"id":X}` was written before the workflow had done anything, so
		// replaying it exactly would discard what cleat#1151 and cleat#1325
		// added. "Return the original result" is about the shape a caller has
		// to parse, not about withholding what is now known.
		resp := withReplayFlag(map[string]any{
			"id": runID,
			// Stated, not implied by an absent field: a caller branching on
			// status must be able to tell "I cannot tell you" from "I forgot
			// to tell you", and an omitted key reads as the second.
			"status": "unknown",
		}, true)
		// A failed lookup leaves status "unknown" rather than failing the
		// request. The duplicate WAS correctly recognised and workflow_id is
		// valid; turning that into a 500 because a secondary read failed
		// would lose the answer the caller actually asked for.
		//
		// The winner being GONE is not an error and is newly reachable:
		// cleat#1264 moved key cleanup onto expires_at on all three dialects
		// and cleat#1258 made retention delete the key with the workflow, so
		// a key can now outlive the run it names.
		if wf, lookupErr := st.GetWorkflowByID(r.Context(), runID); lookupErr == nil && wf != nil {
			resp["status"] = wf.Status
			// cleat#4548: the run's own creation time, the value the listing orders by, so a caller that
			// uses the run as its record needs no second read to answer "created, here it is".
			resp["created_at"] = wf.CreatedAt
			// Only when non-empty. An empty `error` on a success is the
			// ambiguity cleat#1115 was: a failure indistinguishable from a
			// result nobody wrote.
			if wf.Error != "" {
				resp["error"] = wf.Error
			}
			if wf.ErrorCode != "" {
				resp["error_code"] = wf.ErrorCode
			}
		}
		// 201, the status the ORIGINAL call returned. The 200/201 split used
		// to be the duplicate signal; the flag carries it now, so the status
		// can go back to describing the resource rather than the retry.
		s.writeJSON(w, 201, resp)
		return
	}

	// Propagate W3C trace context from incoming request.
	if traceID := extractTraceIDFromTraceParent(r.Header.Get("traceparent")); traceID != "" {
		if err := st.TraceWorkflow(r.Context(), runID, traceID); err != nil {
			slog.Warn("failed to set trace_id", "run_id", runID, "error", err)
		}
	}

	// A BLOCKED START NOW WAITS INSTEAD OF BEING REFUSED (cleat#1186).
	//
	// When the key is on the row, the claim path does the enforcing: it defers
	// a run whose key someone else holds, and ACQUIRES the key as part of
	// claiming. So the run is simply left 'ready' and the caller gets its id --
	// a limit on how many run at once, which is what a concurrency key is for,
	// rather than a limit on how many may be accepted.
	//
	// The old path below is kept for stores that cannot record the key. There
	// it still acquires here and terminates the loser with 409, because the
	// alternative for such a store is a run that starts and is never deferred
	// -- strictly worse than a refusal.
	if concurrencyKey != "" && !keyRecorded {
		ttl := 30 * time.Minute
		acquired, err := st.AcquireConcurrencyKey(r.Context(), concurrencyKey, runID, ttl)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		if !acquired {
			// Key already held by another workflow — reject the new run and
			// return conflict.
			//
			// This must not use FailWorkflow. That is the owning worker's
			// terminal write, fenced on `assigned_to = $2 AND generation = $7`,
			// and the run StartNewRun just inserted is 'ready' with
			// assigned_to NULL — so the UPDATE matched zero rows for any
			// arguments this caller could pass, returned ErrFenceLost, and
			// the error was discarded. The client got a 409 saying the run
			// was rejected while the run stayed claimable, and the next
			// worker to poll executed it. See
			// engine/fence_lost_callers_test.go.
			//
			// This used to add "the HTTP layer is the only enforcement point
			// for Cleat-Concurrency-Key; ClaimWorkflows does not consult
			// concurrency_keys". The second clause stopped being true in
			// cleat#1186: the claim and sticky-claim statements on all three
			// dialects now skip a run whose concurrency key is held by
			// another run, so a held key defers a claim as well as failing an
			// acquire here.
			//
			// The first clause has now gone too, and this block is the
			// FALLBACK rather than the enforcement. The conditions it was
			// waiting on are both met: StartNewRunWithConcurrencyKey records
			// the key in the INSERT that creates the run, and the claim
			// ACQUIRES that key as part of claiming, on all three dialects.
			// So a store that can do both defers instead of refusing, and
			// never reaches here.
			//
			// This runs only for a store that cannot record the key. There the
			// old behaviour is still the right one: without a recorded key
			// nothing would defer the run and nothing would acquire on its
			// behalf, two waiting runs would both become claimable the moment
			// the holder released, and "deferral" would remove the exclusion
			// rather than relax it -- strictly worse than this 409.
			//
			// TerminateWorkflow is the unowned-writer primitive: it does not
			// fence on assigned_to or generation, and it bumps generation, so
			// it wins the race against a worker that claimed the run in the
			// window since StartNewRun — that worker's own fenced write then
			// returns ErrFenceLost and it stops.
			//
			// This used to say "it matches on id alone", and that stopped
			// being true in 3.86: MySQL and SQL Server now carry an explicit
			// `AND tenant_id`, and PostgreSQL's runs inside beginTxWithRLS
			// where the policy narrows it to one tenant. Nothing here breaks
			// -- runID was created by the StartNewRun above on this same
			// request-scoped store, so the tenant matches by construction --
			// but the property the sentence named is gone, and it is the
			// property a reader would rely on when moving this call. What is
			// still true is the fencing half, which is what makes it work
			// here.
			if err := st.TerminateWorkflow(context.Background(), runID, "concurrency key conflict: "+concurrencyKey); err != nil {
				// The run is live and will execute despite the 409 below.
				// Report it rather than letting the client believe the key
				// was enforced.
				slog.ErrorContext(r.Context(), "concurrency key conflict: could not reject the losing run, it remains runnable",
					"run_id", runID, "concurrency_key", concurrencyKey, "error", err)
				s.writeError(w, 500, "workflow already running with key "+concurrencyKey+", and the losing run could not be rejected; the error is in the worker log")
				return
			}
			// cleat#1172: the refusal used to say only "workflow already
			// running with key K" -- and K is the value the CALLER supplied, so
			// the response restated the request. The two questions at that
			// moment are WHAT holds the key and FOR HOW LONG, and neither was
			// answerable: not from the refusal, not by filtering the listing,
			// not by paging. It is worst exactly where the feature earns its
			// keep -- a holder that has hung blocks every later start under that
			// key, and the only signal is a 409 naming the key back at you.
			//
			// The holder is LOOKED UP rather than already known. The issue reads
			// as though it were in hand; it is not. AcquireConcurrencyKey
			// returns a bool, and on PostgreSQL its INSERT is ON CONFLICT DO
			// NOTHING RETURNING workflow_id -- a conflict returns no rows. The
			// runID above is the LOSER's, created by StartNewRun a few lines
			// earlier.
			//
			// Best-effort, and the 409 is unconditional. A diagnostic that can
			// fail must not be able to turn a refusal into a 500: the caller
			// still needs to be told it was refused, and the holder is the part
			// that may be missing. A key released between the failed acquire and
			// this read is a legitimate miss, not an error.
			body := map[string]string{"error": "workflow already running with key " + concurrencyKey}
			if lookup, ok := st.(interface {
				GetConcurrencyKeyHolder(context.Context, string) (engine.ConcurrencyKeyHolder, error)
			}); ok {
				if holder, herr := lookup.GetConcurrencyKeyHolder(r.Context(), concurrencyKey); herr != nil {
					slog.WarnContext(r.Context(), "concurrency key conflict: could not look up the holder",
						"concurrency_key", concurrencyKey, "error", herr)
				} else if holder.Held {
					body["error"] = "workflow " + holder.WorkflowID + " already running with key " + concurrencyKey
					body["held_by"] = holder.WorkflowID
					body["held_until"] = holder.ExpiresAt.UTC().Format(time.RFC3339)
				}
			}
			s.writeJSON(w, 409, body)
			return
		}
	}

	// The flag is on the ORIGINAL too, so a caller can read it unconditionally
	// rather than inferring "original" from its absence. cleat#1169.
	//
	// cleat#4548: and so are `status` and `created_at`, the two fields a replay already carried, so the
	// original and the replay have one shape. They are read from the run, one primary-key read, because
	// created_at is the database's own default and the value the listing orders by: a clock read here
	// would be a different instant from the one the list sorts on (cleat#4548 reports an app's own clock
	// disagreeing with created_at order for 80 of 200 requests; that figure is the reporter's, not re-measured here).
	//
	// `status` is the run's status at the moment of the reply. It is usually `ready`, but a worker can
	// claim the run before this read, so a caller must not treat anything else as an error. A failed read
	// leaves `status` "unknown" and omits `created_at`, rather than failing a start that DID create the
	// run: the same rule the replay path above follows, and for the same reason.
	resp := withReplayFlag(map[string]any{"id": runID, "status": "unknown"}, false)
	if wf, lookupErr := st.GetWorkflowByID(r.Context(), runID); lookupErr == nil && wf != nil {
		resp["status"] = wf.Status
		resp["created_at"] = wf.CreatedAt
	} else if lookupErr != nil {
		slog.WarnContext(r.Context(), "start: could not read back the run it created; answering status unknown",
			"run_id", runID, "error", lookupErr)
	}
	s.writeJSON(w, 201, resp)
}

func (s *apiServer) handleSignal(w http.ResponseWriter, r *http.Request, id string) {
	// callerOwnsTarget, and it must run BEFORE the allowed-signals check below.
	// That check answers 403, which confirms the workflow exists -- fine for a
	// caller who owns it, an existence oracle for one who does not.
	//
	// Delivering to another tenant's id used to reach the store and fail with a
	// primary-key violation surfaced as a 500 (3.86): safe, because the MERGE's
	// ON clause is tenant-scoped, but a 500 distinguishable from the 201 an
	// unknown id produced. Same 404 for both now.
	st, ok := s.callerOwnsTarget(w, r, id)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "not found") {
		return
	}
	// The caller this request authenticated as, as the opaque document the store records on the request
	// row and the poll copies onto the event (cleat#4514, design rows 4 and 13). "" when the edge resolved
	// no subject -- today's behaviour, which writes no column.
	//
	// RESOLVED HERE, before the body is decoded and before the signal-auth check and both idempotency paths:
	// a request whose X-Cleat-Subject-Token is present and bad must never reach a delivery or a replay
	// answer as the service key (row 13). With no header this is requestCaller, exactly as before.
	caller, ok := s.requestCallerFor(w, r, st)
	if !ok {
		return
	}
	// The decode target is the documented request component (SignalRequest), so
	// a rename on either side is a compile error rather than a document that
	// drifts from the handler.
	var req SignalRequest
	if !s.decodeJSONBody(w, r, signalBodyLimit(), &req) {
		return
	}
	if req.SignalName == "" {
		s.writeError(w, 400, "signal_name is required")
		return
	}
	payload := req.Payload
	// Check signal authorization for HTTP API callers.
	// External callers have no defName; they must be allowed via "*" wildcard.
	if s.worker.requireSignalAuth != nil && *s.worker.requireSignalAuth {
		callers, err := st.GetAllowedSignalCallers(r.Context(), id)
		if err != nil {
			// 404, not 500: callerOwnsTarget above already confirmed this id
			// exists under the caller's own tenant, so the only way
			// GetAllowedSignalCallers reaches ErrWorkflowNotFound here is the
			// workflow having been purged in the window between that check
			// and this one -- a genuine not-found, not a server error.
			if errors.Is(err, engine.ErrWorkflowNotFound) {
				s.writeError(w, 404, "not found")
				return
			}
			s.writeStoreError(w, r, err)
			return
		}
		if !signalCallerAllowed(callers, "*") {
			s.writeError(w, 403, "signal auth denied: external HTTP callers not in allowed_signals (add \"*\" to allow)")
			return
		}
	}
	// Idempotency-Key, mirroring the start path's header (cleat#1121).
	//
	// A sender retrying after a timeout cannot tell a lost signal from a slow
	// one. Without a token it must choose between possibly losing the signal
	// and possibly delivering it twice; with one, a retry is absorbed and said
	// to have been.
	//
	// No header means NO TOKEN, not a token equal to "" -- otherwise two
	// callers who both send nothing would collide with each other. A keyless
	// caller keeps today's behaviour exactly, including the right to send the
	// same signal deliberately twice, which is why no key is derived for them.
	// Same decision as cleat#1167 took for reprocess.
	key := r.Header.Get("Idempotency-Key")
	si, canAbsorb := st.(engine.SignalIdempotencyStore)
	if key != "" && canAbsorb {
		receipt, err := deliverSignalWithReceipt(r.Context(), st, si, id, req.SignalName, payload, key, caller)
		already := receipt.Replay
		if err != nil {
			if s.writeSignalNotOpen(w, err) {
				return
			}
			// Same TOCTOU window as the auth check above: callerOwnsTarget
			// already confirmed this id exists, so ErrWorkflowNotFound here
			// means it was purged in between -- a genuine not-found, not a
			// server error.
			if errors.Is(err, engine.ErrWorkflowNotFound) {
				s.writeError(w, 404, "not found")
				return
			}
			s.writeStoreError(w, r, err)
			return
		}
		if s.worker != nil && !already {
			s.worker.resident.NudgeRun(receipt.DeliveredTo)
		}
		s.worker.wakeIdleDispatch() // the store accepted the signal: a suspended wait is claimed now, not at the next idle rung (cleat#4507)
		// 200 either way, and `status` says only WHAT HAPPENED. It used to
		// also carry whether this was a retry -- "already_delivered" -- which
		// welded two questions into one field: a caller wanting the outcome had
		// to parse the replay marker out of it, and one wanting the marker had
		// to know that this endpoint spelled it differently from every other.
		// cleat#1169 moved that to the standard flag.
		//
		// This path was the CLOSEST to the policy already: right status, right
		// shape, wrong place for the marker. start and reprocess had to change
		// their status and their field names as well.
		noteSignalAudit(r.Context(), receipt)
		s.writeJSON(w, 200, withReplayFlag(s.signalReply(r.Context(), st, id, receipt), already))
		return
	}

	receipt, err := deliverSignalWithReceipt(r.Context(), st, nil, id, req.SignalName, payload, "", caller)
	if err != nil {
		if s.writeSignalNotOpen(w, err) {
			return
		}
		// Same TOCTOU window as above.
		if errors.Is(err, engine.ErrWorkflowNotFound) {
			s.writeError(w, 404, "not found")
			return
		}
		s.writeStoreError(w, r, err)
		return
	}
	if s.worker != nil {
		s.worker.resident.NudgeRun(receipt.DeliveredTo)
	}
	s.worker.wakeIdleDispatch() // the store accepted the signal: a suspended wait is claimed now, not at the next idle rung (cleat#4507)
	// Keyless: no token, so nothing to replay -- the caller keeps the right to
	// send the same signal deliberately twice. The flag is still present and
	// false, because "this is not a replay" is an answer and an absent field is
	// not.
	noteSignalAudit(r.Context(), receipt)
	s.writeJSON(w, 200, withReplayFlag(s.signalReply(r.Context(), st, id, receipt), false))
}

// requestCaller is the caller document for the request's authenticated subject ({"sub":"<subject>"}),
// or "" when the edge resolved none -- which is today's behaviour, and writes no column. The handler
// converts the subject into an engine.Caller because engine must not import auth; see the header
// comment of auth/middleware.go, and engine.Caller's doc for the shape and the escaping rules.
//
// Under --require-auth=false the only identity the worker has is the OAuth plugin's session subject,
// which it puts in this same context slot (auth.WithSubject), so it is carried here unchanged
// (docs/design/attested-actor.md row 5). READ: plugins/oauthprovider/middleware.go's WithSubject call;
// MEASURED for a real session by that package's TestOA_Middleware_ValidTokenSetsNeutralSubject.
func requestCaller(ctx context.Context) string {
	sub, ok := auth.SubjectFromContext(ctx)
	if !ok {
		return ""
	}
	return engine.Caller{Subject: sub}.Document()
}

// subjectTokenHeader carries an end user's token on a request made with a key that holds an act_on_behalf
// grant (docs/design/attested-actor.md row 10).
const subjectTokenHeader = "X-Cleat-Subject-Token" //nolint:gosec // G101: the name of an HTTP header, not a credential; the token arrives as the header's value and is never held in source.

// subjectTokenVerifier is what the handlers need to verify that token. The oauth-provider plugin
// implements it, and it is asserted over the loaded plugins at startup (subjectTokenVerifierFrom), so the
// worker names no plugin and the plugin imports nothing of the worker.
type subjectTokenVerifier interface {
	VerifySubjectToken(ctx context.Context, rawToken string, g oauthprovider.SubjectTokenGrant,
		allowHost func(context.Context, string) (bool, error)) (oauthprovider.VerifiedSubject, error)
}

var _ subjectTokenVerifier = (*oauthprovider.Plugin)(nil)

// subjectTokenVerifierFrom returns the first healthy loaded plugin that can verify subject tokens, or nil.
// nil is the answer 501 gives: the oauth-provider plugin is not loaded or did not start.
func subjectTokenVerifierFrom(plugList []*plugin.LoadedPlugin) subjectTokenVerifier {
	for _, lp := range plugList {
		if lp == nil || lp.Plugin == nil || !lp.Healthy {
			continue
		}
		if v, ok := lp.Plugin.(subjectTokenVerifier); ok {
			return v
		}
	}
	return nil
}

// subjectTokenAllowHost is the egress pre-check for tenant, handed to the verifier. It is asked about the
// issuer host before any discovery request and about the JWKS host before any JWKS request, so a host the
// tenant has not allowed starts no fetch at all (docs/operations/egress-policy.md, "Verifying an
// on-behalf-of token"). In order:
//
//  1. an IP-literal host is refused outright. That is stricter than the dial guard's floor, which refuses
//     only denied ranges; an OIDC issuer is a name, and the grant's issuer is refused as an IP at mint;
//  2. the operator's list (--egress-allow-host), which the guard's operator hook applies, nil or empty
//     meaning unset and permitting;
//  3. the tenant's list, from the same TenantEgressStore the dial guard reads.
//
// (2) and (3) are the dial guard's two allowlist layers; the dial guard still runs on the fetch itself, as
// the second layer. A nil worker or a nil store denies, as the guest guard does. A read error is returned,
// never swallowed: the verifier answers it 503, which blames no token.
func (s *apiServer) subjectTokenAllowHost(tenant uuid.UUID) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, host string) (bool, error) {
		if _, err := netip.ParseAddr(host); err == nil {
			return false, nil
		}
		w := s.worker
		if w == nil || w.egressAllow == nil {
			return false, nil
		}
		// operatorAllowFunc returns a NIL func for an unset list, which means allow: never call it.
		if operator := operatorAllowFunc(w.operatorEgress); operator != nil {
			ok, err := operator(ctx, host)
			if err != nil || !ok {
				return false, err
			}
		}
		list, err := w.egressAllow.For(ctx, tenant.String())
		if err != nil {
			return false, err
		}
		return list.Permits(host), nil
	}
}

// requestCallerFor is requestCaller plus design row 13: the caller document for a request that may carry
// X-Cleat-Subject-Token. It writes the refusal and returns ok=false, or returns the caller to record.
//
// With no header it is requestCaller(ctx) exactly, with or without a grant. With the header, in order
// (authorisation, then capability, then the token, so a key that is not authorised never reaches a fetch
// and a store that cannot record the subject never triggers one):
//
//	no grant on the context (no key resolved, --require-auth=false, or a key with no grant)   403
//	a grant but no tenant on the context (cannot happen through the middleware; fails closed)  403
//	the store cannot record a caller, or no verifier is registered                             501
//	an empty header, or more than one value                                                    401
//	the verifier: unavailable 501; rejected or egress-denied 401; unverifiable 503 (+Retry-After)
//	verified                                                                                   {"sub":<key>,"obo":{...}}
func (s *apiServer) requestCallerFor(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore) (string, bool) {
	ctx := r.Context()
	values := r.Header.Values(subjectTokenHeader)
	if len(values) == 0 {
		return requestCaller(ctx), true
	}
	grant, ok := auth.OnBehalfGrantFromContext(ctx)
	if !ok {
		s.writeError(w, http.StatusForbidden, "this request's API key holds no act_on_behalf grant")
		return "", false
	}
	tid, ok := auth.TenantIDFromContext(ctx)
	if !ok || tid == uuid.Nil {
		s.writeError(w, http.StatusForbidden, "this request's API key holds no act_on_behalf grant")
		return "", false
	}
	if _, ok := st.(engine.CallerRecordingStore); !ok || s.subjectVerifier == nil {
		s.writeError(w, http.StatusNotImplemented, "this worker cannot verify a subject token")
		return "", false
	}
	// A header that is present but empty, or sent twice, is never read as "no header": that would let a
	// bad one proceed as the service key.
	raw := ""
	if len(values) == 1 {
		raw = strings.TrimSpace(values[0])
	}
	if raw == "" {
		s.writeError(w, http.StatusUnauthorized, "the "+subjectTokenHeader+" header must carry exactly one token")
		return "", false
	}
	vs, err := s.subjectVerifier.VerifySubjectToken(ctx, raw, oauthprovider.SubjectTokenGrant{
		Tenant: tid.String(), Issuer: grant.Issuer, Audience: grant.Audience, MaxAge: grant.MaxAge,
	}, s.subjectTokenAllowHost(tid))
	if err != nil {
		// The body names the class and nothing else: never the token, a claim, or the IdP's text.
		switch {
		case errors.Is(err, oauthprovider.ErrSubjectTokenUnavailable):
			s.writeError(w, http.StatusNotImplemented, "this worker cannot verify a subject token")
		case errors.Is(err, oauthprovider.ErrSubjectTokenEgressDenied):
			s.writeError(w, http.StatusUnauthorized, "the subject token's issuer or key host is not on this tenant's egress allowlist")
		case errors.Is(err, oauthprovider.ErrSubjectTokenRejected):
			s.writeError(w, http.StatusUnauthorized, "the subject token was not accepted")
		default: // Unverifiable, or anything unforeseen: it blames no token
			slog.Warn("subject token: cannot be verified now", "tenant_id", tid, "error", err)
			var retry *oauthprovider.SubjectTokenRetryError
			if errors.As(err, &retry) {
				secs := int((retry.After + time.Second - 1) / time.Second)
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
			}
			s.writeError(w, http.StatusServiceUnavailable, "the subject token cannot be verified right now")
		}
		return "", false
	}
	subject, _ := auth.SubjectFromContext(ctx)
	doc := onBehalfCallerDocument(subject, vs)
	if doc == "" {
		s.writeError(w, http.StatusUnauthorized, "the subject token was not accepted")
		return "", false
	}
	return doc, true
}

// onBehalfCallerDocument is the caller document for a verified subject acting through a key:
// {"sub":"<key subject>","obo":{"iss":"<issuer>","sub":"<subject>"}} (design row 4). The engine reads the
// caller as opaque text, so the nested object needs no engine change. It returns "" if any of the three is
// empty or contains a NUL, the guard engine.Caller.Document applies: a NUL cannot be held by a PostgreSQL
// text value, and "" records no caller rather than failing.
//
// "sub" is the FIRST key, deliberately: a reader that finds a field by searching the document text for
// `"sub":` (as the Rust SDK does for the envelope's fields) reads the key's subject, not the end user's,
// which sits inside "obo".
func onBehalfCallerDocument(subject string, v oauthprovider.VerifiedSubject) string {
	for _, f := range []string{subject, v.Issuer, v.Subject} {
		if f == "" || strings.ContainsRune(f, 0) {
			return ""
		}
	}
	type obo struct {
		Iss string `json:"iss"`
		Sub string `json:"sub"`
	}
	b, err := json.Marshal(struct {
		Sub string `json:"sub"`
		Obo obo    `json:"obo"`
	}{Sub: subject, Obo: obo{Iss: v.Issuer, Sub: v.Subject}})
	if err != nil { // unreachable for string fields
		return ""
	}
	return string(b)
}

// noteSignalAudit notes what the audit row can be joined on: the signal row's id and the run it was
// delivered to (docs/design/attested-actor.md row 7).
//
// It is decided on Replay, never on the fields being empty. The SignalIdempotencyStore fallback
// reports DeliveredTo: id with Replay: true, so a rule keyed on emptiness would write a note on a
// replay -- and a replay delivers nothing, so there is no row to join.
//
// A store that does not implement CallerRecordingStore notes exactly {"delivered_to":"<run>"}: both
// of deliverSignalWithReceipt's fallbacks fill DeliveredTo and neither can know a signal id. Nothing
// is noted when neither field is known, and nothing is noted on an error path -- the caller reaches
// this only after a successful delivery.
func noteSignalAudit(ctx context.Context, r engine.SignalReceipt) {
	if r.Replay {
		return
	}
	doc := map[string]any{}
	if r.SignalID > 0 {
		doc["signal_id"] = r.SignalID
	}
	if r.DeliveredTo != "" {
		doc["delivered_to"] = r.DeliveredTo
	}
	if len(doc) == 0 {
		return
	}
	if b, err := json.Marshal(doc); err == nil {
		auth.NoteAuditMetadata(ctx, string(b))
	}
}

// deliverSignalWithReceipt delivers a signal and says where it went (cleat#4340): to the run it was addressed to, or, when that run had continued as new, to the END of its chain. A store that
// cannot say (a test double, an older store) is asked the old way and reports the addressed run, which is what it did. si is the store's idempotency interface when the caller already holds it,
// and may be nil for an unkeyed delivery. caller is the opaque caller document ("", or what requestCaller returned).
//
// CallerRecordingStore comes FIRST, and one branch covers both the keyed and the keyless delivery because the method takes the key either way: the real stores write the caller on the row they
// insert, which is the only row that can carry it (a forwarded signal carries it to the successor), and they return the row's id, which the plain SignalReceiptStore path cannot. The branch
// order is load-bearing: preferring SignalReceiptStore would reach the same delivery but lose SignalID, and with it the audit join.
func deliverSignalWithReceipt(ctx context.Context, st engine.WorkflowStore, si engine.SignalIdempotencyStore, id, name, payload, key, caller string) (engine.SignalReceipt, error) {
	if cs, ok := st.(engine.CallerRecordingStore); ok {
		return cs.DeliverSignalReceiptWithCaller(ctx, id, name, payload, key, caller)
	}
	if rs, ok := st.(engine.SignalReceiptStore); ok {
		return rs.DeliverSignalReceipt(ctx, id, name, payload, key)
	}
	if key != "" && si != nil {
		already, err := si.DeliverSignalIdempotent(ctx, id, name, payload, key)
		return engine.SignalReceipt{DeliveredTo: id, Replay: already}, err
	}
	return engine.SignalReceipt{DeliveredTo: id}, st.DeliverSignal(ctx, id, name, payload)
}

// signalReply is the 200 body for a signal the store ACCEPTED. It is signalReplyBody for the run that now holds the signal, plus, when the signal was forwarded, WHICH run that is
// (`workflow_id`) and which run the caller addressed (`forwarded_from`), so a client holding the first id of a long chain learns where its signals go. Both keys are absent for a signal that went
// where it was addressed, so a client that does not read them sees exactly what it saw before.
func (s *apiServer) signalReply(ctx context.Context, st engine.WorkflowStore, addressed string, r engine.SignalReceipt) map[string]any {
	target := addressed
	if r.Forwarded && r.DeliveredTo != "" {
		target = r.DeliveredTo
	}
	body := s.signalReplyBody(ctx, st, target)
	if r.Forwarded && r.DeliveredTo != "" {
		body["workflow_id"] = r.DeliveredTo
		body["forwarded_from"] = addressed
	}
	return body
}

func (s *apiServer) handleCancel(w http.ResponseWriter, r *http.Request, id string) {
	// callerOwnsTarget, matching terminate and signal (3.101). Cancel was the
	// third route taking an id from the URL path and not checking it: 3.86
	// scoped RequestCancellation's UPDATE so nothing crossed, but the handler
	// reported 200 "cancellation_requested" for a workflow it had not
	// cancelled -- and for one that does not exist at all.
	//
	// Its two siblings turned out NOT to need this, which is why only one
	// route changes here. handleWorkflowRetry already reads the workflow back
	// through a tenant-scoped GetWorkflowByID and 404s when it is nil.
	// handleGetQueryState needs nothing: GetQueryState returns ("", nil) for no
	// rows on all three dialects, so a foreign id, an unknown id and a real
	// workflow with that key unset are already the same 200 with an empty
	// value -- indistinguishable, which is the property that matters.
	st, ok := s.callerOwnsTarget(w, r, id)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "not found") {
		return
	}
	// The decode target is the documented request component (CancelRequest).
	//
	// PREEMPTIVE DEFAULTS TO FALSE, AND THAT IS THE WHOLE COMPATIBILITY STORY.
	// An existing client sends {"reason": "..."} and gets exactly what it got
	// before, including the "cancellation_requested" response. Making
	// pre-emption the default would silently convert every cooperative caller
	// into a forceful one, which is a behaviour change nobody asked for on a
	// request body that did not change. The field and its optionality are
	// declared once, in wire_workflows.go.
	var req CancelRequest
	if !s.decodeJSONBody(w, r, signalBodyLimit(), &req) {
		return
	}

	if req.Preemptive {
		rec, err := settleWithReceipt(st, func(rs engine.SettleReceiptStore) (engine.SettleReceipt, error) {
			return rs.CancelWorkflowReceipt(r.Context(), id, req.Reason)
		}, func() error { return st.CancelWorkflow(r.Context(), id, req.Reason) }, id)
		if err != nil {
			// Same shape as terminate: callerOwnsTarget has already answered
			// 404 for an id this tenant does not own, so reaching here means
			// the row went away in between.
			if errors.Is(err, engine.ErrWorkflowNotFound) {
				s.writeError(w, 404, "not found")
				return
			}
			// cleat#1975 (D3): a pre-emptive cancel on a settled row now comes
			// back as engine.ErrAdminStateConflict -> 409, via the same
			// mapping re-replay and force-fail/force-complete use.
			s.handleAdminOpError(w, r, err)
			return
		}
		// Names the OUTCOME, not the current state, which is what terminate
		// does -- it answers "terminated" for a workflow that is at that moment
		// 'terminating' and running its defers. A cancelled workflow owing
		// defers is in exactly that position, so answering "cancelled" here is
		// the same promise: this is what the run will end as. A caller that
		// needs to know it has finished polls the status, as tiers.yaml's
		// decision D6 already requires for terminate.
		s.writeJSON(w, 200, settleReply("cancelled", id, rec))
		return
	}

	rec, err := settleWithReceipt(st, func(rs engine.SettleReceiptStore) (engine.SettleReceipt, error) {
		return rs.RequestCancellationReceipt(r.Context(), id, req.Reason)
	}, func() error { return st.RequestCancellation(r.Context(), id, req.Reason) }, id)
	if err != nil {
		// A cancellation request to a chain whose current run is done or cancelled is refused as the pre-emptive verbs are (409 state_conflict), as a signal to it is (cleat#4340).
		// Every other error is what writeStoreError did with it before.
		s.handleAdminOpError(w, r, err)
		return
	}
	s.writeJSON(w, 200, settleReply("cancellation_requested", id, rec))
}

// cancelGuardedBodyMessage is the 400 text for a body that is not {"reason"?: string, "preemptive"?: bool, "incarnation": integer}. It names the shape and echoes no input.
const cancelGuardedBodyMessage = "invalid request body: expected {\"reason\": <string>, \"preemptive\": <bool>, \"incarnation\": <integer>}"

// decodeCancelGuarded reads the body of cancel-guarded (cleat#3552 S5e-3), as decodeSetEnabledGuarded reads its own: a missing or `null` incarnation is an error (a zero value would
// be an incarnation no tenant has), then an unknown field, anything after the one object, and an incarnation below 1 (the sequence starts at 1: migrations/postgres/032) are.
// `reason` and `preemptive` stay optional, as on /cancel. The error text is the 400's message and carries no input.
func decodeCancelGuarded(raw []byte) (CancelGuardedRequest, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil || keys == nil {
		return CancelGuardedRequest{}, errors.New("invalid request body: one JSON object expected")
	}
	if v, ok := keys["incarnation"]; !ok || string(bytes.TrimSpace(v)) == "null" {
		return CancelGuardedRequest{}, errors.New("incarnation is required")
	}
	var req CancelGuardedRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return CancelGuardedRequest{}, errors.New(cancelGuardedBodyMessage)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return CancelGuardedRequest{}, errors.New("invalid request body: one JSON object expected")
	}
	if req.Incarnation <= 0 {
		return CancelGuardedRequest{}, errors.New("incarnation is required and must be a positive integer")
	}
	return req, nil
}

// handleCancelGuarded handles POST /api/workflows/{id}/cancel-guarded (cleat#3552 S5c-1, S5e-3).
//
// It is /cancel with refusals the store decides inside the transaction that does the write -- a tenant that is not the incarnation the request authenticated as (409
// `incarnation_moved`, compared with the row read under admin.lock_tenant_incarnation()), a suspended tenant (409 `tenant_suspended`, read under that same lock) and a run whose
// pending_terminal_status is set, which is a `terminating` run or a claimed defer segment (409 `defer_phase_in_progress`) -- and with `"guarded": true` on EVERY reply it writes, and
// `X-Cleat-Tenant-Incarnation` when the key resolved to one. A reply without the field came from a worker that has no such route.
//
// Order, and nothing past a refusal has run:
//
//  1. a worker with no tenant table (MySQL): 501, no `detail`;
//  2. a worker that cannot take the lock where the run is (sharded, or never told it can): 501 `incarnation_lock_unavailable`;
//  3. the body: 400, or 413 past the signal bound;
//  4. guardIncarnation: 403 `incarnation_unauthenticated`, or an early 409 `incarnation_moved` when the key and the body name different incarnations;
//  5. the prelude of /cancel, callerOwnsTarget then refuseIfInternalRun: a foreign run and an internal run still answer the same 404 before the store is reached;
//  6. ONE transaction in the store: the lock function, the locked compare of Ia with the row, the suspension read, then the cancel.
//
// STEPS 1 TO 4 READ ONLY CONFIGURATION, THE BODY AND THE CONTEXT. They answer alike for an absent, a foreign, an internal and an owned run, so a request refused there is refused
// without a store being resolved, and the 404 of step 5 stays indistinguishable. The store is handed Ia, the incarnation the key authenticated as, not the body's.
//
// A store that cannot guard is refused (501), never given the unguarded verb: the guard is the reason the caller chose this route.
func (s *apiServer) handleCancelGuarded(w http.ResponseWriter, r *http.Request, id string) {
	gw := &guardedReplyWriter{writeJSON: s.writeJSON, w: w}
	defer gw.finish()
	w = gw
	setTenantIncarnationHeader(w, r)

	if s.guardedNoTenantTable {
		s.writeError(w, http.StatusNotImplemented, "this dialect has no tenant row to lock, so a guarded write is not available")
		return
	}
	if !s.guardedLockColocated {
		s.writeJSON(w, http.StatusNotImplemented, GuardedErrorWire{Error: "this worker cannot take the tenant lock where the run is", Detail: "incarnation_lock_unavailable", Guarded: true})
		return
	}
	raw, ok := s.readBody(w, r, signalBodyLimit())
	if !ok {
		return
	}
	req, err := decodeCancelGuarded(raw)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ia, ok := s.guardIncarnation(w, r, req.Incarnation)
	if !ok {
		return
	}

	st, ok := s.callerOwnsTarget(w, r, id)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "not found") {
		return
	}
	gs, ok := st.(engine.GuardedSettleStore)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "this store cannot run a guarded cancel")
		return
	}

	var rec engine.SettleReceipt
	status := "cancellation_requested"
	if req.Preemptive {
		status = "cancelled"
		rec, err = gs.CancelWorkflowGuardedReceipt(r.Context(), id, req.Reason, ia)
	} else {
		rec, err = gs.RequestCancellationGuardedReceipt(r.Context(), id, req.Reason, ia)
	}
	switch {
	case err == nil:
		reply := settleReply(status, id, rec)
		s.writeJSON(w, 200, GuardedSettleReplyWire{Status: reply.Status, WorkflowID: reply.WorkflowID, ForwardedFrom: reply.ForwardedFrom, Guarded: true})
	case errors.Is(err, engine.ErrIncarnationMoved):
		s.writeJSON(w, http.StatusConflict, GuardedErrorWire{Error: "the tenant no longer has the incarnation this request authenticated as", Detail: "incarnation_moved", Guarded: true})
	case errors.Is(err, engine.ErrIncarnationLockUnavailable):
		s.writeJSON(w, http.StatusNotImplemented, GuardedErrorWire{Error: "this worker cannot take the tenant lock where the run is", Detail: "incarnation_lock_unavailable", Guarded: true})
	case errors.Is(err, engine.ErrTenantSuspended):
		s.writeJSON(w, 409, GuardedErrorWire{Error: "tenant is suspended", Detail: "tenant_suspended", Guarded: true})
	case errors.Is(err, engine.ErrDeferPhaseInProgress):
		s.writeJSON(w, 409, GuardedErrorWire{Error: "workflow is in its defer phase", Detail: "defer_phase_in_progress", Guarded: true})
	case errors.Is(err, engine.ErrWorkflowNotFound):
		// callerOwnsTarget has answered 404 for a run this tenant does not own, so reaching here means the row went away in between.
		s.writeError(w, 404, "not found")
	default:
		// 409 state_conflict for a settled run, 501 for a store that does not implement a verb, otherwise what writeStoreError makes of it.
		s.handleAdminOpError(w, r, err)
	}
}

// guardedReplyWriter holds a handler's reply until the handler returns, then writes it with `"guarded": true` added to its JSON object body (cleat#3552 S5c-1).
//
// It exists because two of the replies the guarded route must mark are written by shared helpers (callerOwnsTarget, refuseIfInternalRun) before any store call, and those helpers
// serve routes whose bodies must not change. The status and every other field are passed through as written; a body that is not a JSON object is passed through untouched.
//
// It holds the one method it needs as a func value, not the *apiServer. This value is boxed into an http.ResponseWriter, and `deadcode` (scripts/check-unreachable-main.sh) follows a boxed
// type's fields through reflection, so a *apiServer field made every exported method of everything the server holds look reachable, and two baseline entries (Worker.DrainComplete,
// MemoryController.WorkflowMemoryEstimate) dropped out of the scan with nothing wired up.
type guardedReplyWriter struct {
	writeJSON func(http.ResponseWriter, int, any)
	w         http.ResponseWriter
	status    int
	buf       bytes.Buffer
}

func (g *guardedReplyWriter) Header() http.Header { return g.w.Header() }

func (g *guardedReplyWriter) WriteHeader(code int) {
	if g.status == 0 {
		g.status = code
	}
}

func (g *guardedReplyWriter) Write(b []byte) (int, error) {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	return g.buf.Write(b)
}

// finish writes the held reply. A handler that wrote nothing leaves the response to whoever wraps it.
func (g *guardedReplyWriter) finish() {
	if g.status == 0 {
		return
	}
	g.w.Header().Del("Content-Length")
	var obj map[string]json.RawMessage
	if json.Unmarshal(g.buf.Bytes(), &obj) == nil && obj != nil {
		obj["guarded"] = json.RawMessage("true")
		// Through writeJSON, the one place a response is serialised (cleat#3581).
		g.writeJSON(g.w, g.status, obj)
		return
	}
	g.w.WriteHeader(g.status)
	g.w.Write(g.buf.Bytes())
}

// settleWithReceipt runs a cancel or a terminate through the store's receipt form when it has one, and through the plain verb when it does not (a test double, an older store), whose
// receipt says the addressed run was acted on, which is what it did (cleat#4340).
func settleWithReceipt(st engine.WorkflowStore, withReceipt func(engine.SettleReceiptStore) (engine.SettleReceipt, error), plain func() error, addressed string) (engine.SettleReceipt, error) {
	if rs, ok := st.(engine.SettleReceiptStore); ok {
		return withReceipt(rs)
	}
	return engine.SettleReceipt{SettledRun: addressed}, plain()
}

// settleReply is the 200 body for a cancel or a terminate the store ACCEPTED: {"status": ...}, plus, when the verb was forwarded, WHICH run it acted on (`workflow_id`) and which run
// the caller addressed (`forwarded_from`), as a forwarded signal's reply does. Both keys are absent when it acted where it was addressed, so a client that does not read them sees
// exactly what it saw before.
func settleReply(status, addressed string, r engine.SettleReceipt) SettleReplyWire {
	body := SettleReplyWire{Status: status}
	if r.Forwarded && r.SettledRun != "" {
		body.WorkflowID = r.SettledRun
		body.ForwardedFrom = addressed
	}
	return body
}

// runExists reports whether id names a workflow the caller can see, writing the
// 404 itself when it does not.
//
// It exists so that a collection under a run answers the same way the run
// itself does. Before cleat#900, GET /api/workflows/{id} and
// /api/instances/{id}/state answered 404 for an unknown id while
// /events, /history and /promises answered 200 with an empty array -- so a
// caller could not tell "this run has no events" from "this run does not
// exist", and a typo in an id looked like a healthy empty result.
//
// That mattered more here than in a typical REST API, because an empty
// collection is a NORMAL state in cleat: event history is buffered within a
// segment and purged at completion, so a legitimately finished run also
// reports []. The empty response therefore already meant three things, with
// nothing to separate them.
//
// One shared helper rather than a check in each handler: a fourth collection
// endpoint added later inherits the behaviour instead of having to remember
// it, which is the failure mode that produced the inconsistency.
//
// The cost is one indexed lookup per request on endpoints that previously did
// none, and it is smaller than it looks. Measured against web/src, ignoring
// tests:
//
//	setInterval / refreshInterval / refetchInterval / useSWR   0 occurrences
//	/api/instances/{id}/events                                 0 references
//	/api/instances/{id}/state                                  0 references
//	/api/workflows/{id}/promises                               0 references
//	/api/workflows/{id}/history                                1 (lib/api.ts:72)
//
// So the dashboard does not poll -- there is no polling construct anywhere in
// it -- and three of the four endpoints this helper guards are never called
// by it at all. The fourth is fetched once, on demand, when a run's detail
// view is opened.
//
// Recorded rather than removed because the sentence it replaces asserted the
// opposite ("the dashboard polls these, so it is not free") and was the stated
// justification for a cost nothing was incurring. A wrong reason for a right
// decision is still load-bearing: the next person weighing this lookup would
// have weighed it against traffic that does not exist.
func (s *apiServer) runExists(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore, id string) bool {
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		// A run that cannot be READ is not a run that does not exist, and the driver's text is not for the client
		// (cleat#3866, as cleat#3799 did for the guard).
		s.writeAccessCheckUnavailable(w, r, "the run", err)
		return false
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return false
	}
	// cleat#1986 slice 2b: an `internal` run is NOT FOUND, not forbidden.
	//
	// This is the shared "does this run exist" gate, so putting the class check
	// here covers every route that asks the question the same way -- and answers
	// with the byte-identical body the route already uses for a run that is not
	// there, which is the whole point of 404 over 403. It reuses `wf`, so the
	// gate costs no extra read.
	if s.refuseIfInternalRunLoaded(w, r, st, wf, "workflow not found") {
		return false
	}
	return true
}

// defExists is runExists for the name-scoped paths: it answers whether any
// version of a definition by this name has ever been deployed to this tenant.
//
// It exists because the reader and the writer on the SAME path disagreed about
// an unknown name (cleat#942). Both writers call ValidateVersion and answer
// 409 -- "version N of X does not exist or is deprecated" -- while both readers
// had no 404 branch at all and answered 200 with an empty collection. The
// server already knew the name was not a definition; it just did not consult
// that on the way out.
//
// This reverses the decision recorded below at handleGetQueryState, which read
// "an empty result for an unknown name is the normal state". Two facts that
// were not in front of that decision:
//
//   - The write half of the same path already refuses exactly this input, so
//     "unknown name is normal" and "unknown name is a 409" were both in force
//     on the same two paths, in opposite directions.
//   - :id and :name share a path segment and are disambiguated only by the
//     suffix, and the namespaces never overlap. So GET /{run-id}/routing --
//     a caller building the URL from the wrong variable -- answered 200 [],
//     byte-identical to a deployed definition with no rules. Observed in the
//     samples-go port before it was checked here.
//
// EMPTY IS STILL 200 FOR A DEPLOYED NAME, and that is the control, not a
// footnote: a definition that exists and has no routing rules or no tags must
// keep answering 200 [] / 200 {}. TestAnEmptyRoutingTableIsAnArrayNotNull and
// TestNoTagsIsAnObjectNotNull assert exactly that and now deploy a definition
// first. An over-broad fix -- 404 whenever the collection is empty -- passes
// the unknown-name test and breaks every caller polling a definition that
// simply has no routing yet.
//
// ListWorkflowDefs is already on engine.WorkflowStore, so this costs no new
// method across the 16 implementers.
func (s *apiServer) defExists(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore, name string) bool {
	defs, err := st.ListWorkflowDefs(r.Context(), name)
	if err != nil {
		// Fails closed, as before, but answers what every other access check answers when it cannot
		// read: 503 and a log line, not a 500 carrying the driver's text (cleat#3785).
		s.writeAccessCheckUnavailable(w, r, "the definition's versions", err)
		return false
	}
	if len(defs) == 0 {
		s.writeError(w, 404, "workflow definition not found")
		return false
	}
	// cleat#1986 slice 2b: a definition with ANY `internal` version is not found
	// on the name-scoped routes, and answers with the same body an undeployed
	// name gets.
	//
	// ANY version, not the latest: these routes address the definition BY NAME
	// and take no version (that is why defExists lists rather than fetches), so
	// the conservative reading of "not reachable for any route that addresses
	// the workflow" is the one that cannot be sidestepped by deploying a newer
	// non-internal version under the same name.
	for _, d := range defs {
		if d.Exposure.OrDefault() == engine.ExposureInternal {
			s.writeError(w, 404, "workflow definition not found")
			return false
		}
	}
	return true
}

// ---- A/B version routing, cleat#889 ----
//
// PickVersionByRouting has run on every workflow start since routing was
// added, and logs "A/B routing applied" when a rule fires. There was no way to
// create a rule, so it always returned 0, the branch was dead and that log
// line was unreachable. The store had the whole surface -- SetRoutingRule,
// GetRoutingRules, RemoveRoutingRule -- and nothing reached any of it.
//
// The read path is unchanged by these handlers. That is the point: the feature
// was complete except for the way in.
//
// Keyed by workflow NAME, not by run id, because a routing rule is a property
// of the definition. The path is under /api/workflows/{name}/routing for that
// reason, and it is why these live beside the definition endpoints rather than
// under /api/admin/instances/.

func (s *apiServer) handleListRoutingRules(w http.ResponseWriter, r *http.Request, name string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.defExists(w, r, st, name) {
		return
	}
	rules, err := st.GetRoutingRules(r.Context(), name)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	// A list, never null: an empty routing table is the normal state, and a
	// caller iterating the response should not have to special-case it.
	//
	// RoutingRuleWire is the documented element shape; engine.RoutingRule has no
	// json tags, which is why the mapping is written out here rather than
	// marshalling the engine type.
	out := make([]RoutingRuleWire, 0, len(rules))
	for _, rule := range rules {
		out = append(out, RoutingRuleWire{
			ID:            rule.ID,
			WorkflowName:  rule.WorkflowName,
			TargetVersion: rule.TargetVersion,
			Weight:        rule.Weight,
		})
	}
	s.writeJSON(w, 200, out)
}

func (s *apiServer) handleSetRoutingRule(w http.ResponseWriter, r *http.Request, name string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalDef(w, r, st, name, fmt.Sprintf("no workflow named %q", name)) {
		return
	}
	var req RoutingRuleRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	if req.TargetVersion <= 0 {
		s.writeError(w, 400, "target_version is required and must be positive")
		return
	}
	// Weight is a pointer so that an omitted weight is distinguishable from an
	// explicit 0. Omitted means 1.0 -- send all matching traffic to this
	// version -- while an explicit 0 means "never pick this", which is a
	// legitimate way to park a rule without deleting it.
	weight := 1.0
	if req.Weight != nil {
		weight = *req.Weight
	}
	if weight < 0 || weight > 1 {
		s.writeError(w, 400, "weight must be between 0 and 1")
		return
	}

	// Refuse a rule pointing at a version that does not exist or is
	// deprecated. The table has a foreign key on (name, version) so a missing
	// version would fail anyway, but as a 500 from a constraint violation
	// rather than as an answer. Deprecation the FK cannot see at all -- and
	// routing a share of live traffic to a version an operator has just
	// deprecated is precisely the mistake worth refusing.
	valid, vErr := st.ValidateVersion(r.Context(), name, req.TargetVersion)
	if vErr != nil {
		s.writeStoreError(w, r, vErr)
		return
	}
	if !valid {
		s.writeError(w, 409, fmt.Sprintf(
			"version %d of %q does not exist or is deprecated, so traffic cannot be routed to it",
			req.TargetVersion, name))
		return
	}

	if err := st.SetRoutingRule(r.Context(), name, req.TargetVersion, weight); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 201, RoutingWriteReplyWire{
		WorkflowName:  name,
		TargetVersion: req.TargetVersion,
		Weight:        weight,
	})
}

func (s *apiServer) handleRemoveRoutingRule(w http.ResponseWriter, r *http.Request, name, ruleID string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalDef(w, r, st, name, fmt.Sprintf("no workflow named %q", name)) {
		return
	}
	if err := st.RemoveRoutingRule(r.Context(), name, ruleID); err != nil {
		// 404, not the 200 this answered for every miss before cleat#946's
		// second half. No store checked rows-affected, so a DELETE matching
		// nothing returned nil and an operator tearing down a canary was told it
		// was gone while it went on shifting live traffic. A rule ID that names
		// nothing is a bad request path, not a server fault, so it is not a 500
		// either.
		//
		// A rule ID that names a DIFFERENT workflow's rule hits this same path
		// -- cleat#3168. RemoveRoutingRule scopes its DELETE by name, so a rule
		// belonging to some other workflow matches nothing here and is
		// indistinguishable from a rule that was never created.
		if errors.Is(err, engine.ErrRoutingRuleNotFound) {
			s.writeError(w, 404, "routing rule not found: "+ruleID)
			return
		}
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 200, StatusReplyWire{Status: "removed"})
}

// ---- Deployment channel tags, cleat#889 ----
//
// A tag maps (workflow_name, tag) -> version: "stable" or "canary" pointing at
// a deployed version. They are NOT labels on runs -- workflow_tags is keyed by
// definition, and /api/workflows lists instances.
//
// THE READER IS ALREADY LIVE, which is what makes this a writer and not a
// feature. engine/children.go resolves a tag to a version inside
// resolveChildVersion -- a runtime "tag:" override, the "stable" policy branch,
// and an explicit "tag:" policy from metadata. So a child asking for a tag
// resolves it today, and always missed, because SetWorkflowTag had no
// production caller and no tag could ever be created.
//
// How live is the "stable" branch? Not unconditional: it fires only when
// child_binding_policy is explicitly "stable", and an empty policy falls back
// to frozen or latest. But the policy is chosen for the author one level up --
// cmd/cleat/main.go:134 stamps "stable" whenever --db or CLEAT_DATABASE_URL is
// set. So the reader is live for every workflow built with a database, and
// inert for one built without. Anyone debugging an unhonoured tag needs to
// know which of the two they have.
//
// That is #889's A/B routing shape exactly: a live read path with no way in.
// The issue described tags as "inert in both directions ... no live reader
// implying a live writer", which is wrong on the reader, and this comment
// exists so the next person does not inherit that description.
//
// Deliberately NOT wired into the HTTP start path. Three things would then be
// choosing a version there -- A/B routing, the deprecation check, and a tag --
// and their precedence is its own decision rather than a side effect of adding
// a setter.

func (s *apiServer) handleListWorkflowTags(w http.ResponseWriter, r *http.Request, name string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.defExists(w, r, st, name) {
		return
	}
	tags, err := st.GetWorkflowTags(r.Context(), name)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	// An object, never null: no tags is the normal state for most definitions.
	// WorkflowTagsWire is a named map, so this coerces and names the documented
	// shape in one step and marshals exactly as the bare map did.
	if tags == nil {
		tags = map[string]int{}
	}
	s.writeJSON(w, 200, WorkflowTagsWire(tags))
}

func (s *apiServer) handleSetWorkflowTag(w http.ResponseWriter, r *http.Request, name string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalDef(w, r, st, name, fmt.Sprintf("no workflow named %q", name)) {
		return
	}
	var req TagSetRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	if req.Tag == "" {
		s.writeError(w, 400, "tag is required")
		return
	}
	if req.Version <= 0 {
		s.writeError(w, 400, "version is required and must be positive")
		return
	}

	// Refuse a tag pointing at a version that does not exist or is deprecated.
	//
	// The table's foreign key on (workflow_name, version) catches a missing
	// version, but as a 500 from a constraint violation rather than an answer,
	// and it cannot see deprecation at all. Pointing "stable" at a version an
	// operator has just deprecated is the mistake this refusal exists for --
	// and it matters more here than it does for a routing rule.
	//
	// The reason is which runs get redirected. A routing rule only affects
	// starts that match it. A tag affects children of any workflow whose
	// binding policy is "stable" -- and nobody has to have asked for that
	// policy, because `cleat build` selects it on their behalf:
	//
	//	cmd/cleat/main.go:134
	//	if buildChannel == "" {
	//	    if dbConnStr != "" || os.Getenv("CLEAT_DATABASE_URL") != "" {
	//	        buildChannel = "stable"
	//	    } else {
	//	        buildChannel = "latest"
	//	    }
	//	}
	//
	// So every workflow built with --db or CLEAT_DATABASE_URL set carries
	// child_binding_policy: "stable" in its metadata, and children.go:73
	// resolves the tag for it. Not "every child start" -- a workflow built
	// without a database gets "latest" and never reaches the tag branch --
	// but the operator who picks the wrong version here did not choose the
	// policy that spreads it.
	valid, vErr := st.ValidateVersion(r.Context(), name, req.Version)
	if vErr != nil {
		s.writeStoreError(w, r, vErr)
		return
	}
	if !valid {
		s.writeError(w, 409, fmt.Sprintf(
			"version %d of %q does not exist or is deprecated, so %q cannot point at it",
			req.Version, name, req.Tag))
		return
	}

	// PUT, not POST: (workflow_name, tag) is the primary key, so setting a tag
	// that already exists MOVES it rather than creating a second one. The store
	// upserts; the verb should say so.
	if err := st.SetWorkflowTag(r.Context(), name, req.Version, req.Tag); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 200, TagWriteReplyWire{
		WorkflowName: name,
		Tag:          req.Tag,
		Version:      req.Version,
	})
}

func (s *apiServer) handleRemoveWorkflowTag(w http.ResponseWriter, r *http.Request, name, tag string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalDef(w, r, st, name, fmt.Sprintf("no workflow named %q", name)) {
		return
	}
	if err := st.RemoveWorkflowTag(r.Context(), name, tag); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 200, StatusReplyWire{Status: "removed"})
}

func (s *apiServer) handleGetHistory(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.runExists(w, r, st, id) {
		return
	}
	offset := 0
	limit := 1000
	if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v >= 0 {
		offset = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > 1000 {
		limit = 1000
	}

	total, err := st.CountEventHistory(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}

	history, err := st.LoadEventHistoryPaginated(r.Context(), id, offset, limit)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if history == nil {
		history = []engine.EventRecord{}
	}

	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	s.writeJSON(w, 200, history)
}

// handleGetQueryState answers a published query key for one run.
//
// The runExists check is cleat#900's, applied to the last endpoint that fix did
// not reach. /events, /history and /promises answered 200 with an empty
// collection for an id that did not exist; /query answered 200 with an empty
// VALUE, which is the same defect in a different container:
//
//	GET /api/workflows/00000000-0000-0000-0000-000000000000/query?key=counter
//	200 {"key":"counter","value":""}
//
// Found by the samples-go port, which asserted 404 here on the grounds that
// #900 had settled the question for the other per-run reads. It had not been
// asked of this one.
//
// The run-scoped reads span TWO prefixes, which is why an enumeration from one
// route switch misses some of them:
//
//	/api/instances/{id}/events      #917
//	/api/instances/{id}/state       already 404'd
//	/api/workflows/{id}             already 404'd
//	/api/workflows/{id}/terminal    #896
//	/api/workflows/{id}/history     #917
//	/api/workflows/{id}/promises    #917
//	/api/workflows/{id}/dag         already 404'd
//	/api/workflows/{id}/query       this change
//
// /api/workflows/{name}/routing and /tags take a definition NAME, so runExists
// does not apply to them. This comment used to end there -- "an empty result
// for an unknown name is the normal state" -- and that was reversed by
// cleat#942. They are name-scoped, not exempt: defExists is their runExists,
// and the reasoning is on it. What survives from the original is only the
// narrow claim that runExists cannot serve them, which is still true.
//
// The full name-scoped enumeration, since an enumeration from one route switch
// is what let /query survive #900:
//
//	GET    /api/workflows/{name}/routing            404 via defExists
//	POST   /api/workflows/{name}/routing            409 via ValidateVersion
//	GET    /api/workflows/{name}/tags               404 via defExists
//	PUT    /api/workflows/{name}/tags               409 via ValidateVersion
//	DELETE /api/workflows/{name}/tags/{tag}         404 via refuseIfAbsentOrInternalDef (cleat#3165)
//	DELETE /api/workflows/{name}/routing/{ruleID}   404 via refuseIfAbsentOrInternalDef, scoped by RemoveRoutingRule (cleat#3168)
//
// The tag delete's row above used to read "unchecked -- see below", with the
// same idempotency argument this file's own comment on
// refuseIfAbsentOrInternalDef still carries: DELETE is conventionally
// idempotent, and removing a tag that is not there is a no-op success. That
// was never shipped as a non-decision -- cleat-ports pinned the then-current
// 200 in TestDeletingATagOnAnUnknownDefinitionCurrentlyAnswers200 "so the port
// notices whichever way it goes" (ports/samples-go/ISSUES.md), and cleat had
// in fact already moved to 404 (handleRemoveWorkflowTag calls
// refuseIfAbsentOrInternalDef) before this comment was next read. Owner
// decision on cleat#3165, verbatim via the coordinator: "recommendation
// accepted" -- keep 404 for an unknown DEFINITION; keep 200 for an absent TAG
// on a definition that exists, which is the idempotency case the argument
// above was actually protecting and which refuseIfAbsentOrInternalDef never
// touched.
//
// The routing delete used to be a different, unfixed defect: it never read
// the name at all (handleRemoveRoutingRule took parts[2], the rule id, with
// no name parameter), so any name in the path deleted any rule id within the
// tenant. That stopped being quite true when the name parameter was added
// for the refusal above -- "never reads the name at all" became false, while
// the consequence (any existing name deletes any rule id) survived, because
// RemoveRoutingRule still took only the id. cleat#3168 closed the gap:
// RemoveRoutingRule now takes workflowName too and scopes its DELETE by it,
// so a rule id belonging to a different workflow is ErrRoutingRuleNotFound,
// the same as a rule id that was never created.
//
// The empty value is worse here than an empty list was there, because it is
// ALSO a legitimate answer: a key that has not been published yet reads
// exactly the same as a run that does not exist and a key that was published
// as "". Three meanings, one response. The 404 separates the first two.
func (s *apiServer) handleGetQueryState(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.runExists(w, r, st, id) {
		return
	}
	// min_state_version (cleat#4552), and the version the answer carries, read BEFORE the state it sits beside.
	version, haveVersion, ok := s.awaitStateVersion(w, r, st, id)
	if !ok {
		return
	}
	if !haveVersion {
		version, haveVersion = s.currentStateVersion(r.Context(), st, id)
	}
	// An ABSENT key is a malformed request, not a lookup of "".
	//
	// The comment above already notes that an empty value carries three
	// meanings in one response. Omitting ?key= folded in a fourth, and it is
	// the one the documented design forbids: docs/how-to/common-patterns.md,
	// "Reading a key you do not know", says every reader takes the key as a
	// REQUIRED argument, decided in cleat#1119 at the owner's direction. A
	// required argument that is silently accepted as empty is not required.
	//
	// Has, not Get: they are different questions and Get cannot tell them
	// apart.
	//
	//	?key=counter   lookup of "counter"
	//	?key=          lookup of ""        <- legitimate, see below
	//	(absent)       400                 <- this change
	//
	// ?key= stays a lookup because "" is a storable key. Nothing validates the
	// key on the write path -- HostCallsImpl.SetQueryState passes it straight
	// to the import (cleat/runtime_workflow.go:110), and set_query_state
	// forwards it unchecked (engine/imports.go:372) -- and the column can hold
	// it: measured 2026-09-13 on PostgreSQL 16,
	//
	//	'{"":"v","a":"b"}'::jsonb ->> ''   -> 'v'
	//
	// so a workflow that published under "" is readable only by asking for it.
	// Rejecting ?key= would make that key unreachable, which is a different
	// and larger change than making a required argument required.
	// NO ?key AT ALL LISTS EVERYTHING THE RUN PUBLISHED. cleat#1571.
	//
	// This used to 400 with "this endpoint reads one published key and cannot
	// list them (cleat#1119)". That refusal was the RESOLUTION of cleat#1119,
	// which asked whether published state should be enumerable and answered
	// no: a keyed-only reader means the caller must know what it is asking
	// for, which keeps published state a contract rather than a bag.
	//
	// Reversed on the operational case cleat#1119 itself named -- "a run
	// misbehaved and you do not know what it published" -- and on the owner's
	// framing that query state is a semantically limited standard interface,
	// so viewing it is part of that interface. Anything elaborate is
	// app-specific and is not shoehorned in here: this lists, and stops.
	//
	// THE DISTINCTION THE OLD CODE DREW IS PRESERVED EXACTLY, and it is the
	// subtle part. `Has("key")` is true for `?key=` with an empty value, and a
	// workflow CAN publish under "" -- measured on PostgreSQL 16,
	// '{"":"v"}'::jsonb ->> '' -> 'v'. So `?key=` still reads that key, and
	// only the complete ABSENCE of the parameter lists. Switching this to a
	// Get("key") == "" check would make the empty key unreachable.
	if !r.URL.Query().Has("key") {
		all, err := st.ListQueryState(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		if wantsRedaction(r) {
			red := make(map[string]string, len(all))
			for k, v := range all {
				red[k] = engine.Redact(v)
			}
			all = red
		}
		s.writeStateReply(w, &QueryStateMapWire{State: all}, version, haveVersion)
		return
	}
	key := r.URL.Query().Get("key")
	value, err := st.GetQueryState(r.Context(), id, key)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeStateReply(w, &QueryStateKeyWire{Key: key, Value: queryValueFor(r, value)}, version, haveVersion)
}

func (s *apiServer) handleGetDAG(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	// Look up the workflow instance to get def_name and def_version.
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}

	// Load the dag_spec from workflow_defs.
	//
	// A load FAILURE is a 500; only a missing spec is a 404. They were the same
	// answer until cleat#900's follow-up, and collapsing them erased the
	// distinction one level above where #899 fixed it.
	//
	// It mattered because of who calls this. web/src/pages/WorkflowDetail.svelte
	// fetches the DAG on every workflow detail view inside a try whose comment
	// reads "silently ignore if not available" -- so a 404 is displayed as
	// nothing at all. While a store error also answered 404, a connection loss
	// or a permission failure reached a user as an empty panel.
	//
	// That is exactly the shape #899 was: a broken answer and an absent one
	// arriving identically. #899 fixed the cause -- LoadDAGSpec no longer errors
	// on the NULL dag_spec that every non-DAG workflow has -- and this fixes the
	// erasure, so the dashboard's swallow is now CORRECT rather than currently
	// harmless. Once 404 means only "no DAG spec", "silently ignore if not
	// available" is an accurate comment.
	//
	// This was the only error path in this file answering anything but 500;
	// the other twelve handlers already did. Found by WS-3 sweeping the shape.
	spec, err := st.LoadDAGSpec(r.Context(), wf.DefName, wf.DefVersion)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if spec == nil {
		s.writeError(w, 404, "no DAG spec for this workflow definition")
		return
	}

	// Parse the spec so we can add workflow_id metadata.
	var dagData map[string]any
	if err := json.Unmarshal(spec, &dagData); err != nil {
		s.writeStoreErrorDuring(w, r, "reading the stored DAG specification", err)
		return
	}

	s.writeJSON(w, 200, DAGWire{WorkflowID: wf.ID, Dag: dagData})
}

// ---- Promise API handlers ----

// handleGetAllowedSignals handles GET /api/workflows/:id/allowed-signals
//
// Returns the list --require-signal-auth checks a caller against. Always a JSON
// array: an unset column reads back as [], not null, so a client can tell
// "denies everyone" from "the field is missing" without special-casing.
func (s *apiServer) handleGetAllowedSignals(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	callers, err := st.GetAllowedSignalCallers(r.Context(), id)
	if err != nil {
		// 404 for a workflow this tenant cannot see, same as
		// handleSetAllowedSignals below -- this endpoint has no
		// callerOwnsTarget pre-check of its own, so this is the first and
		// only place a missing id is discovered here, not a narrow race.
		if errors.Is(err, engine.ErrWorkflowNotFound) {
			s.writeError(w, 404, "workflow not found")
			return
		}
		s.writeStoreError(w, r, err)
		return
	}
	if callers == nil {
		callers = []string{}
	}
	s.writeJSON(w, 200, AllowedSignalsWire{AllowedSignals: callers})
}

// handleSetAllowedSignals handles PUT /api/workflows/:id/allowed-signals
//
// The writer IMPROVEMENT-PLAN 3.15 is about. Until this existed, nothing in the
// product could populate workflow_instances.allowed_signals, so enabling
// --require-signal-auth denied every signal and the documented remedy -- "add
// \"*\" to allowed_signals" -- named something no interface could do.
//
// PUT rather than POST because it replaces the whole list, which is what the
// store method does and what makes the result of two concurrent grants
// predictable rather than order-dependent.
func (s *apiServer) handleSetAllowedSignals(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	var req AllowedSignalsRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	for _, c := range req.AllowedSignals {
		if c == "" {
			s.writeError(w, 400, "allowed_signals entries must be non-empty (use \"*\" to allow any caller)")
			return
		}
	}
	if err := st.SetAllowedSignalCallers(r.Context(), id, req.AllowedSignals); err != nil {
		// 404 for a workflow this tenant cannot see, which is the same answer
		// as for one that does not exist -- see engine.ErrWorkflowNotFound.
		if errors.Is(err, engine.ErrWorkflowNotFound) {
			s.writeError(w, 404, "workflow not found")
			return
		}
		s.writeStoreError(w, r, err)
		return
	}
	// A conversion, not a struct literal: the two types are declarations of the
	// same shape (a JSON null echo included), and Go only permits the
	// conversion while that stays true -- so a tag that diverges on one side is
	// a compile error rather than a document that quietly stops matching.
	s.writeJSON(w, 200, AllowedSignalsWire(req))
}

// handleListPromises handles GET /api/workflows/:id/promises
func (s *apiServer) handleListPromises(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.runExists(w, r, st, id) {
		return
	}
	promises, err := st.ListPromises(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if promises == nil {
		promises = []engine.PromiseInfo{}
	}
	s.writeJSON(w, 200, promiseInfoWiresFrom(promises))
}

// handleResolvePromise handles POST /api/workflows/:id/promises/:promiseId/resolve
func (s *apiServer) handleResolvePromise(w http.ResponseWriter, r *http.Request, id, promiseID string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalRun(w, r, st, id, "no such promise for this workflow") {
		return
	}
	var req PromiseResolveRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	// The route names a workflow AND a promise, so the pairing is a claim this
	// endpoint has to verify. Settling is now keyed by promise ID alone (#813),
	// which is right for a workflow holding an opaque handle and wrong here:
	// without this check an operator could resolve any promise by pairing it
	// with any workflow ID in the path, and the mismatch would be accepted.
	// The store used to enforce it incidentally, through a WHERE clause that
	// carried both.
	if _, _, _, err := st.GetPromise(r.Context(), id, promiseID); err != nil {
		s.writeError(w, 404, "no such promise for this workflow")
		return
	}
	if err := st.ResolvePromise(r.Context(), promiseID, req.Result); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 200, StatusReplyWire{Status: "resolved"})
}

// handleRejectPromise handles POST /api/workflows/:id/promises/:promiseId/reject
func (s *apiServer) handleRejectPromise(w http.ResponseWriter, r *http.Request, id, promiseID string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfAbsentOrInternalRun(w, r, st, id, "no such promise for this workflow") {
		return
	}
	var req PromiseRejectRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	// Verified against the workflow named in the route, as in
	// handleResolvePromise above and for the same reason.
	if _, _, _, err := st.GetPromise(r.Context(), id, promiseID); err != nil {
		s.writeError(w, 404, "no such promise for this workflow")
		return
	}
	if err := st.RejectPromise(r.Context(), promiseID, req.Reason); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, 200, StatusReplyWire{Status: "rejected"})
}

// isTerminalStatus reports whether a workflow can no longer run guest code, and
// therefore can never service an update.
//
// The five settled statuses are obvious -- 'cancelled' joined them in
// cleat#1153. 'terminating' is included and is worth
// explaining: a terminating workflow is running its DEFER phase, and the engine
// refuses new work there on purpose -- engine/updater.go's poll says so, "a
// defer segment exists to run a terminated workflow's cleanup, not to service
// new requests". So an update accepted then could not be delivered either.
//
// The two cases differ in what happens to a request that slips through, and the
// difference is why this is not just a tidy list:
//
//   - accepted while 'terminating': failStrandedUpdates runs on the transition
//     to the final status and rejects it, so the caller learns -- when the
//     transition goes through notifyTerminal. It does not for a defer phase that
//     expires (ExpireDeferPhases) or for adminForceResolve's one-phase arm on a
//     run already 'terminating'; there the promise stays pending.
//   - accepted while ALREADY final: nothing collects it. The sweep runs AS a
//     workflow goes terminal, and that has happened. The promise never settles.
//
// The second is cleat#910 and is the reason this check exists. The first is
// refused for consistency and because a 409 now beats a rejection later.
func isTerminalStatus(status string) bool {
	switch status {
	case "done", "failed", "terminated", "dead_lettered", "cancelled", "terminating":
		return true
	}
	return false
}

// handleWorkflowUpdate handles POST /api/workflows/:id/update/:name
func (s *apiServer) handleWorkflowUpdate(w http.ResponseWriter, r *http.Request, id, updateName string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	// Verify the workflow exists.
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}

	// Authorisation before workflow state (cleat#4514, design row 13): a request whose X-Cleat-Subject-Token
	// is present is answered for the token before it is answered for the state of the workflow, so the
	// state is not disclosed to a caller whose subject was not verified. With no header this is
	// requestCaller and nothing here changes. It is resolved ONCE, here, and used at the create below.
	caller, ok := s.requestCallerFor(w, r, st)
	if !ok {
		return
	}

	// Refuse an update against a workflow that has already finished, cleat#910.
	//
	// An update is delivered at a dispatch point inside a segment. A terminal
	// workflow has no future segment, so a request created after it finished can
	// never be delivered -- and nothing sweeps it up either: failStrandedUpdates
	// runs AS a workflow goes terminal, so a request created afterwards is
	// collected by nothing. The caller gets a 202 and a promise id for a promise
	// that provably cannot settle.
	//
	// That is cleat#849's original complaint in its residual form. The
	// scheduling half was fixed; accepting a request that cannot be delivered
	// was not.
	//
	// Refused at ADMISSION rather than by adding a sweep. The workflow is
	// already in hand here for the existence check above, so this costs nothing,
	// and it never creates the unsettleable promise in the first place. A sweep
	// would still leave a window in which a caller holds a 202 that is already
	// meaningless.
	//
	// 409, matching how a stale generation and a deprecated version are refused:
	// the request is well-formed and the state says no.
	//
	// A note on the race this does NOT close: a workflow can finish between this
	// check and the insert. failStrandedUpdates rejects the promise only if the
	// request and its promise both exist when the sweep runs. If the sweep runs
	// between the insert and CreatePromise below, it completes the request, finds
	// no promise, and the promise created afterwards stays pending. A request
	// inserted after the sweep is not collected by failStrandedUpdates. It stays
	// pending unless the run is redriven (failed, terminated and dead_lettered
	// only: engine.IsRedrivableStatus), and whether a redriven run then handles it
	// is not measured. (cleat#4551; read from this handler's order and
	// failStrandedUpdates.)
	//
	// What is being closed is the case where the workflow was ALREADY terminal,
	// which no sweep covers because the sweep has run.
	if isTerminalStatus(wf.Status) {
		// cleat#4551: `detail` and `status` are the response fields a caller can
		// branch on; the `error` text is unchanged. Not workflow_not_open, the
		// signal code: the store accepts a signal to a failed, terminated or
		// dead_lettered run (signalReplyBody above reports it as "stored"), and
		// this refuses an update to it.
		s.writeJSON(w, 409, map[string]string{
			"error": fmt.Sprintf(
				"workflow is %s and cannot accept updates; it has no future segment to deliver one in",
				wf.Status),
			"detail": "workflow_terminal",
			"status": wf.Status,
		})
		return
	}

	// Parse the request body as the update payload.
	// Not decodeJSONBody: this endpoint takes the body as an opaque signal
	// payload rather than as JSON, so it must not be parsed. readBody shares
	// the bound and the 413 translation and stops there.
	body, ok := s.readBody(w, r, signalBodyLimit())
	if !ok {
		return
	}
	payload := string(body)
	if payload == "" {
		payload = "{}"
	}

	// Check if there's already a pending update with the same name.
	pending, pErr := st.GetPendingUpdateRequests(r.Context(), id)
	if pErr != nil {
		s.writeStoreError(w, r, pErr)
		return
	}
	for _, p := range pending {
		if p.UpdateName == updateName {
			// The `detail` stays even though it no longer distinguishes this
			// from update_name_used, which cleat#1416 removed. A caller that
			// learned to branch on it under cleat#1330 keeps working, and the
			// field still says which of the API's 409s this is -- the message
			// text is not a contract.
			//
			// This is the ONLY reason a repeat is refused now: one request per
			// name in flight at a time. It clears when the in-flight update is
			// answered, and the next request with the same name is accepted.
			//
			// AND IT IS A CHECK, NOT A CONSTRAINT, which is a real change and
			// is stated rather than glossed. This read and the INSERT below are
			// not atomic; before cleat#1416 the primary key on
			// (workflow_id, update_name) was the backstop, so two racing
			// requests produced one 409 and one row. Now they produce two rows,
			// two promises and two dispatches.
			//
			// Left that way deliberately. Under "an update is a request" two
			// concurrent requests ARE two requests, and each caller gets its
			// own answer -- which is the outcome this whole change is for. No
			// caller is stranded either way, because each row carries its own
			// request_id and its own promise. What is lost is only the
			// guarantee that the 409 fires; nothing depends on it firing.
			//
			// Closing the race properly would need a partial unique index on
			// (workflow_id, update_name) WHERE status = 'pending'. PostgreSQL
			// and SQL Server have those; MySQL has no filtered index, so it
			// would be a two-dialect guarantee documented as three. See
			// docs/reference/sdk-api.md, which says the same thing to callers.
			s.writeJSON(w, 409, map[string]string{
				"error":  "update already pending with name: " + updateName,
				"detail": "update_already_pending",
			})
			return
		}
	}

	// Generate a promise ID so the caller can track the update outcome.
	promiseID, err := generateUpdatePromiseID()
	if err != nil {
		s.writeStoreErrorDuring(w, r, "generating the update's promise id", err)
		return
	}

	// Create the update request in the database.
	// No update_name_used branch, and its absence is the point of cleat#1416.
	//
	// A name used to be consumed for the life of the workflow, because
	// (workflow_id, update_name) was the primary key and completion is an
	// UPDATE rather than a delete. cleat#1392 made all three dialects refuse
	// the second request identically, with a 409 carrying
	// detail=update_name_used, and said in its own commit that the refusal
	// would become UNREACHABLE rather than wrong if the name were later made
	// reusable. It is now reusable, so the branch is gone rather than dead.
	//
	// The pending guard above is what remains, and it is now the whole of the
	// concurrency control: one request per name may be in flight, and the next
	// one is accepted the moment that one is answered.
	// Record who made the request (cleat#4514, design rows 2 and 4), and get back the request id the
	// audit row is joined on (design row 7). A store that cannot record a caller is asked the old way
	// and notes nothing: nothing it returns names the row. caller was resolved above, with the header.
	requestID := ""
	if cs, ok := st.(engine.CallerRecordingStore); ok {
		var cErr error
		requestID, cErr = cs.CreateUpdateRequestWithCaller(r.Context(), id, updateName, payload, promiseID, caller)
		if cErr != nil {
			s.writeStoreError(w, r, cErr)
			return
		}
	} else if err := st.CreateUpdateRequest(r.Context(), id, updateName, payload, promiseID); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	// The audit join: the raw request id, which is the id the row carries. The history event's
	// update_request_id is the COMPOSITE key updateRequestKey builds, so the two share a name and not
	// a value; docs/reference/audit-log.md gives the procedure that extracts this id from it. A store
	// that records no caller returns no id, and nothing is noted.
	if requestID != "" {
		if b, nErr := json.Marshal(map[string]string{"update_request_id": requestID}); nErr == nil {
			auth.NoteAuditMetadata(r.Context(), string(b))
		}
	}

	// Create an associated promise record so the caller can poll for the result.
	if ps, ok := st.(engine.PromiseStore); ok {
		if pErr := ps.CreatePromise(r.Context(), id, "update:"+updateName, promiseID); pErr != nil {
			slog.Warn("failed to create promise for update", "worker_id", id, "update_name", updateName, "error", pErr)
		}
	}

	s.writeJSON(w, 202, UpdateReplyWire{PromiseID: promiseID})
}

// ---- Schedule API handlers ----

// handleSchedulesList handles GET /api/schedules and POST /api/schedules.
//
// The store is resolved BEFORE the method is matched, exactly as before: an
// unauthenticated PUT /api/schedules answers the store error (401/403), not 405.
// The resolved store is handed to the GET operation on its routeCall; create
// re-resolves it, which is what it has always done.
func (s *apiServer) handleSchedulesList(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	op := matchMethod(schedulesListRoute.ops, r.Method)
	if op == nil {
		s.writeError(w, 405, "method not allowed")
		return
	}
	op.serve(s, &routeCall{w: w, r: r, store: st})
}

// handleScheduleList serves GET /api/schedules.
//
// X-Cleat-Schedules-Guarded: true is written only on a complete 200, when (1) this worker serves the core guarded route
// (guardedLockColocated), (2) the read completed, and (3) the D-I gate admitted the request before the read and still
// does after it. Acquire is before the read and Recheck after it, so a generation that changes while the read runs is
// withheld. Those three are the only inputs: not the dialect, not a flag, not the repository's history.
func (s *apiServer) handleScheduleList(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore) {
	cov := plugin.AcquireScheduleListingCoverage(r.Context(), s.guardedLockColocated, s.acquireScheduleCoverage)
	defer cov.Release(r.Context())
	schedules, err := st.ListSchedules(r.Context())
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if schedules == nil {
		schedules = []engine.Schedule{}
	}
	// cleat#3001: a schedule names its target, so this route discloses an
	// `internal` definition's NAME without addressing a workflow -- and it is a
	// collection, so it cannot answer 404 for one member. The schedule is kept
	// and only its target's name is hidden: a cron-triggered internal workflow
	// is legitimate and its schedule must stay visible.
	if len(schedules) > 0 {
		internalNames, ierr := s.internalDefinitionNames(r.Context(), st)
		if ierr != nil {
			// Fail closed, as the run list does: an unreadable set would blank
			// nothing and disclose every internal name in the list. 503, as there.
			s.writeAccessCheckUnavailable(w, r, "which definitions are internal", ierr)
			return
		}
		hideInternalScheduleTargets(internalNames, schedules)
	}
	cov.MarkIfCovered(r.Context(), w.Header())
	s.writeJSON(w, 200, scheduleWiresFrom(schedules))
}

// handleSchedules routes /api/schedules/* requests.
//
// The store is resolved before the path is matched (as before), and the
// operations are the four mutation arms of schedulesSubtreeRoute. A path or
// method no operation takes is the 404 the switch's default arm wrote -- never a
// dispatcher-level 405, which is why the family's matchers carry the method.
func (s *apiServer) handleSchedules(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	parts, ok := routeSegments(r, schedulesSubtreeRoute.pattern)
	if !ok {
		s.writeError(w, 404, "not found")
		return
	}
	if len(parts) == 0 {
		s.handleSchedulesList(w, r)
		return
	}
	s.walkFamily(schedulesSubtreeRoute, w, r, parts, st)
}

func (s *apiServer) handleEnableSchedule(w http.ResponseWriter, r *http.Request, name string, st engine.WorkflowStore) {
	if err := st.SetScheduleEnabled(r.Context(), name, true); err != nil {
		s.writeScheduleError(w, r, "enable", name, err)
		return
	}
	s.writeJSON(w, 200, map[string]string{"status": "enabled"})
}

func (s *apiServer) handleDisableSchedule(w http.ResponseWriter, r *http.Request, name string, st engine.WorkflowStore) {
	if err := st.SetScheduleEnabled(r.Context(), name, false); err != nil {
		s.writeScheduleError(w, r, "disable", name, err)
		return
	}
	s.writeJSON(w, 200, map[string]string{"status": "disabled"})
}

// guardedScheduleBodyLimit bounds the body of the guarded schedule routes. The largest legal one is two short scalars.
const guardedScheduleBodyLimit = 4 << 10

// setEnabledGuardedRequest is the body of POST /api/schedules/{name}/set-enabled-guarded: both fields required, the incarnation the caller believes it is writing to (cleat#3552 S5e).
// Value fields, so the published schema says `boolean` and `integer` and not a nullable pair; ABSENT is a 400 here, detected by key presence in decodeSetEnabledGuarded.
type setEnabledGuardedRequest struct {
	Enabled     bool  `json:"enabled" cleat:"required"`
	Incarnation int64 `json:"incarnation" cleat:"required"`
}

// decodeSetEnabledGuarded reads the body of a guarded schedule write. A missing key, or one whose value is `null`, is an error (a zero value would be a different request: disable,
// or an incarnation no tenant has), then an unknown field, anything after the one object, and an incarnation below 1 (the sequence starts at 1: migrations/postgres/032) are.
// The error text is the 400's message and carries no input.
func decodeSetEnabledGuarded(raw []byte) (setEnabledGuardedRequest, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil || keys == nil {
		return setEnabledGuardedRequest{}, errors.New("invalid request body: one JSON object expected")
	}
	for _, k := range []string{"enabled", "incarnation"} {
		if v, ok := keys[k]; !ok || string(bytes.TrimSpace(v)) == "null" {
			return setEnabledGuardedRequest{}, fmt.Errorf("%s is required", k)
		}
	}
	var req setEnabledGuardedRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return setEnabledGuardedRequest{}, errors.New("invalid request body: expected {\"enabled\": <bool>, \"incarnation\": <integer>}")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return setEnabledGuardedRequest{}, errors.New("invalid request body: one JSON object expected")
	}
	if req.Incarnation <= 0 {
		return setEnabledGuardedRequest{}, errors.New("incarnation is required and must be a positive integer")
	}
	return req, nil
}

// handleSetScheduleEnabledGuarded handles POST /api/schedules/{name}/set-enabled-guarded (cleat#3552 S5e): /enable and /disable in one route, refused unless the tenant the request
// authenticated as still holds its id, decided under the tenant's admin.tenants row lock in the transaction that writes.
//
// EVERY REPLY CARRIES `"guarded": true`, the 400, 403, 404, 409, 413, 500 and 501 as much as the 200, and `X-Cleat-Tenant-Incarnation` when the key resolved to one. A reply without
// `guarded` came from a worker that has no such route. Order, and nothing past a refusal has run:
//
//  1. a worker with no tenant table (MySQL): 501, no `detail`;
//  2. a worker that cannot take the lock where the schedules are (sharded, or a store without GuardedScheduleStore): 501 `incarnation_lock_unavailable`, before the body is read;
//  3. the body: 400, or 413 past guardedScheduleBodyLimit;
//  4. guardIncarnation: 403 `incarnation_unauthenticated`, or an early 409 `incarnation_moved` when the key and the body name different incarnations (no transaction opened);
//  5. ONE transaction in the store: the lock, the locked compare of Ia with the row (409 `incarnation_moved`), the existence read (404) and the write.
//
// IT NEVER FALLS BACK TO THE UNGUARDED WRITE. The store is handed Ia, the incarnation the key authenticated as, not the body's: the body is compared only in step 4.
func (s *apiServer) handleSetScheduleEnabledGuarded(w http.ResponseWriter, r *http.Request, name string, st engine.WorkflowStore) {
	gw := &guardedReplyWriter{writeJSON: s.writeJSON, w: w}
	defer gw.finish()
	w = gw
	setTenantIncarnationHeader(w, r)

	if s.guardedNoTenantTable {
		s.writeError(w, http.StatusNotImplemented, "this dialect has no tenant row to lock, so a guarded write is not available")
		return
	}
	gs, ok := st.(engine.GuardedScheduleStore)
	if !s.guardedLockColocated || !ok {
		s.writeJSON(w, http.StatusNotImplemented, GuardedErrorWire{Error: "this worker cannot take the tenant lock where the schedules are written", Detail: "incarnation_lock_unavailable", Guarded: true})
		return
	}
	raw, ok := s.readBody(w, r, bodyLimit{guardedScheduleBodyLimit, "fixed for the guarded schedule endpoints and not moved by --max-body-size"})
	if !ok {
		return
	}
	req, err := decodeSetEnabledGuarded(raw)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ia, ok := s.guardIncarnation(w, r, req.Incarnation)
	if !ok {
		return
	}

	switch err := gs.SetScheduleEnabledGuarded(r.Context(), name, req.Enabled, ia); {
	case err == nil:
		status := "disabled"
		if req.Enabled {
			status = "enabled"
		}
		s.writeJSON(w, http.StatusOK, GuardedScheduleReplyWire{Status: status, Guarded: true})
	case errors.Is(err, engine.ErrIncarnationMoved):
		s.writeJSON(w, http.StatusConflict, GuardedErrorWire{Error: "the tenant no longer has the incarnation this request authenticated as", Detail: "incarnation_moved", Guarded: true})
	case errors.Is(err, engine.ErrIncarnationLockUnavailable):
		s.writeJSON(w, http.StatusNotImplemented, GuardedErrorWire{Error: "this worker cannot take the tenant lock where the schedules are written", Detail: "incarnation_lock_unavailable", Guarded: true})
	case errors.Is(err, engine.ErrScheduleNotFound):
		s.writeJSON(w, http.StatusNotFound, GuardedErrorWire{Error: fmt.Sprintf("no schedule named %q", name), Detail: "schedule_not_found", Guarded: true})
	default:
		s.writeStoreError(w, r, err)
	}
}

func (s *apiServer) handleDeleteSchedule(w http.ResponseWriter, r *http.Request, name string, st engine.WorkflowStore) {
	if err := st.DeleteSchedule(r.Context(), name); err != nil {
		s.writeScheduleError(w, r, "delete", name, err)
		return
	}
	s.writeJSON(w, 200, map[string]string{"status": "deleted"})
}

// handleCreateSchedule handles POST /api/schedules
func (s *apiServer) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodPost {
		s.writeError(w, 405, "method not allowed")
		return
	}
	var req ScheduleCreateRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	if req.Name == "" || req.Cron == "" || req.DefName == "" {
		s.writeError(w, 400, "name, cron, and def_name are required")
		return
	}
	// Validate before storing, not after. A cron expression that does not
	// parse used to be accepted here and then silently fall back to firing
	// daily, and an unloadable timezone would silently fall back to UTC --
	// both at some later point, in the scheduler, where there is no longer
	// anyone to report them to. 400 at the door is the only place the caller
	// can be told.
	if err := engine.ValidateCronExpr(req.Cron); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}
	if err := engine.ValidateTimezone(req.Timezone); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}
	if err := engine.ValidateMisfirePolicy(req.MisfirePolicy); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}
	if err := engine.ValidateOverlapPolicy(req.OverlapPolicy); err != nil {
		s.writeError(w, 400, err.Error())
		return
	}
	if req.CatchUpLimit < 0 {
		s.writeError(w, 400, "catch_up_limit must not be negative")
		return
	}
	// NextRunAt has to be computed here, the way `cleat schedule create`
	// computes it. The column is `NOT NULL DEFAULT now()`, but CreateSchedule
	// names it in the INSERT, so a zero time.Time is bound as year 1 rather
	// than falling back to the default -- and the scheduler selects on
	// `next_run_at <= now()`, which year 1 satisfies forever. A schedule
	// created through this handler therefore fired on the next scheduler tick
	// no matter what its cron expression said, and logged "schedule was too
	// far behind to catch up" with a backlog measured in centuries.
	//
	// The timezone is already validated above, so the ok result is not
	// actionable: LoadScheduleLocation falls back to UTC, which is what
	// scheduleTimezoneOrDefault would have stored anyway.
	loc, _ := engine.LoadScheduleLocation(req.Timezone)
	sch := engine.Schedule{
		Name:           req.Name,
		DefName:        req.DefName,
		EntryPoint:     req.EntryPoint,
		CronExpression: req.Cron,
		Input:          req.Input,
		// A new schedule is live, which after cleat#1702 is the zero value.
		NextRunAt:     engine.NextCronTimeIn(req.Cron, time.Now(), loc),
		Timezone:      req.Timezone,
		MisfirePolicy: req.MisfirePolicy,
		CatchUpLimit:  req.CatchUpLimit,
		OverlapPolicy: req.OverlapPolicy,
	}
	// The key is what lets this endpoint tell a retry from a name collision.
	// Without one it cannot be asked the question: both arrive as a second
	// create under a taken name, and both were answered `409 schedule_exists`
	// -- correct for the collision and wrong for the retry. cleat#1495.
	sch.IdempotencyKey = r.Header.Get("Idempotency-Key")

	err := st.CreateSchedule(r.Context(), sch)
	switch {
	case err == nil:
		s.writeJSON(w, 201, withReplayFlag(map[string]any{"status": "created"}, false))
	case errors.Is(err, engine.ErrScheduleIdempotentReplay):
		// THE ORIGINAL RESPONSE, not a different one. cleat#1169's policy is
		// that a duplicate returns what the first call returned plus the flag,
		// so a caller that never thinks about retries stays correct and one
		// that cares opts in to noticing.
		s.writeJSON(w, 201, withReplayFlag(map[string]any{"status": "created"}, true))
	case errors.Is(err, engine.ErrIdempotencyKeyInputMismatch):
		// Same `detail` string as the start handler's branch, deliberately: a
		// client branching on it should not need to know which endpoint it
		// called to recognise the case. cleat#1170.
		s.writeJSON(w, 409, map[string]string{
			"error":  err.Error(),
			"detail": "idempotency_key_input_mismatch",
		})
	default:
		// ErrScheduleExists still lands here and still means what it always
		// meant -- somebody else's name is in the way. It is no longer
		// conscripted to answer "I am retrying my own request".
		s.writeScheduleError(w, r, "create", req.Name, err)
	}
}

// writeScheduleError classifies a schedule store failure instead of reporting
// every one as a server fault carrying whatever the driver said.
//
// It was `writeError(w, 500, err.Error())`, which had three problems at once
// (cleat#996). A caller reusing a schedule name got a 500, so a client could
// not tell its own mistake from cleat being broken and an operator's dashboard
// counted it as an outage. The response body carried the raw driver text --
// `pq: duplicate key value violates unique constraint "workflow_schedules_pkey"
// (23505)` -- leaking the schema. And that text is dialect-specific, so it was
// not parseable either: the same condition reads differently on MySQL and SQL
// Server, which is the one job a machine-readable error has.
//
// The shape is handleAdminOpError's, deliberately: typed sentinels through
// errors.Is, a stable `detail` discriminator so a client can tell two 409s
// apart without reading prose, and 500 reserved for the genuinely
// unclassified. As that function's own comment puts it, an unclassified error
// is a real server fault rather than a refusal nobody got round to labelling.
//
// The unclassified branch no longer echoes err.Error(). It logs the detail
// server-side, where an operator can read it, and answers a fixed message --
// so a driver string cannot reach a client through the default path either,
// which is where it reached one before.
func (s *apiServer) writeScheduleError(w http.ResponseWriter, r *http.Request, op, name string, err error) {
	switch {
	case errors.Is(err, engine.ErrScheduleNotFound):
		// 404 rather than 500, and rather than the 200 this was until
		// cleat#1297: a name that does not exist is the caller's mistake, and
		// answering success to it tells an operator mid-incident that a
		// schedule is disabled while it keeps firing.
		//
		// A cross-tenant attempt arrives here and is answered the same way.
		// Every store statement is scoped by tenant_id, so tenant B asking
		// about tenant A's schedule finds no row -- and "not found" is also
		// the response that leaks least, being indistinguishable from a name
		// nobody has ever used.
		s.writeJSON(w, 404, map[string]string{
			"error":  fmt.Sprintf("no schedule named %q", name),
			"detail": "schedule_not_found",
		})
	case errors.Is(err, engine.ErrScheduleExists):
		s.writeJSON(w, 409, map[string]string{
			"error":  fmt.Sprintf("a schedule named %q already exists", name),
			"detail": "schedule_exists",
		})
	default:
		// slog directly, as the concurrency-key handler above does -- apiServer
		// carries no logger of its own.
		slog.ErrorContext(r.Context(), "schedule operation failed",
			"op", op, "schedule", name, "error", err)
		s.writeError(w, 500, "schedule "+op+" failed")
	}
}

// handleDefinitions handles GET /api/definitions
func (s *apiServer) handleDefinitions(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, 405, "method not allowed")
		return
	}

	defs, err := st.ListWorkflowDefs(r.Context(), "")
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}

	// cleat#1986 slice 2b: this route enumerates every definition the caller's
	// tenant owns, so it discloses an `internal` one -- its name, its versions
	// and its active-instance counts. Same class as the run list and the
	// OpenAPI document: filtered rather than refused, because a collection
	// cannot answer 404 for one of its members.
	defs = withoutInternalDefs(defs)

	// Load memory stats for enrichment.
	memoryStats := make(map[string]*engine.WorkflowMemoryStats)
	if stats, err := st.LoadMemoryStats(r.Context()); err == nil {
		for i := range stats {
			memoryStats[stats[i].DefName] = &stats[i]
		}
	}

	var response []WorkflowDefSummaryWire
	for _, def := range defs {
		count, _ := st.CountActiveInstances(r.Context(), def.Name, def.Version)
		dr := WorkflowDefSummaryWire{
			Name:       def.Name,
			Version:    def.Version,
			ABIVersion: def.ABIVersion,
			MinVersion: def.MinVersion,
			CreatedAt:  def.CreatedAt,
			// json:"deprecated" is kept and DERIVED from disabled_at, so
			// cleat#1702's column split carries no HTTP break -- the API
			// break in that issue is reserved for workflow_schedules.
			// "deprecated" here has always meant admission control, which is
			// what disabled_at now carries; gc_eligible is deliberately not
			// exposed, because nothing outside the worker decides collection.
			Deprecated:      def.Disabled(),
			ActiveInstances: count,
		}
		if ms, ok := memoryStats[def.Name]; ok {
			// The wire type, not the storage pointer: with *engine.WorkflowMemoryStats
			// the emitter would inline the storage struct instead of publishing the
			// nullable $ref.
			mem := WorkflowMemoryStatsWire(*ms)
			dr.Memory = &mem
		}
		response = append(response, dr)
	}
	if response == nil {
		response = []WorkflowDefSummaryWire{}
	}
	s.writeJSON(w, 200, response)
}

// deployErrorClassification is how the upload API answers one class of
// DeployWorkflowDef error.
type deployErrorClassification struct {
	Status int
	Body   map[string]any
	LogMsg string
}

// classifyDeployError maps the errors DeployWorkflowDef answers specifically. ok=false
// means "not one of these" and the caller keeps its existing 500 path. Pure, so every
// status is testable without a store.
//
// Five arms: cleat#4545's no-op, which is a SUCCESS and therefore 200, and the four
// refusals this handler has always answered with 409 -- in-use (cleat#3497),
// deploy-in-progress (cleat#3547), library member (cleat#3540), and a name under a
// published library's prefix (cleat#3629, D59). Dropping the fourth would turn that
// refusal into a 500.
//
// The slog calls stay in the handler rather than here: a function returning a
// classification cannot log with the request's name/version/error. LogMsg carries the
// message text so the handler keeps one log line per outcome.
func classifyDeployError(err error) (deployErrorClassification, bool) {
	switch {
	case errors.Is(err, engine.ErrSortableStateKeysInvalid),
		errors.Is(err, engine.ErrSortableStateKeysUnsupported),
		errors.Is(err, engine.ErrSortableStateKeysIsolation):
		return deployErrorClassification{Status: http.StatusBadRequest,
			Body: map[string]any{"error": err.Error()}, LogMsg: "sortable state keys refused"}, true
	case errors.Is(err, engine.ErrSortableStateKeysImmutable):
		return deployErrorClassification{Status: http.StatusConflict,
			Body: map[string]any{"error": err.Error()}, LogMsg: "sortable state keys conflict"}, true
	}
	var unchanged *engine.WorkflowDefUnchangedError
	if errors.As(err, &unchanged) {
		body := map[string]any{
			"status":  "unchanged",
			"name":    unchanged.Name,
			"version": unchanged.Version,
		}
		if unchanged.Digest != "" {
			body["source_digest"] = unchanged.Digest
		}
		return deployErrorClassification{
			Status: http.StatusOK,
			Body:   body,
			LogMsg: "deploy workflow def unchanged: the source digest matches what is deployed",
		}, true
	}
	// cleat#3497: an explicit version whose bytes differ, with runs still open on
	// it, is refused (engine/workflow_def_replacement.go). A conflict with the
	// state of the definition, not a server fault. The way out is a build with a
	// higher --version: the version of an upload is the binary's stamp, so a new
	// version needs a new stamp, and leaving "version" out would only name the same
	// version again. (Until cleat#3513 this handler took the next free number when
	// "version" was left out and never read the stamp, which made a row no worker
	// would run; the hint then said the opposite of this.) There is no force field
	// on this API on purpose -- see the note above on not widening its surface;
	// a deliberate hot-fix goes through `cleat deploy --force`.
	if errors.Is(err, engine.ErrWorkflowDefInUse) {
		return deployErrorClassification{
			Status: http.StatusConflict,
			Body:   map[string]any{"error": err.Error() + `; build the new bytes with a higher --version and upload them with that same "version", so the open runs keep the code they started on`},
			LogMsg: "deploy workflow def refused: open runs on that version",
		}, true
	}
	// cleat#3547: another deploy of this name and version holds the cross-shard deploy lock and
	// did not finish within the bound. A conflict with a deploy in flight, not a server fault;
	// the error says nothing was written and to run it again.
	if errors.Is(err, engine.ErrWorkflowDefDeployInProgress) {
		return deployErrorClassification{
			Status: http.StatusConflict,
			Body:   map[string]any{"error": err.Error()},
			LogMsg: "deploy workflow def refused: another deploy of that version is in progress",
		}, true
	}
	// cleat#3540: the tenant's row for this name and version was installed from
	// a library, so it holds no bytes and cannot be given any. A conflict with
	// the state of the definition, like the open-runs refusal above, and the
	// error says what to do (install a newer library version), so it needs no
	// hint appended.
	if errors.Is(err, engine.ErrWorkflowDefIsLibraryMember) {
		return deployErrorClassification{
			Status: http.StatusConflict,
			Body:   map[string]any{"error": err.Error()},
			LogMsg: "deploy workflow def refused: installed from a library",
		}, true
	}
	// cleat#3629 (owner decision D59): the name starts with a published library's prefix.
	// A conflict with what is published, like the refusal above; the error says what to do.
	if errors.Is(err, engine.ErrWorkflowNameUnderLibraryPrefix) {
		return deployErrorClassification{
			Status: http.StatusConflict,
			Body:   map[string]any{"error": err.Error()},
			LogMsg: "deploy workflow def refused: under a published library's prefix",
		}, true
	}
	return deployErrorClassification{}, false
}

// noEntryPointMessage is the 400 body for cleat#5315. It names what is wrong and both fixes: the
// build that records entry points, and the override for a deployment where every start names its
// entry point. Tests assert the substrings "declares no entry point", "cleat build",
// "--allow-no-entry-point" and "allow_no_entry_point".
const noEntryPointMessage = "the module's cleat.metadata declares no entry point and the module exports no handle_* function, " +
	"so a workflow start that names no entry point cannot run it; " +
	"rebuild it with `cleat build`, which records the entry points (if that build printed " +
	"\"could not compute an entry point schema\", fix what that warning names first; for Python, usually that cleat_sdk is not importable); " +
	"or, if every start names its entry point, deploy it anyway with `cleat deploy --allow-no-entry-point` " +
	"or \"allow_no_entry_point\": true in the POST /api/definitions body"

// deployFirstHandleExport is firstHandleExport for a deploy: an upload is untrusted bytes, and
// firstHandleExport (setup.go) has no bounds checks (decodeULEB128 indexes past the end of a
// truncated section) and reads a component's section id 7, a type section, as if it were an export
// section. A panic here counts as "no handle_* export", so the caller refuses or applies the
// override rather than failing the request.
func deployFirstHandleExport(b []byte) (name string) {
	defer func() {
		if recover() != nil {
			name = ""
		}
	}()
	return firstHandleExport(b)
}

func (s *apiServer) handleCreateDefinition(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.TenantIDFromContext(r.Context()); s.requireAuth && !ok {
		s.writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}

	// This one said "body too large" under a 400 -- the message and the status
	// contradicting each other in a single response, on the WASM upload, which
	// is the most legitimate 413 in the API. cleat#1338.
	//
	// The decode is strict (cleat#5318): an unknown field or data after the object is
	// a 400 and nothing is stored, so a misspelt override name cannot read as false.
	var req createDefRequest
	if !s.decodeStrictJSONBody(w, r, s.definitionBodyLimit(), &req) {
		return
	}

	if req.Name == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name is required"})
		return
	}
	if req.WASMBase64 == "" {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "wasm_bytes_base64 is required"})
		return
	}

	// Before anything is written, and before the plugin gate and the capability
	// admission (which can write an override row): a value the store cannot hold is
	// the caller's, so it is a 400 here rather than a 5xx from the store.
	if err := validateUploadFields(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	wasmBytes, err := base64.StdEncoding.DecodeString(req.WASMBase64)
	if err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid base64: " + err.Error()})
		return
	}

	capMB := effectiveLimits(s.worker, s.maxBodySize, s.maxPriorityMagnitude).WasmMemoryMaxMB
	if err := engine.ValidateWorkflowMaxMemoryMB(req.MaxMemoryMB, capMB, wasmBytes); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}

	ctx := r.Context()

	// The version of a definition is the version its binary is stamped with
	// (cleat#3513). The worker's pre-flight returns a run to the queue when the
	// binary's stamp differs from its row's version, so a row numbered anything but
	// the stamp is a version that can never run. This handler used to take the next
	// free number when "version" was left out and store the binary untouched, which
	// for a default build (stamp 1) uploaded twice made row 2 with a binary that says
	// 1; and a stamp of 0, which `cleat build` and `cleat deploy` refuse, was stored
	// as row 1 and never ran either. Measured, with a real worker, on cleat#3513.
	//
	// ReadMetadata does not validate, so a stamp that is not positive reaches here and
	// is refused here. A binary with no metadata at all keeps the old behaviour (the
	// next free number): the worker skips its pre-flight when it cannot read a stamp.
	meta, metaErr := wasm.ReadMetadata(wasmBytes)
	version := req.Version
	if metaErr == nil {
		stamp := meta.WorkflowVersion
		if stamp <= 0 {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf(
				"the binary is stamped version %d, and a version must be positive; rebuild it with --version N, N >= 1", stamp)})
			return
		}
		if req.Version > 0 && req.Version != stamp {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf(
				"version %d was requested but the binary is stamped version %d, and a worker only runs a binary under the version it is stamped with; "+
					"leave \"version\" out to deploy it as version %d, or rebuild it with --version %d", req.Version, stamp, stamp, req.Version)})
			return
		}
		version = stamp
		// cleat#5315. The same predicate determineEntryPoint fails on for a start that names no
		// entry point: nothing declared and no handle_* export. Before anything is written, so a
		// refusal leaves no row. A module whose metadata cannot be read (the else branch) is not
		// asked, as before.
		if len(meta.EntryPoints) == 0 && deployFirstHandleExport(wasmBytes) == "" {
			if !req.AllowNoEntryPoint {
				s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": noEntryPointMessage})
				return
			}
			slog.WarnContext(r.Context(), "deploying a module that declares no entry point and exports no handle_* function (allow_no_entry_point)",
				"name", req.Name, "version", version, "allow_no_entry_point", true)
		}
	} else if version <= 0 {
		defs, err := st.ListWorkflowDefs(ctx, req.Name)
		if err == nil {
			for _, d := range defs {
				if d.Version >= version {
					version = d.Version + 1
				}
			}
		}
		if version <= 0 {
			version = 1
		}
	}

	// cleat#1986 slice 2c-ii. createDefRequest carries no exposure class -- the
	// upload API has never had one -- so there is nothing a caller can TIGHTEN
	// with, and the artifact's own source declaration is the only class this
	// route can honour. Before this it stored `auth` for every upload, including
	// one whose source declares `internal`, which is the fail-open half of the
	// gap: the column said reachable while the source said otherwise. Adding a
	// request field would be a decision about this API's surface, not a
	// consequence of the rule, so it is deliberately not made here.
	declared := engine.ExposureClass("")
	if metaErr == nil {
		declared = engine.ExposureClass(meta.Exposure)
	}

	// The per-tenant operator opt-in (cleat#1986's enforcement slice). This is
	// a one-line call-site update forced by ResolveDeployableExposure's
	// signature change, scoped to exactly that -- cmd/cleat-worker/ is WS-3's
	// zone, and leaving this call uncompilable (or, worse, silently hardcoding
	// false forever) would be strictly worse than the one-line touch. Proposed
	// as this diff, then cleared by WS-3 reviewing it on PR #3154 before the PR
	// landed. tid is already in scope from the request's auth context; a store
	// that does not implement the reader is treated as "not opted in" (see
	// TenantExposurePolicyReader's doc comment).
	tidUUID, tidOK := auth.TenantIDFromContext(r.Context())
	tid := ""
	if tidOK {
		tid = tidUUID.String()
	}
	tenantAllowsPublic := false
	if reader, ok := st.(engine.TenantExposurePolicyReader); ok && tid != "" {
		allowed, aerr := reader.AllowsPublicExposure(r.Context(), tid)
		if aerr != nil {
			s.writeStoreErrorDuring(w, r, "checking the tenant's public exposure opt-in", aerr)
			return
		}
		tenantAllowsPublic = allowed
	}

	exposure, expErr := engine.ResolveDeployableExposure(declared, "", tenantAllowsPublic, tid)
	if expErr != nil {
		// 400 rather than 500: this is the caller's artifact that cannot be
		// stored, and the message names which class and why.
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": expErr.Error()})
		return
	}

	// cleat#3600. Before anything is written: a refusal leaves no row.
	if s.refusePluginDeps(w, r, req.Name, version, engine.BinaryPluginDeps(wasmBytes), req.PluginDeps, req.AllowMissingPlugins) {
		return
	}

	// cleat#4946 §9.9 item 2. After the plugin gate, so a plugin refusal writes no capability
	// override, and before DeployWorkflowDef, so a capability refusal leaves no row either.
	// unmeasured is the §9.10 payload for the success body when the required set could not be
	// judged; nil when it was known.
	unmeasured, refused := s.capabilityAdmission(w, r, req.Name, version, wasmBytes, req.AllowMissingCapabilities)
	if refused {
		return
	}

	// ABI and minimum compatible version come from the binary's stamp, each field on
	// its own, and are 1 when the metadata is unreadable or the value is outside
	// [1, MaxInt32] (metadataInt). Never refused: an upload accepted before is still
	// accepted.
	var stampABI, stampMin int // meta is nil when metaErr != nil
	if metaErr == nil {
		stampABI, stampMin = meta.ABIVersion, meta.MinCompatibleVersion
	}
	def := &engine.WorkflowDef{
		Name:              req.Name,
		Version:           version,
		WASMBytes:         wasmBytes,
		ABIVersion:        metadataInt(metaErr == nil, stampABI),
		MinVersion:        metadataInt(metaErr == nil, stampMin),
		PluginDeps:        req.PluginDeps,
		Exposure:          exposure,
		TaskQueue:         req.TaskQueue,
		MaxHistoryLength:  req.MaxHistoryLength,
		MaxMemoryMB:       req.MaxMemoryMB,
		EntryPointSchemas: req.EntryPointSchemas,
		SortableStateKeys: req.SortableStateKeys,
	}

	if err := st.DeployWorkflowDef(ctx, def); err != nil {
		// The 409 arm that used to be here is gone with the shared namespace it
		// existed for: a name another tenant holds is no longer a conflict,
		// because each tenant has its own (tenant_id, name, version) row and a
		// deploy simply creates or updates the caller's own. IMPROVEMENT-PLAN
		// 3.77 / D7.
		//
		// cleat#4545 could not fold these into one arm without turning the no-op into a
		// failure: its answer is 200, and the four refusals are 409. classifyDeployError
		// is exhaustive over them, so none falls into the 500 path below.
		if c, ok := classifyDeployError(err); ok {
			if c.Status == http.StatusOK {
				keys, lookupErr := engine.WorkflowDefSortableStateKeys(ctx, st, def.Name, def.Version)
				if lookupErr != nil {
					s.writeStoreErrorDuring(w, r, "reading the deployed sortable state keys", lookupErr)
					return
				}
				c.Body["sortable_state_keys"] = keys
				slog.Info(c.LogMsg, "name", def.Name, "version", def.Version)
			} else {
				slog.Warn(c.LogMsg, "name", def.Name, "version", def.Version, "error", err)
			}
			// §9.10: the deploy RESPONSE carries capability_check, and an identical redeploy
			// succeeds through here with its own 200 body, before the 201 body below exists.
			if c.Status == http.StatusOK && unmeasured != nil {
				c.Body["capability_check"] = unmeasured
			}
			s.writeJSON(w, c.Status, c.Body)
			return
		}
		slog.Error("deploy workflow def failed", "error", err)
		s.writeStoreErrorDuring(w, r, "deploying the workflow definition", err)
		return
	}

	// Invalidate WASM cache
	s.worker.wasmCache.remove(fmt.Sprintf("%s:%d", def.Name, def.Version))

	keys, err := engine.WorkflowDefSortableStateKeys(ctx, st, def.Name, def.Version)
	if err != nil {
		s.writeStoreErrorDuring(w, r, "reading the deployed sortable state keys", err)
		return
	}
	body := map[string]any{
		"sortable_state_keys": keys,
		"name":                def.Name,
		"version":             def.Version,
		"plugin_deps":         def.PluginDeps,
		"created":             true,
	}
	if unmeasured != nil {
		body["capability_check"] = unmeasured
	}
	s.writeJSON(w, http.StatusCreated, body)
}

// generateUpdatePromiseID creates a unique ID for tracking an update's outcome.
func generateUpdatePromiseID() (string, error) {
	b := make([]byte, 16)
	_, err := rand.Read(b)
	if err != nil {
		return "", err
	}
	return "upd-" + hex.EncodeToString(b), nil
}

// getPluginDB returns the plugin DB adapter, using pluginDB if available
// (separate pool), falling back to the main db otherwise.
//
// The dialect is a REQUIRED PARAMETER rather than a field the caller may set,
// because Rebind on the zero Dialect is a no-op that looks exactly like a
// working rewrite -- statements pass through untouched and every test that
// runs on PostgreSQL still passes. A constructor that can be called correctly
// by accident and incorrectly by omission is the shape this repository keeps
// paying for, so omission is made impossible at compile time instead.
func getPluginDB(db, pluginDB *sql.DB, dialect plugin.Dialect) *engine.SQLDBAdapter {
	if pluginDB != nil {
		return &engine.SQLDBAdapter{DB: pluginDB, Dialect: dialect}
	}
	return &engine.SQLDBAdapter{DB: db, Dialect: dialect}
}

// getPluginReadOnlyDB returns the read-only plugin DB adapter, using pluginDB
// if available (separate pool), falling back to the main db otherwise.
func getPluginReadOnlyDB(db, pluginDB *sql.DB, dialect plugin.Dialect) *engine.ReadOnlyDB {
	if pluginDB != nil {
		return &engine.ReadOnlyDB{Inner: pluginDB, Dialect: dialect}
	}
	return &engine.ReadOnlyDB{Inner: db, Dialect: dialect}
}

// ---- Rate limiter ----

// ipRateLimiter provides per-IP token-bucket rate limiting using a sync.Map
// with periodic cleanup of stale entries.
type rateLimiterEntry struct {
	limiter  *rate.Limiter
	lastUsed time.Time
}

type ipRateLimiter struct {
	mu     sync.Mutex
	limits map[string]*rateLimiterEntry
	rate   rate.Limit
	burst  int
	stopCh chan struct{}
}

func newIPRateLimiter(r rate.Limit, burst int) *ipRateLimiter {
	rl := &ipRateLimiter{
		limits: make(map[string]*rateLimiterEntry),
		rate:   r,
		burst:  burst,
		stopCh: make(chan struct{}),
	}
	// Background cleanup: every 10 minutes remove limiter entries that
	// have not been used in the last hour.
	go func() {
		// cleat#1769. Map iteration and time arithmetic under a mutex, in a
		// loop that runs for the worker's whole life: a panic here took the
		// process down. slog.Default() because neither this constructor nor
		// ipRateLimiter carries a logger, matching idempotencyCleanupLoop.
		defer recoverBackgroundGoroutine(slog.Default(), "", "ip-rate-limiter-cleanup")
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				rl.mu.Lock()
				now := time.Now()
				for ip, entry := range rl.limits {
					if now.Sub(entry.lastUsed) > time.Hour {
						delete(rl.limits, ip)
					}
				}
				rl.mu.Unlock()
			case <-rl.stopCh:
				return
			}
		}
	}()
	return rl
}

func (rl *ipRateLimiter) stop() {
	close(rl.stopCh)
}

func (rl *ipRateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	entry, ok := rl.limits[ip]
	if !ok {
		entry = &rateLimiterEntry{
			limiter: rate.NewLimiter(rl.rate, rl.burst),
		}
		rl.limits[ip] = entry
	}
	entry.lastUsed = time.Now()
	return entry.limiter.Allow()
}

// clientIP extracts the client IP from the request, preferring the
// X-Forwarded-For header when present.
func clientIP(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		parts := strings.Split(fwd, ",")
		return strings.TrimSpace(parts[0])
	}
	// Strip port from RemoteAddr.
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// keyedRateLimiter provides per-key token-bucket rate limiting. Each key
// (tenant UUID, API key hash, etc.) gets its own rate.Limiter with the given
// rate and burst. Includes periodic cleanup of stale entries.
type keyedRateLimiter struct {
	mu     sync.Mutex
	limits map[string]*rateLimiterEntry
	stopCh chan struct{}
}

func newKeyedRateLimiter() *keyedRateLimiter {
	rl := &keyedRateLimiter{
		limits: make(map[string]*rateLimiterEntry),
		stopCh: make(chan struct{}),
	}
	go func() {
		// cleat#1769, same shape as newIPRateLimiter's cleanup above.
		defer recoverBackgroundGoroutine(slog.Default(), "", "keyed-rate-limiter-cleanup")
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				rl.mu.Lock()
				now := time.Now()
				for key, entry := range rl.limits {
					if now.Sub(entry.lastUsed) > time.Hour {
						delete(rl.limits, key)
					}
				}
				rl.mu.Unlock()
			case <-rl.stopCh:
				return
			}
		}
	}()
	return rl
}

func (rl *keyedRateLimiter) stop() {
	close(rl.stopCh)
}

// allow checks whether the key has a token available. If the key has no
// existing limiter, one is created with the given rate and burst.
func (rl *keyedRateLimiter) allow(key string, r rate.Limit, burst int) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	entry, ok := rl.limits[key]
	if !ok {
		entry = &rateLimiterEntry{
			limiter: rate.NewLimiter(r, burst),
		}
		rl.limits[key] = entry
	}
	entry.lastUsed = time.Now()
	return entry.limiter.Allow()
}

// write429 sends a JSON 429 Too Many Requests response.
func write429(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusTooManyRequests)
	json.NewEncoder(w).Encode(map[string]any{
		"error":          msg,
		"retry_after_ms": 1000,
	})
}

// rateLimitMiddleware returns an HTTP middleware that rate-limits requests
// per client IP, and optionally per tenant. On rate limit exceeded, it returns
// HTTP 429 with a JSON error body and a Retry-After header.
func rateLimitMiddleware(ipLim *ipRateLimiter, tenantLim *keyedRateLimiter, tenantRate rate.Limit, tenantBurst int) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Tier 1: IP-based rate limit (always active).
			if !ipLim.allow(clientIP(r)) {
				write429(w, "rate limit exceeded")
				return
			}
			// Tier 2: per-tenant rate limit (only when configured).
			if tenantRate > 0 {
				if tid, ok := auth.TenantIDFromContext(r.Context()); ok {
					if !tenantLim.allow(tid.String(), tenantRate, tenantBurst) {
						write429(w, "tenant rate limit exceeded")
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ---- Throughput gauge state ----
var (
	lastReplayStepCount int64
	lastFreshStepCount  int64
	lastFreshCallCount  int64
	lastThroughputTime  time.Time
)

// updateThroughputGauges computes the current replay and fresh step throughput
// from the atomic step counters in the host package and sets the gauges.
func updateThroughputGauges() {
	now := time.Now()
	elapsed := now.Sub(lastThroughputTime).Seconds()
	if elapsed < 1 {
		return
	}
	replayCur := engine.ReplayStepCount()
	freshStepCur := engine.FreshStepCount()
	freshCallCur := engine.FreshCallCount()
	if lastThroughputTime.IsZero() {
		lastReplayStepCount = replayCur
		lastFreshStepCount = freshStepCur
		lastFreshCallCount = freshCallCur
		lastThroughputTime = now
		return
	}
	replayDelta := float64(replayCur - lastReplayStepCount)
	freshCallDelta := float64(freshCallCur - lastFreshCallCount)
	if globalWorker != nil && globalWorker.Metrics != nil {
		globalWorker.Metrics.SetReplayThroughput(context.Background(), replayDelta/elapsed)
		globalWorker.Metrics.SetFreshThroughput(context.Background(), freshCallDelta/elapsed)
		globalWorker.Metrics.SetFreshStepCount(context.Background(), freshStepCur)
		globalWorker.Metrics.SetReplayStepCount(context.Background(), replayCur)
	}
	lastReplayStepCount = replayCur
	lastFreshStepCount = freshStepCur
	lastFreshCallCount = freshCallCur
	lastThroughputTime = now
}
