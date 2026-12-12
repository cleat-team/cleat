package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// registerRoutes attaches all API routes to the given mux.
//
// This is the ONLY route table. It used to be one of two: main() registered its
// own set inline and reached this function not at all, so `/api/instances/...`
// and every `/api/admin/instances/...` route -- instance state, event history,
// force-complete, force-fail, re-replay, step resolve -- existed on the table
// the tests drove and on no table the binary served. Seven endpoints, one of
// them documented in CHANGELOG.md as a shipped operator feature, none of them
// reachable since app.go was written (ce48f18). `--enable-admin-api` gated a
// handler nothing routed to.
//
// Nothing reported it because of the SPA fallback below, which answered every
// unmatched path -- `/api/` included -- with 200 and index.html. A JSON client
// asking for a missing endpoint got HTML and a parse error naming nothing,
// rather than a 404 naming the path.
func registerRoutes(mux *http.ServeMux, api *apiServer) *http.ServeMux {
	// /healthz is /livez under its old name (cleat#2007); the other two are the split it was standing in for.
	mux.HandleFunc("/livez", api.handleLivez)
	mux.HandleFunc("/readyz", api.handleReadyz)
	mux.HandleFunc("/healthz", api.handleHealthz)
	mux.HandleFunc("/api/admin/health", api.adminAPIOnly(api.handleAdminHealth))
	// The tier capability advertisement (cleat#4946 slice 1): the operator-contract
	// view of what THIS process claims to serve. Worker-level, like /api/admin/health.
	mux.HandleFunc("/api/admin/capabilities", api.adminAPIOnly(api.handleCapabilities))
	mux.HandleFunc("/metrics", handleMetrics)
	// Every /api/admin/ route is registered through adminAPIOnly: they are gated on --enable-admin-api,
	// which is off by default, and answer 404 while it is off (cleat#2267). See docs/operations/admin-api.md
	// for which of them are worker-level and which tenant-scoped, and
	// TestEveryAdminRouteIsAbsentUntilTheAdminAPIIsEnabled, which reads this file for the registrations and
	// fails on one that is not gated.
	mux.HandleFunc("/api/admin/drain", api.adminAPIOnly(api.handleDrain))
	// Tenant provisioning (cleat#3552): create is the collection, confirm is under the tenant
	// subtree registered further down. Both need an OPERATOR credential, not merely a key.
	mux.HandleFunc("/api/admin/tenants", api.adminAPIOnly(api.handleProvisionTenant))
	mux.HandleFunc("/api/admin/retention/sweep", api.adminAPIOnly(api.handleRetentionSweep))
	// A tenant managing its OWN keys (cleat#3552, B2c). Tenant plane: an operator credential cannot reach
	// these, and they refuse when authentication is off.
	mux.HandleFunc("/api/keys", api.handleKeys)
	mux.HandleFunc("/api/keys/", api.handleKeyByID)
	mux.HandleFunc("/api/tenant/policy", api.handleTenantPolicy)
	// Schedule routes before workflow routes so /api/schedules is not caught
	// by /api/workflows/.
	mux.HandleFunc("/api/schedules/", api.handleSchedules)
	mux.HandleFunc("/api/schedules", api.handleSchedulesList)
	// cleat#1986 slice 2b: where an `internal` workflow definition stops being
	// reachable, and where it deliberately does not.
	//
	// IN, enforced below this line: every /api/workflows/... route, the runs
	// list, GET /api/definitions, /api/openapi.json, and /api/instances/... . An
	// internal definition answers the SAME 404 a route gives for a workflow that
	// does not exist, so its existence is not disclosed; the collection routes
	// OMIT it instead, because a list is not addressing one member.
	//
	// OUT, on purpose, and these are decisions rather than omissions:
	//   * /api/admin/* and /api/dead-letters* -- operator surfaces. An operator
	//     must still read an internal run's history, reach its DLQ entry and
	//     cancel it. Exposure governs ingress, not administration, and a guard
	//     here would strand exactly the runs it exists to rescue.
	//   * /api/schedules* -- a schedule references a definition BY NAME, so a
	//     schedule for an internal definition discloses that name. Deliberately
	//     not filtered: a cron-triggered internal workflow is legitimate and
	//     arguably should have a schedule, so the fix may be to hide the name
	//     rather than the schedule. Filed as cleat#3001, which is the general
	//     form -- an internal definition's NAME is still disclosed on routes
	//     that do not address a workflow, /metrics among them.
	mux.HandleFunc("/api/workflows/", api.handleWorkflows)
	mux.HandleFunc("/api/workflows", api.handleWorkflowsList)
	mux.HandleFunc("/api/dead-letters/", api.handleDeadLetters)
	mux.HandleFunc("/api/dead-letters", api.handleDeadLettersList)

	// Workflow definitions.
	mux.HandleFunc("GET /api/definitions", api.handleDefinitions)
	mux.HandleFunc("POST /api/definitions", api.handleCreateDefinition)

	// Install a published workflow library bundle for the caller's own tenant
	// (cleat#3540). Callable with the tenant's own key; publishing is not a route.
	mux.HandleFunc("POST /api/libraries/{library}/install", api.handleInstallLibrary)

	// What the caller's tenant holds, and what is published (cleat#3627). Read-only, callable
	// with the tenant's own key. Two paths so no library name can collide with a reserved word.
	mux.HandleFunc("GET /api/library-installs", api.handleListLibraryInstalls)
	mux.HandleFunc("GET /api/libraries", api.handleListLibraries)

	// The per-tenant OpenAPI document (cleat#2913). A metadata read like
	// GET /api/definitions above -- assembled from workflow_defs, not a read
	// through a durable run, so it is not Tier C.
	//
	// Registered with an exact path and no method prefix, matching the
	// /api/workflows family it reads from: the handler answers a non-GET
	// itself, the same way handleWorkflowsList does. A method-prefixed
	// pattern would make that check unreachable -- a branch that can never
	// decide anything -- so the two styles are not interchangeable here.
	mux.HandleFunc("/api/openapi.json", api.handleOpenAPIDocument)

	// Version management.
	//
	// api.scopedStore, not api.store: store is the process-wide connection
	// opened at boot against the default tenant, and passing it here served
	// every caller's version read and -- worst -- POST
	// /api/versions/<name>/<v>/purge from the default tenant's data regardless
	// of who authenticated.
	engine.RegisterVersionHandler(mux, api.scopedStore)

	// Instance inspection endpoints (always on behind auth).
	mux.HandleFunc("/api/instances/", api.handleInstancesRoutes)

	// Admin API endpoints: tenant-scoped (callerOwnsTarget, in api_admin.go), and gated like the rest.
	mux.HandleFunc("/api/admin/instances/", api.adminAPIOnly(api.handleAdminRoutes))

	// cleat#2169: the same operations addressed at a NAMED tenant, which is the
	// form an operator credential uses to act on a tenant that is not its own.
	// The id-only route above keeps its meaning and still refuses an operator, so
	// the cross-tenant capability exists only where the URL says which tenant.
	//
	// Registered through adminAPIOnly like every other /api/admin/ route:
	// TestEveryAdminRouteIsAbsentUntilTheAdminAPIIsEnabled reads this file for the
	// registrations and fails on one that is not gated.
	mux.HandleFunc("/api/admin/tenants/", api.adminAPIOnly(api.handleAdminRoutesForTenant))

	// Plugin discovery, when the binary loaded plugins.
	if api.plugins != nil {
		mux.Handle("/api/plugins", api.plugins)
	}

	// The SPA catch-all, when the binary embeds one.
	if api.spa != nil {
		mux.Handle("/", apiAware404(api.spa))
	}
	return mux
}

// adminAPIOnly gates a route that is not part of the ordinary tenant API on --enable-admin-api, which is
// off by default. While it is off the route does not exist: the answer is the 404 an unregistered /api/
// path gets, so a caller cannot tell a gated route from a missing one.
//
// It exists because worker-level routes (drain, the health detail) accept ANY tenant's API key. Nothing
// HERE answers "who may drain a worker" per caller, so the decision is made per deployment instead: the
// operator turns the routes on, and while they are on any authenticated key can call them. The gate is
// checked per request, not at registration, so a test can flip the flag.
//
// cleat#2169 has since added the per-caller answer, and it is at the AUTH layer rather than here:
// auth.OperatorMiddleware lets an operator key reach /api/admin/* and refuses it everywhere else in the
// API. That does NOT narrow this gate, and the two are independent on purpose -- a TENANT key still calls
// these routes while the flag is on, which is the behaviour this comment described before operators
// existed, and changing that would break every deployment whose automation drains a worker with an
// ordinary key. What an operator credential adds is a key that is CORRECT for these routes, not a
// restriction on the ones already reaching them. Whether drain in particular should become operator-only
// is a separate decision, and this comment is the place it was left open.
func (s *apiServer) adminAPIOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !*enableAdminAPI {
			s.writeError(w, http.StatusNotFound, "not found")
			return
		}
		next(w, r)
	}
}

// apiAware404 wraps the SPA handler so that a path no handler claims is a JSON 404 rather than the single-page
// app whenever the request is not a browser loading the UI.
//
// Only UNMATCHED paths reach here: ServeMux prefers the longest matching pattern, so every registered route
// above, and every plugin route (they are mounted at the root of this same mux), still wins. What falls
// through is a path no handler claims -- a typo, a client built against a newer server, or a route that was
// never registered at all, which is the case that hid seven endpoints for the life of this file.
//
// Two kinds of request are answered 404:
//
//   - anything under /api/, as before;
//   - any other request that is not a UI load (isUILoad). A plugin route is not under /api/, so
//     `POST /plugins/notifications/webhooks` (the real route is `POST /webhooks`) used to get the web UI's
//     index.html with 200, and a client that read only the status concluded the call had worked (cleat#4517).
func apiAware404(spa http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || !isUILoad(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
			return
		}
		spa.ServeHTTP(w, r)
	})
}

// isUILoad reports whether a request that no route claimed could be a browser loading the web UI or one of its
// assets, which is the only thing the SPA catch-all is for. It is false for a request a browser does not make:
//
//   - a method other than GET or HEAD (nothing is submitted to the UI's own paths);
//   - one carrying a CLEAT API key (carriesCleatAPIKey): a browser never sends one on its own, and an API client
//     that sets one and reaches this handler has the path wrong. NOT any Authorization header: behind a proxy
//     that does basic auth, or that forwards a JWT (oauth2-proxy), the browser or the proxy sends Authorization
//     on every navigation and every asset, and a 404 there would take the whole UI down;
//   - one whose Accept header asks for JSON and does not also accept HTML.
//
// A bare GET with a browser-ish or empty Accept still gets the UI, so client-side routes and health probes on
// "/" keep working. That is a limit, not a guarantee: an anonymous `curl` of a wrong path reads HTML.
// carriesCleatAPIKey reports whether r presents a cleat API key the way the auth middleware reads one: `Authorization: Bearer cleat_sk_...` (a tenant
// key), `Authorization: Bearer cleat_op_...` (an operator key), or an X-Cleat-API-Key header. Any other Authorization value (Basic, or a Bearer token
// that is not a cleat key, such as a proxy's JWT) is not one.
func carriesCleatAPIKey(r *http.Request) bool {
	if r.Header.Get("X-Cleat-API-Key") != "" {
		return true
	}
	hdr := strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization")))
	return strings.HasPrefix(hdr, "bearer cleat_sk_") || strings.HasPrefix(hdr, "bearer "+strings.ToLower(auth.OperatorKeyPrefix))
}

func isUILoad(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if carriesCleatAPIKey(r) {
		return false
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		return false
	}
	return true
}

// ---- Dead Letter Queue handlers ----

func (s *apiServer) handleDeadLettersList(w http.ResponseWriter, r *http.Request) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		s.writeError(w, 405, "method not allowed")
		return
	}
	// Paging, mirroring handleWorkflowsList, which mirrors
	// handleGetInstanceEvents: both parameters read from the query, a server
	// ceiling applied rather than assumed, and the total sent as a header.
	//
	// Before this, Limit was hard-coded to 100 and Offset was never read -- the
	// sentence cleat#1182 wrote about /api/workflows, still true one endpoint
	// over (cleat#1166). A cap pretending to be a default is worse than a small
	// cap: a bare array of exactly 100 is indistinguishable from a store
	// holding exactly 100.
	//
	// It matters more here than it did there -- though less than cleat#1166's
	// headline said, and less than this comment said when #1232 added it.
	//
	// --completed-workflow-retention-days never touches a dead-lettered run,
	// correctly: it is the run an operator most wants to inspect afterwards.
	// But a SECOND knob deletes them -- --dead-letter-retention-days
	// (cleat#1023), which removes the row with its event_history, signals and
	// promises -- and it DEFAULTS TO 0, meaning off.
	//
	// So "the one class retention never deletes" is wrong. The true statement
	// is weaker and still sufficient: unbounded growth is a property of the
	// DEFAULT CONFIGURATION rather than of the design, which makes this the
	// listing most likely to be long on a deployment nobody has tuned.
	//
	// Both #1166 and cleat#1227 reached the wrong version from the same
	// sentence: DeleteCompletedWorkflows excludes dead_lettered with a comment
	// reading "it has its own lifecycle and its own deletion path", and two
	// readers took that as an explanation for the omission rather than as a
	// pointer to a path that exists. The refutation was inside the thing being
	// cited, which is why neither of us went looking.
	q := r.URL.Query()
	filter := engine.WorkflowFilter{Status: "dead_lettered", Limit: 100}
	if v, err := strconv.Atoi(q.Get("limit")); err == nil && v > 0 {
		filter.Limit = v
	}
	if filter.Limit > 1000 {
		filter.Limit = 1000
	}
	if v, err := strconv.Atoi(q.Get("offset")); err == nil && v >= 0 {
		filter.Offset = v
	}

	total, err := st.CountWorkflows(r.Context(), filter)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	workflows, err := st.ListWorkflows(r.Context(), filter)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}

	// Header rather than an envelope: the body stays a bare array, so no
	// existing caller breaks.
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	if workflows == nil {
		workflows = []engine.WorkflowInstance{}
	}
	s.writeWorkflows(w, r, workflows)
}

func (s *apiServer) handleDeadLetters(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/dead-letters/")
	if path == "" || path == "/" {
		s.handleDeadLettersList(w, r)
		return
	}
	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	if len(parts) < 1 {
		s.writeError(w, 400, "bad request")
		return
	}

	id := parts[0]

	switch {
	case len(parts) == 2 && parts[1] == "reprocess" && r.Method == http.MethodPost:
		s.handleDeadLetterReprocess(w, r, id)
	case len(parts) == 2 && parts[1] == "terminate" && r.Method == http.MethodPost:
		s.handleDeadLetterTerminate(w, r, id)
	default:
		s.writeError(w, 404, "not found")
	}
}

func (s *apiServer) handleDeadLetterReprocess(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	// Fetch the dead-lettered workflow instance.
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}
	if wf.Status != "dead_lettered" {
		s.writeError(w, 400, "workflow is not dead-lettered, status="+wf.Status)
		return
	}

	// Create a new run from the dead-lettered workflow's definition and input.
	versions, verr := st.ListVersions(r.Context(), wf.DefName)
	if verr != nil {
		s.writeStoreError(w, r, verr)
		return
	}
	if len(versions) == 0 {
		s.writeError(w, 404, "workflow definition not found")
		return
	}

	// s.tenantFor, not engine.DefaultTenantUUID: reprocessing a dead-lettered
	// workflow re-created it under the default tenant regardless of whose
	// workflow it was, so a tenant's own retry moved its run into another
	// tenant's scope.
	// Reprocess honours Idempotency-Key for the same reason start does: a lost
	// response followed by a retry would otherwise re-drive work that already
	// failed partway, so partial side effects get repeated (cleat#1167). The
	// key is a client-supplied token, unique per (key_hash, tenant_id) -- the
	// caller never invents an id in the server's namespace.
	//
	// With no header this stays as it was: a new run per call. Deriving a key
	// from `id` would protect callers that send nothing, but it would also
	// refuse a DELIBERATE second re-drive -- fix the downstream, re-drive
	// again -- and answering that with the first run is worse than the
	// duplicate this guards against. Making reprocess idempotent by identity
	// removes an operation and needs to be its own decision.
	idempotencyKey := r.Header.Get("Idempotency-Key")
	runID, alreadyExisted, serr := st.StartNewRun(r.Context(), "", wf.DefName, versions[0], wf.Input, idempotencyKey, s.tenantFor(r), 0)
	if serr != nil {
		s.writeStoreError(w, r, serr)
		return
	}
	// The original response plus the flag, same as start -- cleat#1169. These
	// two moved together on purpose: cleat#1247 gave reprocess start's exact
	// duplicate shape rather than inventing a third, specifically so that this
	// change would not have to reconcile them first.
	if alreadyExisted {
		s.writeJSON(w, 201, withReplayFlag(map[string]any{"id": runID}, true))
		return
	}

	s.writeJSON(w, 201, withReplayFlag(map[string]any{"id": runID}, false))
}

func (s *apiServer) handleDeadLetterTerminate(w http.ResponseWriter, r *http.Request, id string) {
	// callerOwnsTarget, not scopedStore. TerminateWorkflow's UPDATE carries
	// `AND tenant_id` since 3.86, so a foreign id already changed nothing --
	// but it changed nothing and returned 200, which reads to the caller as
	// "terminated" and to an operator as a workflow that ignored a terminate.
	// This answers 404 instead, and answers the SAME 404 for an id that does
	// not exist anywhere, which is the point: distinguishing the two would
	// turn this route into an oracle for which workflow ids are real.
	st, ok := s.callerOwnsTarget(w, r, id)
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason"`
	}
	{
		// The error was DISCARDED here until cleat#1337, and this is the only
		// request-body decode in the worker that did not branch on it. The
		// consequence was not that the operator's note went missing: it is that
		// the note is written straight into workflow_instances.error_msg by
		// TerminateWorkflow, unconditionally and in both of its branches, so an
		// empty reason OVERWRITES the failure message recording why the run
		// dead-lettered in the first place. Measured on one row: 270 bytes of
		// host error before, 0 after, and a 200 in between.
		//
		// The body that did it was 25 bytes of truncated JSON, nowhere near the
		// 1 KB cap above -- the cap is one way in, not the defect.
		//
		// io.EOF is carved out because an EMPTY body is a supported call: a
		// terminate with no reason at all. TestHandleDeadLetterTerminate_NoBody
		// has asserted 200 for a nil body since before this handler had any
		// error handling, and http.NoBody decodes to exactly io.EOF. A
		// truncated body is io.ErrUnexpectedEOF, which errors.Is(err, io.EOF)
		// does NOT match -- verified, because the whole fix turns on those two
		// being distinguishable.
		// cleat#1338 has since answered the status question for all sixteen
		// bounded bodies, so the 1 KB cap and the io.EOF carve-out both live
		// in decodeOptionalJSONBody now: an oversized body is a 413 naming the
		// limit, a truncated one is still a 400, and an empty one is still a
		// supported call.
		if !s.decodeOptionalJSONBody(w, r, terminateBodyLimit(), &req) {
			return
		}
	}
	rec, err := settleWithReceipt(st, func(rs engine.SettleReceiptStore) (engine.SettleReceipt, error) {
		return rs.TerminateWorkflowReceipt(r.Context(), id, req.Reason)
	}, func() error { return st.TerminateWorkflow(r.Context(), id, req.Reason) }, id)
	if err != nil {
		// 3.92: the store now reports a terminate that matched nothing rather
		// than returning nil. callerOwnsTarget above has already answered 404
		// for an id this tenant does not own, so reaching here means the row
		// went away between the two -- still a 404, and the same one, because
		// ErrWorkflowNotFound does not distinguish "gone" from "not yours".
		if errors.Is(err, engine.ErrWorkflowNotFound) {
			s.writeError(w, 404, "not found")
			return
		}
		// cleat#1975 (D3): a terminate on a settled row -- other than the
		// dead_lettered -> terminated transition this route exists to do --
		// now comes back as engine.ErrAdminStateConflict. handleAdminOpError
		// is the one place that maps it to 409, the same class re-replay uses.
		s.handleAdminOpError(w, r, err)
		return
	}
	s.writeJSON(w, 200, settleReply("terminated", id, rec))
}

func (s *apiServer) handleWorkflowRetry(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if s.refuseIfInternalRun(w, r, st, id, "workflow not found") {
		return
	}
	if r.Method != http.MethodPost {
		s.writeError(w, 405, "method not allowed")
		return
	}
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}
	if wf.Status != "dead_lettered" {
		s.writeError(w, 400, "workflow is not dead-lettered, status="+wf.Status)
		return
	}
	// cleat#2039: RetryWorkflow had no guard against retrying a workflow with
	// an unresolved ambiguous call, unlike ReReplay's equivalent
	// dead_lettered -> ready transition. engine.RetryWorkflow adds that check;
	// handleAdminOpError maps its ErrAdminStateConflict to 409, the same class
	// terminate and re-replay use above.
	if err := engine.RetryWorkflow(r.Context(), st, id); err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}
	s.writeJSON(w, 200, map[string]string{"id": id, "status": "retried"})
}

// adminAPIExposure is the startup warning for --enable-admin-api, or "" when there is nothing to say. The
// flag is a deployment decision that widens who can act on the worker, and until cleat has an operator
// credential (cleat#2169) it widens it to every authenticated key, so it is said in the log where the
// operator who set it will see it.
func adminAPIExposure(enabled, requireAuth bool) string {
	switch {
	case !enabled:
		return ""
	case !requireAuth:
		return "--enable-admin-api is set with --require-auth=false: EVERYONE who can reach this port can drain the worker and run " +
			"the admin operations, with no credential at all"
	default:
		return "--enable-admin-api is set: any authenticated API key of any tenant can drain this worker and trigger a retention " +
			"sweep (the tenant-scoped admin operations stay limited to the caller's own workflows). cleat has no operator " +
			"credential yet (cleat#2169); see docs/operations/admin-api.md"
	}
}
