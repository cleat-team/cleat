package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
)

// handleSetTenantSuspended serves POST /api/admin/tenants/{tenant}/suspend and /resume (cleat#3552, B3a).
//
// Suspending a tenant stops new work for it (see cleatctl suspend-tenant for exactly what it does and does
// not stop); it deletes nothing and resume undoes it. It is here because dropping a tenant requires the
// tenant to be suspended first, and a service that creates tenants must be able to take that step for the
// ones it made without holding a key that can suspend anyone's.
//
// Who may call:
//   - an admin-scoped operator key: any tenant;
//   - any other operator key (a provision-scoped one): SUSPEND ONLY, and only a tenant its principal
//     created, the check the confirm route makes. It cannot resume: the flag is one bit and does NOT record who set
//     it, so a provisioner that could clear it could lift a suspension an operator made (cleat#3582 review);
//   - a tenant key never. A tenant key reaches /api/admin/* when --enable-admin-api is on, and a tenant
//     must not be able to suspend itself or another tenant.
//
// A tenant that does not exist, one the caller did not create and one made offline all answer 404, the
// same body, so the answer confirms nothing about a tenant the caller has no claim to.
func (s *apiServer) handleSetTenantSuspended(w http.ResponseWriter, r *http.Request, tenant string, suspended bool) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	creator, ok := s.provisionActor(w, r)
	if !ok {
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}

	// provisionActor has already established that this is an operator credential.
	op, _ := auth.OperatorFromContext(r.Context())
	switch {
	case op.IsAdmin():
		err = s.provisioner.SetTenantSuspended(r.Context(), tid, suspended)
	case suspended:
		err = s.provisioner.SuspendTenantByCreator(r.Context(), tid, creator)
	default:
		// The scope gate does not admit resume to a non-admin key, so this is unreachable through the
		// chain. It is here so that a change to the gate cannot turn into a provisioner lifting an
		// operator's suspension: the handler refuses on its own.
		s.writeError(w, http.StatusForbidden, "resuming a tenant requires an admin operator key")
		return
	}
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		s.writeError(w, http.StatusNotFound, "not found")
		return
	case err != nil:
		slog.Error("admin: suspend tenant failed", "tenant_id", tid, "suspended", suspended, "error", err)
		s.writeError(w, http.StatusInternalServerError, "changing the tenant's suspension failed")
		return
	}
	// Said only once the tenant is known to exist, so the audit row lands on ITS chain.
	auth.NoteAuditTarget(r.Context(), tid)
	slog.Warn("admin: set tenant suspended", "tenant_id", tid, "suspended", suspended, "admin", op.IsAdmin(), "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, SuspendTenantReplyWire{TenantID: tid.String(), Suspended: suspended})
}

// The drained tenant routes (cleat#3552 S5c-2b, with S5d's compares): POST /api/admin/tenants/{tenant}/
// suspend-drained, drop-drained and resume-drained.
//
// They are the GUARDED forms of suspend, the drop and resume. Each acts on one incarnation of a tenant,
// under the tenant row's lock, and refuses (409) when the tenant is no longer the one the caller read:
// the request's deadline has passed, its fence is absent or stale, or its incarnation is not the row's.
// The checks, in this order, are auth.checkDrained's; the store runs them, after the lock.
//
// EVERY REPLY OF THE THREE CARRIES `"guarded": true`, the 405, 400, 403, 404, 409, 501 and 500 as much as the
// 200. A reply without it came from a worker that has no such route: the tenant tail answers an unknown
// tail with {"error":"not found"} and no `guarded`, and the scope gate's 403 is written before the handler
// runs. That absence is how a caller tells "this worker cannot do the guarded act" from "the guarded act was
// refused", and a caller that gets no `guarded` must not treat the act as having been attempted.
//
// MySQL and a sharded worker have no provisioner, so provisionActor answers 501 (with `guarded`).

// drainedBodyLimit bounds the body of all three routes. The largest legal one is three short scalars.
const drainedBodyLimit = 4 << 10

// drainedTenantStore is what the three routes need beyond tenantProvisioner. It is asserted on
// s.provisioner, as recoveryKeyMinter is, so a provisioner without it answers 501 rather than every fake of
// tenantProvisioner having to grow two methods. All three handlers assert it, drop-drained included: a
// provisioner that cannot do the others cannot be trusted to honour NotAfter and Fence on DropTenant.
type drainedTenantStore interface {
	SuspendDrained(ctx context.Context, req auth.DrainedSuspendRequest) (auth.TenantFence, error)
	ResumeDrained(ctx context.Context, tenantID uuid.UUID, incarnation int64) (auth.TenantFence, error)
}

// drainedRequestBody is the body of suspend-drained and drop-drained. `fence` is a pointer because ABSENT is
// an answer of its own (409 fence_required, step 4), not a 400 and not a zero.
type drainedRequestBody struct {
	NotAfter    string `json:"not_after" cleat:"required"`
	Fence       *int64 `json:"fence,omitempty"`
	Incarnation int64  `json:"incarnation" cleat:"required"`
}

// resumeDrainedRequestBody is the body of resume-drained: the incarnation alone. `fence` and `not_after` are
// unknown fields there, and a 400.
type resumeDrainedRequestBody struct {
	Incarnation int64 `json:"incarnation" cleat:"required"`
}

// decodeDrainedBody reads a body of at most drainedBodyLimit bytes into dst, refusing an unknown field and
// anything after the one object, or writes a 400 (413 past the bound) and reports false.
func (s *apiServer) decodeDrainedBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	raw, ok := s.readBody(w, r, bodyLimit{drainedBodyLimit, "fixed for the drained tenant endpoints and not moved by --max-body-size"})
	if !ok {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	// Anything after the object, a second value or stray punctuation, is not this route's body.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "invalid request body: one JSON object expected")
		return false
	}
	return true
}

// parseDrainedBody decodes suspend-drained's and drop-drained's body and checks its values.
func (s *apiServer) parseDrainedBody(w http.ResponseWriter, r *http.Request) (notAfter time.Time, fence *int64, incarnation int64, ok bool) {
	var body drainedRequestBody
	if !s.decodeDrainedBody(w, r, &body) {
		return time.Time{}, nil, 0, false
	}
	if body.Incarnation <= 0 {
		s.writeError(w, http.StatusBadRequest, "incarnation is required and must be a positive integer")
		return time.Time{}, nil, 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, body.NotAfter)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "not_after is required and must be an RFC 3339 time")
		return time.Time{}, nil, 0, false
	}
	return t, body.Fence, body.Incarnation, true
}

// writeDrainedRefusal answers an error the drained store methods return that is a REFUSAL, a 409 with a
// machine-readable `detail`, and reports whether it was one. Anything else is the caller's (404, 500).
func (s *apiServer) writeDrainedRefusal(w http.ResponseWriter, err error) bool {
	var moved *auth.IncarnationMovedError
	var refused *auth.DropRefusedError
	switch {
	case errors.Is(err, auth.ErrRequestExpired):
		s.writeJSON(w, http.StatusConflict, DrainedErrorWire{Error: "the request's not_after has passed", Detail: "request_expired", Guarded: true})
	case errors.Is(err, auth.ErrFenceRequired):
		s.writeJSON(w, http.StatusConflict, DrainedErrorWire{Error: "the tenant's fence is required", Detail: "fence_required", Guarded: true})
	case errors.Is(err, auth.ErrFenceMoved):
		s.writeJSON(w, http.StatusConflict, DrainedErrorWire{Error: "the tenant has been resumed since its fence was read", Detail: "fence_moved", Guarded: true})
	case errors.As(err, &moved):
		s.writeJSON(w, http.StatusConflict, DrainedErrorWire{Error: moved.Error(), Detail: "incarnation_moved", Guarded: true})
	case errors.As(err, &refused):
		body := DrainedErrorWire{Error: refused.Error(), Detail: refused.Reason, Guarded: true}
		if refused.Reason == auth.DropRefusedUnsettledRuns {
			n := refused.Unsettled
			body.Unsettled = &n
		}
		s.writeJSON(w, http.StatusConflict, body)
	default:
		return false
	}
	return true
}

// handleSuspendDrained serves POST /api/admin/tenants/{tenant}/suspend-drained: suspend the tenant only if
// it has no unsettled run, counted under its row's lock, and only if the request still describes it.
//
// Who may call is /suspend's: an admin key, any tenant; any other operator key, only a tenant its principal
// created, and a tenant it did not create answers /suspend's 404, the same body as a tenant that does not
// exist. A tenant key never reaches it.
func (s *apiServer) handleSuspendDrained(w http.ResponseWriter, r *http.Request, tenant string) {
	gw := &guardedReplyWriter{writeJSON: s.writeJSON, w: w}
	defer gw.finish()
	w = gw

	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	creator, ok := s.provisionActor(w, r)
	if !ok {
		return
	}
	store, ok := s.provisioner.(drainedTenantStore)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "guarded tenant routes are not available on this worker")
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	notAfter, fence, incarnation, ok := s.parseDrainedBody(w, r)
	if !ok {
		return
	}

	op, _ := auth.OperatorFromContext(r.Context())
	req := auth.DrainedSuspendRequest{TenantID: tid, NotAfter: notAfter, Fence: fence, Incarnation: incarnation}
	if !op.IsAdmin() {
		req.OnlyCreator = creator
	}
	got, err := store.SuspendDrained(r.Context(), req)
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		s.writeError(w, http.StatusNotFound, "not found")
		return
	case s.writeDrainedRefusal(w, err):
		return
	case err != nil:
		slog.Error("admin: suspend-drained failed", "tenant_id", tid, "error", err)
		s.writeError(w, http.StatusInternalServerError, "changing the tenant's suspension failed")
		return
	}
	// Said only once the tenant is known to exist, so the audit row lands on ITS chain.
	auth.NoteAuditTarget(r.Context(), tid)
	slog.Warn("admin: suspended tenant (drained)", "tenant_id", tid, "incarnation", got.Incarnation, "admin", op.IsAdmin(), "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, DrainedTenantReplyWire{TenantID: tid.String(), Suspended: true, Fence: got.DrainFence, Incarnation: got.Incarnation, Guarded: true})
}

// handleResumeDrained serves POST /api/admin/tenants/{tenant}/resume-drained: the back-out of a drained
// suspend. It resumes the tenant only if it is still the incarnation the caller names, compared on the
// locked row.
//
// ADMIN ONLY, for resume's reason: the flag does not record who set it. The scope gate does not admit it to a
// provision key and the handler refuses one again, so a change to the gate cannot turn into a provisioner
// lifting an operator's suspension. The plain /resume takes no body and is unchanged.
func (s *apiServer) handleResumeDrained(w http.ResponseWriter, r *http.Request, tenant string) {
	gw := &guardedReplyWriter{writeJSON: s.writeJSON, w: w}
	defer gw.finish()
	w = gw

	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if _, ok := s.provisionActor(w, r); !ok {
		return
	}
	op, _ := auth.OperatorFromContext(r.Context())
	if !op.IsAdmin() {
		s.writeError(w, http.StatusForbidden, "resuming a tenant requires an admin operator key")
		return
	}
	store, ok := s.provisioner.(drainedTenantStore)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "guarded tenant routes are not available on this worker")
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	var body resumeDrainedRequestBody
	if !s.decodeDrainedBody(w, r, &body) {
		return
	}
	if body.Incarnation <= 0 {
		s.writeError(w, http.StatusBadRequest, "incarnation is required and must be a positive integer")
		return
	}

	got, err := store.ResumeDrained(r.Context(), tid, body.Incarnation)
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		s.writeError(w, http.StatusNotFound, "not found")
		return
	case s.writeDrainedRefusal(w, err):
		return
	case err != nil:
		slog.Error("admin: resume-drained failed", "tenant_id", tid, "error", err)
		s.writeError(w, http.StatusInternalServerError, "changing the tenant's suspension failed")
		return
	}
	auth.NoteAuditTarget(r.Context(), tid)
	slog.Warn("admin: resumed tenant (drained)", "tenant_id", tid, "incarnation", got.Incarnation, "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, DrainedTenantReplyWire{TenantID: tid.String(), Suspended: false, Fence: got.DrainFence, Incarnation: got.Incarnation, Guarded: true})
}
