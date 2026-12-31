package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// operatorRefusal is the body of the 403 an operator-only admin route answers a caller with no operator
// credential. requireProvisionOperator and requireWorkerOperator share it, so the two refusals are one text.
const operatorRefusal = "this route requires an operator credential"

// callerIsWorkerOperator reports whether the caller may use the worker-level admin routes: drain, the
// retention sweep, the capability advertisement and the health detail (cleat#5297).
//
// With --require-auth=false there is no auth chain, so no operator key could be presented and every caller is
// the one default tenant: the routes stay open, which the startup warning already says (adminAPIExposure).
// With auth on, only an operator credential qualifies. A provision-scoped operator key never gets here,
// because the operator middleware refuses it before the handler (auth.Operator.MayReach); only an
// admin-scoped key reaches a worker-level route.
func (s *apiServer) callerIsWorkerOperator(r *http.Request) bool {
	if !s.requireAuth {
		return true
	}
	_, isOperator := auth.OperatorFromContext(r.Context())
	return isOperator
}

// requireWorkerOperator writes the 403 for a caller that is not a worker operator and reports false. It must
// be the first thing a worker-level handler does, so a refused caller changes nothing.
func (s *apiServer) requireWorkerOperator(w http.ResponseWriter, r *http.Request) bool {
	if s.callerIsWorkerOperator(r) {
		return true
	}
	s.writeError(w, http.StatusForbidden, operatorRefusal)
	return false
}

// handleAdminRoutes routes /api/admin/instances/* requests.
//
// Every route below is gated on callerOwnsTarget: the admin operations are
// destructive and take no tenant parameter, so this layer is the only
// enforcement point there is. The tenant is not named in the URL, so the
// operation runs against the CALLER's tenant — which means an operator
// credential, having no tenant, is refused here with a 401. That refusal is
// deliberately preserved: the cross-tenant capability lives in a URL that says
// which tenant (see handleAdminRoutesForTenant) rather than in making every
// existing route ambiently cross-tenant.
//
// The one exception is --tenant-resolver=header:<name>: its wrapper is the
// outermost layer and puts the named tenant in the context before the operator
// layer runs, so an operator credential on this family acts on that tenant
// (callerOwnsTarget, cleat#3559). Without that resolver the 401 above stands,
// which is why the inventory labels these routes authTenantOrOperator.
func (s *apiServer) handleAdminRoutes(w http.ResponseWriter, r *http.Request) {
	s.dispatchAdmin(w, r, adminInstancesRoute, strings.TrimPrefix(r.URL.Path, adminInstancesRoute.pattern), "")
}

// handleAdminRoutesForTenant routes /api/admin/tenants/{tenant}/instances/*
// requests: the form an operator credential uses to act on a tenant that is not
// its own (cleat#2169).
//
// The tenant is in the PATH rather than resolved from the workflow id, and that
// is a decision rather than a convenience. Resolving it would need a read that
// spans tenants, which this store cannot do and should not be given: PostgreSQL
// scopes by RLS (cleat.tenant_id), MySQL by the tenant's own database, SQL
// Server by its tenant predicates. Naming the tenant instead makes the SCOPE
// the authorization — the store is opened for the named tenant, so a workflow
// that tenant does not own is not visible at all and the caller gets a 404.
// There is no new read capability to reason about, and none to get wrong.
//
// ADDITIVE, so a tenant caller's behaviour on an existing URL is unchanged.
// The stages below are NOT operation matching and remain explicit: they are
// preconditions the operation table cannot carry without changing a status.
// Each is preserved exactly, and each ordering is load-bearing:
//
//  1. The tenant-level operations (the lifecycle tails and the bare-tenant
//     DELETE) are matched on the RAW tail, with today's `hasTail && tenant != ""`
//     precondition and no trailing-slash trimming, before the tenant is parsed.
//     A trimmed walk would reach the confirm handler for `…/tenants//confirm`
//     and `…/T/confirm/`, which are 404 today. The lifecycle matchers are
//     method-agnostic, because their handlers write their own 405.
//  2. The instances/ guard runs BEFORE the tenant parse, so `…/T/` and
//     `…/T/bogus` are 404 while `…/T/instances/bogus` is 400.
//  3. The tenant is parsed and RE-EMITTED rather than merely checked, and both
//     halves matter.
//
// Checked, because the tenant string is bound to cleat.tenant_id on PostgreSQL,
// where a non-UUID is a cast error raised by the policy rather than a clean
// refusal — a 500 for what is a malformed request, and one that would read as a
// cleat bug.
//
// Re-emitted, because this is the first place in the tree where a tenant reaches
// a store from an HTTP request rather than from an authenticated uuid.UUID.
// codeql flagged exactly that on this PR, at engine/mysql_store.go:1006, where
// MySQL builds "CREATE DATABASE IF NOT EXISTS `"+dbName+"`" from the tenant — a
// concatenated statement that is safe only because every previous caller passed
// a UUID it had already parsed. Validity-checking the caller's string is not
// enough for that sink: uuid.Parse accepts several spellings (braces, a urn:
// prefix, bare 32-hex), so the string that arrives and the string that should be
// used are different values. tid.String() is the one canonical lowercase form.
//
// It is also the cleat#2993 lesson at a new boundary: an identifier that crosses
// one should be normalised there, not compared in whatever case it arrived.
func (s *apiServer) handleAdminRoutesForTenant(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, adminTenantsSubtreeRoute.pattern)
	tenant, tail, hasTail := strings.Cut(rest, "/")

	if tenant != "" {
		// The tenant-level stage's parts: the RAW tail split, with no trimming, and
		// nil when there is no tail at all. The distinction between nil and [""] is
		// what separates the bare-tenant arm from `…/T/`.
		var parts []string
		if hasTail {
			parts = strings.Split(tail, "/")
		}
		if op, captures, ok := matchOperation(opsWithStage(adminTenantsSubtreeRoute.ops, stageTenantTail), r.Method, parts); ok {
			op.serve(s, &routeCall{w: w, r: r, args: append([]string{tenant}, captures...)})
			return
		}
	}

	if !hasTail || tenant == "" || !strings.HasPrefix(tail, "instances/") {
		s.writeError(w, 404, "not found")
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, 400, "tenant must be a UUID")
		return
	}
	s.dispatchAdmin(w, r, adminTenantsSubtreeRoute, strings.TrimPrefix(tail, "instances/"), tid.String())
}

// dispatchAdmin is the body both route families share: parse the action out of
// the path, resolve the store the operation runs against, run it.
//
// namedTenant is "" for the id-only family and the URL's tenant for the
// tenant-named one; which of the two it is changes only how the store is
// resolved, so the parsing and the dispatch are written once.
func (s *apiServer) dispatchAdmin(w http.ResponseWriter, r *http.Request, rt *apiRoute, path, namedTenant string) {
	if !*enableAdminAPI {
		s.writeError(w, 404, "not found")
		return
	}

	// The empty remainder is a 400, not a 404: it is reachable with the flag on
	// as GET /api/admin/instances/ (and …/tenants/<uuid>/instances/, and
	// …/instances//), while …/instances with no trailing slash fails the prefix
	// and is 404. The two answers differ by one character.
	if path == "" || path == "/" {
		s.writeError(w, 400, "bad request")
		return
	}

	parts := strings.Split(strings.TrimSuffix(path, "/"), "/")
	op, args, ok := matchOperation(opsWithStage(rt.ops, stageDefault), r.Method, parts)
	if !ok {
		s.writeError(w, 404, "not found")
		return
	}
	c := &routeCall{w: w, r: r, args: args}
	// parse runs before the ownership check below, so a malformed step is a 400
	// rather than a 404 that implies the workflow does not exist.
	if op.parse != nil && !op.parse(s, c) {
		return
	}

	// Ownership is checked once, here, rather than in each handler: a handler
	// added later would otherwise inherit the gap by omission.
	//
	// The store it checked against is handed to the handler rather than
	// discarded. The handlers used to check ownership with the caller's
	// tenant-scoped store and then apply the operation to s.store, the
	// process-wide one -- so a force-resolve ran against the default tenant's
	// scope no matter who asked. That was invisible while the store methods
	// were stubs: they returned "not implemented yet" from whichever store
	// reached them.
	st, ok := s.adminTargetStore(w, r, args[0], namedTenant)
	if !ok {
		return
	}
	c.store = st
	op.serve(s, c)
}

// adminTargetStore resolves the store an admin operation runs against, and
// confirms the target exists inside it.
//
// The two families ask different questions and the difference is the point.
//
// namedTenant == "" is the id-only form, and the store is the CALLER's, so
// ownership is callerOwnsTarget's comparison against the caller's tenant.
//
// A named tenant is the operator form. There the SCOPE is the check: the store
// is opened for the named tenant, so GetWorkflowByID can only return nil or a
// row that tenant owns, and there is no second comparison that could get out of
// step with it. What remains is authorization — who is allowed to name a
// tenant — and the answer is an operator credential, or a tenant key naming
// itself.
func (s *apiServer) adminTargetStore(w http.ResponseWriter, r *http.Request, id, namedTenant string) (engine.WorkflowStore, bool) {
	if namedTenant == "" {
		return s.callerOwnsTarget(w, r, id)
	}

	if _, isOperator := auth.OperatorFromContext(r.Context()); !isOperator {
		caller, isTenant := auth.TenantIDFromContext(r.Context())
		if isTenant {
			// A tenant key may name only itself. EqualFold for the same reason
			// callerOwnsTarget uses it: a UUID is case-insensitive, and a
			// dialect that hands one back in the other case must not turn a
			// legitimate request into a 404.
			if !strings.EqualFold(caller.String(), namedTenant) {
				s.writeError(w, 404, "not found")
				return nil, false
			}
		} else {
			// NO IDENTITY, and this is the one branch that cannot inherit the
			// id-only route's posture — which is what it was first written as,
			// and it was wrong.
			//
			// callerOwnsTarget lets a request with no tenant through, and that is
			// safe THERE because the store it ends up using is s.store: ONE
			// CONSTANT scope, which no request can redirect. The reasoning
			// ("there is one tenant and nothing to keep apart") does not transfer
			// here, because this route opens a store for whatever the URL NAMES.
			// Measured before this refusal existed, with --require-auth=false and
			// no identity on the request:
			//
			//   /api/admin/tenants/<tenantB>/instances/wf-b/force-complete
			//     -> opened a store for tenantB, ran, 200 {"status":"completed"}
			//
			// audited as operator=unknown -- nothing authenticated, and a
			// workflow destroyed on a tenant chosen by the caller. So an
			// unauthenticated request could reach ANY tenant, which is strictly
			// more than the id-only route could do before this PR.
			//
			// Refused rather than documented, because the route's whole
			// justification is that the SCOPE is the authorization, and with no
			// identity there is nothing to authorize the naming. The id-only
			// routes keep their --require-auth=false behaviour unchanged.
			s.writeError(w, http.StatusUnauthorized,
				"authentication required: a tenant may only be named by an operator credential or by that tenant's own key")
			return nil, false
		}
	}

	st, ok := s.scopedStoreForTenant(w, r, namedTenant)
	if !ok {
		return nil, false
	}
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return nil, false
	}
	if wf == nil {
		// One response for "does not exist" and "belongs to another tenant",
		// which here are the same thing: the store cannot see a row the named
		// tenant does not own. Distinguishing them would need the cross-tenant
		// read this design exists to avoid, and would turn the route into an
		// oracle for which workflow IDs are real.
		s.writeError(w, 404, "not found")
		return nil, false
	}
	// The workflow exists in this tenant's store, so this is the tenant the operation acts on.
	// Said AFTER the lookup, not when the store is opened: opening a store for a tenant does not
	// show the tenant exists, and the audit log would start a chain for any UUID in a URL.
	// A no-op unless the audit log is listening (cleat#3559).
	if tid, err := uuid.Parse(namedTenant); err == nil {
		auth.NoteAuditTarget(r.Context(), tid)
	}
	return st, true
}

// scopedStoreForTenant opens a store for a NAMED tenant, writing the response
// itself when it cannot.
//
// It is scopedStore's counterpart for a route that already knows which tenant it
// means. scopedStore cannot serve that route at all: it resolves the tenant FROM
// the request and refuses with a 401 when there is none — which is precisely what
// an operator request is, since an operator has no tenant.
func (s *apiServer) scopedStoreForTenant(w http.ResponseWriter, r *http.Request, tenant string) (engine.WorkflowStore, bool) {
	if s.factory == nil {
		s.writeError(w, http.StatusInternalServerError,
			fmt.Sprintf("no store factory configured, cannot scope request to tenant %s", tenant))
		return nil, false
	}
	st, err := s.openTenantStore(r, tenant)
	if err != nil {
		s.writeStoreError(w, r, err)
		return nil, false
	}
	return st, true
}

// callerOwnsTarget reports whether the caller's tenant owns workflow id, and
// writes the response itself when the answer is no. On success it returns the
// tenant-scoped store the check was made against, which is the store the
// operation must then be applied to.
//
// This is the enforcement point for the admin API. The engine.WorkflowStore
// admin methods (AdminForceComplete / AdminForceFail / AdminReReplay) take no
// tenant parameter, so nothing below this layer can distinguish one tenant's
// workflow from another's. Without this check, any authenticated caller who
// knows or guesses a workflow ID could force-complete, force-fail or re-replay
// a workflow belonging to a different tenant.
//
// It answers 404, never 403: 403 would confirm that the workflow exists, which
// is itself information the caller is not entitled to.
func (s *apiServer) callerOwnsTarget(w http.ResponseWriter, r *http.Request, id string) (engine.WorkflowStore, bool) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return nil, false
	}
	caller, ok := auth.TenantIDFromContext(r.Context())
	if !ok {
		// No tenant on the request means authentication is disabled
		// (--require-auth=false), so there are no tenants to keep apart and
		// nothing to compare against. The operator has chosen to trust the
		// network; this check cannot substitute for that decision.
		return st, true
	}

	// This check was inert on two of three dialects until 3.99: PostgreSQL and
	// SQL Server's GetWorkflowByID did not SELECT tenant_id at all, so
	// wf.TenantID was "" and the comparison below was `"" != "<caller uuid>"`
	// -- true for every request, including the caller's own. Every
	// /api/admin/instances/* route answered 404 whenever --require-auth was on.
	// It failed CLOSED, which is why nothing noticed: the gate was doing its
	// job for attackers and for everybody else equally.
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return nil, false
	}
	// EqualFold, not ==. A UUID is case-insensitive by definition, and SQL
	// Server hands one back as whatever CONVERT produced -- uppercase, until
	// GetWorkflowByID started wrapping it in LOWER(). Normalising at the source
	// is the real fix; this is here so that a dialect which stops doing so
	// fails visibly in a test rather than by 404ing every request forever.
	// IMPROVEMENT-PLAN 3.99.
	if wf == nil || !strings.EqualFold(wf.TenantID, caller.String()) {
		// Same response for "does not exist" and "belongs to someone else",
		// deliberately: distinguishing them turns this endpoint into an oracle
		// for which workflow IDs are real.
		s.writeError(w, 404, "not found")
		return nil, false
	}
	// The tenant whose store this just confirmed the workflow in. For an operator request that is
	// the tenant the header: resolver put in the context -- the id-only routes name none in their
	// path -- and the audit log needs it to keep the row on the chain it was on before the operator
	// was attributed (cleat#3559).
	auth.NoteAuditTarget(r.Context(), caller)
	return st, true
}

// operatorFromContext extracts the operator identity from the request context.
// operatorFromContext is the audit attribution recorded against an admin
// action: WHO took it.
//
// The operator branch is checked first, and it is not merely precedence. An
// operator request has no tenant at all (auth.OperatorMiddleware sets one
// identity or the other, never both), so before cleat#2169 landed this function
// answered "unknown" for every operator -- an audit record that names no one,
// on the actions that most need naming. Operator.String's "operator:" prefix is
// what keeps the two answers apart here: the field holds a tenant UUID, and a
// key_id is a UUID too, so an unprefixed attribution would be indistinguishable
// from a tenant's.
func operatorFromContext(r *http.Request) string {
	if op, ok := auth.OperatorFromContext(r.Context()); ok {
		return op.String()
	}
	if tid, ok := auth.TenantIDFromContext(r.Context()); ok {
		return tid.String()
	}
	return "unknown"
}

func (s *apiServer) handleAdminForceComplete(w http.ResponseWriter, r *http.Request, id string, st engine.WorkflowStore) {
	if r.Header.Get("X-Confirm") != "force-complete" {
		s.writeError(w, 400, "X-Confirm header must be 'force-complete'")
		return
	}

	var req ForceCompleteRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}

	op := operatorFromContext(r)
	if err := engine.ForceComplete(r.Context(), st, id, req.Generation, op, req.Result); err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}

	s.writeJSON(w, 200, StatusReplyWire{Status: "completed"})
}

func (s *apiServer) handleAdminForceFail(w http.ResponseWriter, r *http.Request, id string, st engine.WorkflowStore) {
	if r.Header.Get("X-Confirm") != "force-fail" {
		s.writeError(w, 400, "X-Confirm header must be 'force-fail'")
		return
	}

	var req ForceFailRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}

	op := operatorFromContext(r)
	if err := engine.ForceFail(r.Context(), st, id, req.Generation, op, req.ErrorMsg, req.ErrorCode); err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}

	s.writeJSON(w, 200, StatusReplyWire{Status: "failed"})
}

// handleAdminResolveStep records an outcome for a call left ambiguous by a
// crash -- IMPROVEMENT-PLAN 1.4 phase F.
//
// The X-Confirm header matches force-complete and force-fail, and for a
// stronger reason than symmetry: this writes an outcome that replay will treat
// as the call's real result for the life of the workflow. An operator who has
// not checked the external service can silently convert "we do not know" into
// "it succeeded", which is the one thing the [AMBIGUOUS] state exists to
// prevent.
func (s *apiServer) handleAdminResolveStep(w http.ResponseWriter, r *http.Request, id string, step int, st engine.WorkflowStore) {
	if r.Header.Get("X-Confirm") != "resolve-step" {
		s.writeError(w, 400, "X-Confirm header must be 'resolve-step'")
		return
	}

	var req ResolveStepRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}

	op := operatorFromContext(r)
	if err := engine.ResolveStep(r.Context(), st, id, step, req.Response, op); err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}

	s.writeJSON(w, 200, ResolveStepReplyWire{Status: "resolved", Step: step, ResolvedBy: op})
}

func (s *apiServer) handleAdminReReplay(w http.ResponseWriter, r *http.Request, id string, st engine.WorkflowStore) {
	if r.Header.Get("X-Confirm") != "re-replay" {
		s.writeError(w, 400, "X-Confirm header must be 're-replay'")
		return
	}

	var req ReReplayRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}

	op := operatorFromContext(r)
	if err := engine.ReReplay(r.Context(), st, id, req.Generation, op); err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}

	s.writeJSON(w, 200, StatusReplyWire{Status: "queued_for_replay"})
}

// handleAdminOpError maps engine admin operation errors to HTTP status codes.
//
// By CLASS, not by substring. It used to switch on `strings.Contains(msg,
// "not found")` and `strings.Contains(msg, "generation mismatch")`, which made
// an operator-facing sentence part of the API contract -- store_admin.go said
// so: "the wording is load-bearing". Two things followed from that:
//
//   - Every refusal whose wording matched no pattern was a 500. Re-replaying a
//     `done` workflow and re-replaying one with an unresolved ambiguous call
//     are decisions the server makes on purpose, and both were reported as the
//     server having broken. Measured 2026-09-06 against a live worker:
//     POST .../re-replay on a done workflow returned 500 with the correct
//     explanation in the body.
//   - Any error whose text merely contained "not found" was claimed as a 404.
//     A driver reporting a missing relation is a server fault, and it answered
//     as though the workflow did not exist.
//
// 501 is separated from 500 deliberately. Every one of these operations was
// once a stub returning "not implemented yet", and the caller was told 500 --
// the same answer as a database failure, for an operation that had never
// existed. All three are real now, so no store in this repo returns
// ErrAdminOpNotImplemented; the branch is kept because WorkflowStore is a
// public interface and an out-of-tree store may implement some of it and not
// the rest.
//
// The default is still 500, and that is the point of classifying: an
// unclassified error is a genuine server fault, not a refusal nobody got round
// to labelling.
func (s *apiServer) handleAdminOpError(w http.ResponseWriter, r *http.Request, err error) {
	msg := err.Error()
	switch {
	case errors.Is(err, engine.ErrAdminOpNotImplemented):
		s.writeError(w, 501, msg)
	case errors.Is(err, engine.ErrAdminGenerationMismatch):
		// detail is a stable machine-readable discriminator, so a client can
		// tell "you raced another writer" from the other 409 without parsing
		// the message. The state conflict below carries its own.
		s.writeJSON(w, 409, map[string]string{"error": msg, "detail": "generation_mismatch"})
	case errors.Is(err, engine.ErrAdminStateConflict):
		s.writeJSON(w, 409, map[string]string{"error": msg, "detail": "state_conflict"})
	case errors.Is(err, engine.ErrAdminNotFound):
		s.writeError(w, 404, msg)
	case errors.Is(err, engine.ErrAdminBadRequest):
		s.writeError(w, 400, msg)
	default:
		// Not `writeError(w, 500, msg)`: msg is err.Error(), so this was the driver's text under another name,
		// which the whole-message guard cannot see through an assignment (cleat#3883).
		s.writeStoreError(w, r, err)
	}
}

// handleRetentionSweep handles POST /api/admin/retention/sweep.
//
// cleat#1130. Retention was unobservable from outside the engine: the window is
// integer DAYS with 0 meaning disabled, the predicate is `completed_at <
// cutoff`, and nothing on the HTTP surface started a sweep. An out-of-process
// observer could not produce a swept row without waiting a day or ageing
// `completed_at` in the database directly. It also left operators with no way
// to see a configuration change take effect for up to --retention-interval.
//
// THE WINDOW OVERRIDE IS WHAT MAKES THIS MORE THAN A BUTTON. `{"older_than":
// "5s"}` supplies the cutoff the flags cannot express. Without it, a trigger
// running the configured sweep would match nothing for any run completed today,
// on every call, and report success -- an endpoint that ships as a working
// feature and is provably inert.
//
// READ: It does not enable an arm whose resolved own-tenant window is off.
// A tenant value can enable a flag-0 arm; the override itself cannot.
//
// `{"dry_run": true}` REPORTS WITHOUT DELETING. cleat#1457: retention was the
// only one of cleat's destructive operations with no preview, while
// cleatctl drop-tenant, revokeapikey, the version GC and --uninstall-dry-run all
// have one -- and it is the least reversible of them, since none of the others
// deletes event history. An `older_than` an operator can mistype, with no way to
// see the blast radius first, is the case this closes.
//
// The preview counts are BEST EFFORT, and the response marks itself `dry_run`
// so a caller cannot mistake one for a sweep. They are read at one instant from
// a live database: by the time a sweep runs, workflows have completed and rows
// have aged past the cutoff. The number is sized to catch a mistyped window, not
// to predict a later sweep exactly.
//
// The preview shares the sweep's response shape deliberately, so "what it said
// it would do" and "what it did" can be diffed directly, and shares its
// PREDICATES so the two cannot drift -- see engine/retention_predicates.go.
//
// Gated on *enableAdminAPI like the other destructive admin routes, so it
// inherits that exposure decision, and on an operator credential (cleat#5297):
// a sweep deletes for the whole worker, so a tenant key is refused with 403.
func (s *apiServer) handleRetentionSweep(w http.ResponseWriter, r *http.Request) {
	if !*enableAdminAPI {
		s.writeError(w, 404, "not found")
		return
	}
	if r.Method != http.MethodPost {
		s.writeError(w, 405, "method not allowed")
		return
	}
	// Before the body is read: a refused caller decodes nothing and runs nothing (cleat#5297).
	if !s.requireWorkerOperator(w, r) {
		return
	}

	var req RetentionSweepRequest
	if r.Body != nil {
		// An absent or empty body means "use the configured windows", which is
		// the operator-facing case: apply my config change now.
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil && err != io.EOF {
			s.writeError(w, 400, "invalid JSON body")
			return
		}
	}

	var window time.Duration
	if req.OlderThan != "" {
		d, err := time.ParseDuration(req.OlderThan)
		if err != nil {
			s.writeError(w, 400, "older_than must be a Go duration such as \"5s\" or \"48h\": "+err.Error())
			return
		}
		if d <= 0 {
			// A non-positive window would make the cutoff now-or-later and
			// sweep live work. The flags cannot express it and neither can
			// this.
			s.writeError(w, 400, "older_than must be positive")
			return
		}
		window = d
	}

	f := retentionFlags{*retentionDays, *completedWorkflowRetentionDays, *deadLetterRetentionDays}
	br := s.worker.readRetentionBounds(f)
	if window > 0 && !br.Known {
		s.writeError(w, 503, "operator retention bounds are unavailable; older_than cannot be checked against floors")
		return
	}
	if window > 0 {
		for _, arm := range []struct {
			name  string
			floor int
		}{
			{"events", br.Bounds.EventsFloorDays}, {"completed", br.Bounds.CompletedFloorDays}, {"dead_lettered", br.Bounds.DeadLetterFloorDays},
		} {
			if window/time.Hour < time.Duration(arm.floor)*24 {
				s.writeError(w, 400, fmt.Sprintf("older_than is below %s floor of %d days", arm.name, arm.floor))
				return
			}
		}
	}
	var res retentionSweepResult
	if req.DryRun {
		res = s.worker.previewRetentionSweepWindow(
			*retentionDays, *completedWorkflowRetentionDays, *deadLetterRetentionDays, window, br)
	} else {
		res = s.worker.runRetentionSweepWindow(
			*retentionDays, *completedWorkflowRetentionDays, *deadLetterRetentionDays, window, br)
	}

	status := 200
	if len(res.Errors) > 0 {
		// Partial failure is reported as such rather than as success: the arms
		// are independent and one failing does not stop the others, so the
		// counts above it are real.
		status = 207
	}
	s.writeJSON(w, status, res)
}
