package main

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/internal/auditexpect"
	"github.com/cleat-team/cleat/internal/tenantdrop"
)

// handleDropTenant serves the plain DELETE and checked POST tenant drops (cleat#3552, B3b-2): it removes a tenant and
// everything it owns, and leaves a tombstone. This is the destructive step of the tenant-provisioning design.
//
// It is refused unless every one of these holds, and the order is the order they are checked in:
//
//  1. the caller is an operator, and its scope reaches the route (the scope gate, before this runs);
//  2. the tenant id in the path is a UUID and not the default tenant;
//  3. the X-Confirm header is that same id, typed back. A header and not a query parameter, because query
//     strings are logged; the same shape force-complete uses. It is checked before anything is read, so a
//     malformed request reveals nothing about a tenant;
//  4. the request supplies its audit disposition and, on drop-checked, the planned incarnation;
//  5. the tenant exists and the caller has a claim to it: an admin key has one to any tenant, a
//     provision-scoped key only to a tenant its principal created. A tenant that does not exist, one the
//     caller did not create and one made offline all answer the same 404;
//  6. the requested incarnation, when supplied, matches the tenant's locked row;
//  7. the tenant is suspended (409 not_suspended), so that no new work is arriving;
//  8. the tenant has no unsettled run (409 unsettled_runs, with the count): deleting a run that is
//     executing makes its next heartbeat fail on a fence it no longer has.
//
// Steps 5 through 8 and any audit comparison run inside the drop transaction, under a lock on the tenant's row, so a resume
// cannot slip between the check and the delete. The drop writes a tombstone atomically with itself (see
// the tombstone migration), which is what makes a repeat answer 200 already_dropped, and what stops the id being
// reused unless an operator deletes the tombstone.
//
// A PROVISION-SCOPED KEY MAY DROP A TENANT ITS PRINCIPAL CREATED (owner decision D54, 2026-10-30, recorded
// on cleat#3608). That SUPERSEDES the design comment that said a drop would be operator-only and never the
// provisioner's: the instruction that followed it was "the same callers as suspend", which is what is built,
// and D54 settled the question that way. The scope gate and the matrix row in
// auth/a_scoped_operator_key_reaches_only_its_routes_test.go say the same, so the three agree.
//
// IT DOES NOT CALL NoteAuditTarget, on purpose. The audit log puts an operator's request on the chain of
// the tenant the handler names, and this tenant's chain is deleted with it; naming it would put the record
// of the drop on a chain that no longer exists, or start a new chain for a dead id. With no target the row
// goes on the DEFAULT tenant's chain, attributed to the operator, where it survives. The tombstone records
// where each of the dropped tenant's chains ended.
//
// THE AUDIT ROW IS NOT ATOMIC WITH THE DROP. The audit middleware enqueues it after this handler returns,
// so a crash between the commit and the enqueue loses it. The tombstone is the atomic record.
//
// What the reply does not say is that the worker has finished with the tenant. The egress allowlist is
// cached per tenant and a dropped tenant's entry is honoured until its TTL (30 s by default) runs out,
// after which the lookup finds nothing and denies. Nothing else a worker holds for the tenant is acted on
// once its keys and rows are gone, but this is the one place a dropped tenant keeps working for a moment.
func (s *apiServer) handleDropTenant(w http.ResponseWriter, r *http.Request, tenant string, checked bool) {
	method := http.MethodDelete
	if checked {
		method = http.MethodPost
	}
	if r.Method != method {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	actor, ok := s.provisionActor(w, r)
	if !ok {
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	if tid == uuid.Nil {
		s.writeError(w, http.StatusBadRequest, "the default tenant cannot be dropped")
		return
	}
	if confirm := r.Header.Values("X-Confirm"); len(confirm) != 1 || confirm[0] != tid.String() {
		s.writeError(w, http.StatusBadRequest, "X-Confirm header must be the id of the tenant being dropped")
		return
	}

	op, _ := auth.OperatorFromContext(r.Context())
	req := auth.DropRequest{TenantID: tid, DroppedBy: actor, Schema: s.schema}
	if !s.readDropHeaders(w, r, checked, &req) {
		return
	}
	if !op.IsAdmin() {
		req.OnlyCreator = actor
	}

	res, err := s.provisioner.DropTenant(r.Context(), req)
	var refused *auth.DropRefusedError
	var incarnationMoved *auth.IncarnationMovedError
	var coverageMoved *auth.DropAuditCoverageError
	var unchained *auth.DropUnchainedError
	var auditMoved *tenantdrop.ErrAuditMoved
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		if checked {
			s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found", "reason": "tenant_not_found"})
		} else {
			s.writeError(w, http.StatusNotFound, "not found")
		}
		return
	case errors.As(err, &incarnationMoved):
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": incarnationMoved.Error(), "reason": "incarnation_moved", "incarnation": incarnationMoved.Requested})
		return
	case errors.As(err, &coverageMoved):
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": coverageMoved.Error(), "reason": "audit_moved", "observed": coverageMoved.Observed})
		return
	case errors.As(err, &unchained):
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": unchained.Error(), "reason": "audit_unchained", "unchained": unchained.Counts})
		return
	case errors.As(err, &auditMoved):
		s.writeAuditMoved(w, auditMoved)
		return
	case errors.As(err, &refused):
		body := map[string]any{"error": refused.Error(), "reason": refused.Reason}
		if refused.Reason == auth.DropRefusedUnsettledRuns {
			body["unsettled_runs"] = refused.Unsettled
		}
		s.writeJSON(w, http.StatusConflict, body)
		return
	case err != nil:
		// The detail goes to the log: a database error can name a table, a constraint or a value.
		slog.Error("admin: drop tenant failed", "tenant_id", tid, "error", err)
		s.writeError(w, http.StatusInternalServerError, "dropping the tenant failed")
		return
	}

	t := res.Tombstone
	if !res.AlreadyDropped && res.AuditExpectation == "none" {
		slog.Warn("admin: dropped tenant with audit loss accepted", "tenant_id", tid, "caller", actor, "operator", operatorFromContext(r))
	}
	if !res.AlreadyDropped && res.AuditUnchainedLoss > 0 {
		slog.Warn("admin: dropped tenant with unchained audit rows' loss accepted", "tenant_id", tid, "caller", actor, "operator", operatorFromContext(r), "count", res.AuditUnchainedLoss)
	}
	var incarnation any
	if t.Incarnation != nil {
		incarnation = *t.Incarnation
	}
	slog.Warn("admin: dropped tenant", "tenant_id", tid, "name", t.Name, "dropped_by", t.DroppedBy,
		"already_dropped", res.AlreadyDropped, "incarnation", incarnation, "audit_expectation", res.AuditExpectation, "admin", op.IsAdmin(), "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, dropReplyBody(res, tid))
}

// dropReplyBody is the 200 body of a drop: the plain drop, drop-checked and drop-drained all answer it.
func dropReplyBody(res auth.DropResult, tid uuid.UUID) DropTenantReplyWire {
	t := res.Tombstone
	body := DropTenantReplyWire{
		TenantID:           tid.String(),
		Dropped:            true,
		AlreadyDropped:     res.AlreadyDropped,
		DroppedAt:          t.DroppedAt.UTC().Format("2006-01-02T15:04:05.000000Z07:00"),
		DroppedBy:          t.DroppedBy,
		Incarnation:        t.Incarnation,
		AuditExpectation:   res.AuditExpectation,
		AuditUnchainedLoss: res.AuditUnchainedLoss,
		// The two chains are reported independently: a tenant can have a head in one stream and
		// not the other, and each key says so on its own.
	}
	if t.AuditChainSeq != nil && t.AuditChainHash != nil {
		body.AuditChain = &AuditChainWire{Seq: *t.AuditChainSeq, Hash: *t.AuditChainHash}
	}
	if t.AuditDomainChainSeq != nil && t.AuditDomainChainHash != nil {
		body.AuditDomainChain = &AuditChainWire{Seq: *t.AuditDomainChainSeq, Hash: *t.AuditDomainChainHash}
	}
	for _, schema := range res.AuditCoverage.Schemas {
		for _, stream := range schema.Streams {
			body.AuditChains = append(body.AuditChains, DropAuditChainWire{Schema: schema.Schema, Stream: stream.Stream, Seq: stream.Seq, Hash: stream.Hash, Events: stream.Events})
		}
	}
	return body
}

func (s *apiServer) readDropHeaders(w http.ResponseWriter, r *http.Request, checked bool, req *auth.DropRequest) bool {
	incarnation := r.Header.Values("X-Tenant-Incarnation")
	expect := r.Header.Values("X-Audit-Expect")
	if checked {
		if len(incarnation) == 0 {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "X-Tenant-Incarnation is required", "reason": "incarnation_required"})
			return false
		}
		if len(incarnation) != 1 || strings.Trim(incarnation[0], "0123456789") != "" {
			s.writeError(w, http.StatusBadRequest, "X-Tenant-Incarnation must be a positive decimal integer")
			return false
		}
		n, err := strconv.ParseInt(incarnation[0], 10, 64)
		if err != nil || n <= 0 {
			s.writeError(w, http.StatusBadRequest, "X-Tenant-Incarnation must be a positive decimal integer")
			return false
		}
		req.Incarnation = &n
	} else if len(incarnation) != 0 || len(expect) != 0 {
		s.writeError(w, http.StatusBadRequest, "X-Tenant-Incarnation and X-Audit-Expect require drop-checked")
		return false
	}
	return s.readAuditDisposition(w, r, req)
}

// readAuditDisposition reads the one audit disposition a drop must carry: X-Audit-Expect, or X-Audit-Loss:
// accepted. Exactly one, or a 400.
func (s *apiServer) readAuditDisposition(w http.ResponseWriter, r *http.Request, req *auth.DropRequest) bool {
	expect := r.Header.Values("X-Audit-Expect")
	loss := r.Header.Values("X-Audit-Loss")
	if len(expect) > 1 || len(loss) > 1 || len(expect) != 0 && len(loss) != 0 {
		s.writeError(w, http.StatusBadRequest, "send exactly one audit disposition header")
		return false
	}
	if len(expect) == 1 {
		decoded, err := auditexpect.DecodeHeader(expect[0])
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid X-Audit-Expect header")
			return false
		}
		req.AuditExpectation = &decoded
		return true
	}
	if len(loss) == 1 && loss[0] == "accepted" {
		return true
	}
	s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "an audit disposition is required", "reason": "audit_disposition_required"})
	return false
}

func (s *apiServer) writeAuditMoved(w http.ResponseWriter, auditMoved *tenantdrop.ErrAuditMoved) {
	s.writeJSON(w, http.StatusConflict, auditMovedBody(auditMoved))
}

// auditMovedBody is the 409 body of an audit relation that moved, shared by drop-checked and drop-drained.
func auditMovedBody(auditMoved *tenantdrop.ErrAuditMoved) map[string]any {
	body := map[string]any{"error": "the audit relations moved", "reason": "audit_moved", "phase": auditMoved.Phase}
	if auditMoved.Expected.ID != 0 {
		body["expected"] = auditMoved.Expected
	}
	if auditMoved.Mode != "" {
		body["mode"] = auditMoved.Mode
	}
	if auditMoved.Stream != "" {
		body["stream"] = auditMoved.Stream
	}
	if auditMoved.Locks != nil {
		body["locks"] = auditMoved.Locks
	} else if auditMoved.Phase == "comparison_identity" || auditMoved.Phase == "post_delete_identity" {
		// An identity comparison that observed no new lock says so explicitly ("nothing
		// added") instead of leaving the reader to infer it from an absent key.
		body["locks"] = []tenantdrop.AuditLock{}
	}
	if len(auditMoved.Added) > 0 {
		body["added"] = auditMoved.Added
	}
	if len(auditMoved.Missing) > 0 {
		body["missing"] = auditMoved.Missing
	}
	return body
}

// handleDropDrained serves POST /api/admin/tenants/{tenant}/drop-drained (cleat#3552 S5c-2b, with S5d): the
// drop-checked of a tenant that was drained, bound to the moment the caller read it. The body is
// {"not_after", "fence", "incarnation"}; the store checks them in checkDrained's order, under the tenant
// row's lock, before it checks the tenant is suspended and settled.
//
// What it asks beyond the other drops, in the order it is checked here: X-Confirm typed back, as the drop; an
// audit disposition (X-Audit-Expect, or X-Audit-Loss: accepted) because the drop deletes the tenant's audit
// chains and the choice is not the caller's to omit; and no X-Tenant-Incarnation header, because the
// incarnation is in the body and two places for one value is a way to send two. A repeat of a drop that
// committed answers 200 already_dropped only to its creator and only for the tombstone's own fence.
//
// Every reply carries "guarded": true. Like the drop it does not call NoteAuditTarget.
func (s *apiServer) handleDropDrained(w http.ResponseWriter, r *http.Request, tenant string) {
	gw := &guardedReplyWriter{writeJSON: s.writeJSON, w: w}
	defer gw.finish()
	w = gw

	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	actor, ok := s.provisionActor(w, r)
	if !ok {
		return
	}
	if _, ok := s.provisioner.(drainedTenantStore); !ok {
		s.writeError(w, http.StatusNotImplemented, "guarded tenant routes are not available on this worker")
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	if tid == uuid.Nil {
		s.writeError(w, http.StatusBadRequest, "the default tenant cannot be dropped")
		return
	}
	if confirm := r.Header.Values("X-Confirm"); len(confirm) != 1 || confirm[0] != tid.String() {
		s.writeError(w, http.StatusBadRequest, "X-Confirm header must be the id of the tenant being dropped")
		return
	}
	if len(r.Header.Values("X-Tenant-Incarnation")) != 0 {
		s.writeError(w, http.StatusBadRequest, "X-Tenant-Incarnation is not accepted here: send the incarnation in the body")
		return
	}
	req := auth.DropRequest{TenantID: tid, DroppedBy: actor, Schema: s.schema}
	if !s.readAuditDisposition(w, r, &req) {
		return
	}
	notAfter, fence, incarnation, ok := s.parseDrainedBody(w, r)
	if !ok {
		return
	}
	req.NotAfter, req.Fence, req.Incarnation = &notAfter, fence, &incarnation
	op, _ := auth.OperatorFromContext(r.Context())
	if !op.IsAdmin() {
		req.OnlyCreator = actor
	}

	res, err := s.provisioner.DropTenant(r.Context(), req)
	var coverageMoved *auth.DropAuditCoverageError
	var unchained *auth.DropUnchainedError
	var auditMoved *tenantdrop.ErrAuditMoved
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found", "reason": "tenant_not_found"})
		return
	case s.writeDrainedRefusal(w, err):
		return
	case errors.As(err, &coverageMoved):
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": coverageMoved.Error(), "reason": "audit_moved", "detail": "audit_moved", "observed": coverageMoved.Observed})
		return
	case errors.As(err, &unchained):
		s.writeJSON(w, http.StatusConflict, map[string]any{"error": unchained.Error(), "reason": "audit_unchained", "detail": "audit_unchained", "unchained": unchained.Counts})
		return
	case errors.As(err, &auditMoved):
		body := auditMovedBody(auditMoved)
		body["detail"] = "audit_moved"
		s.writeJSON(w, http.StatusConflict, body)
		return
	case err != nil:
		// The detail goes to the log: a database error can name a table, a constraint or a value.
		slog.Error("admin: drop-drained failed", "tenant_id", tid, "error", err)
		s.writeError(w, http.StatusInternalServerError, "dropping the tenant failed")
		return
	}
	if !res.AlreadyDropped && res.AuditExpectation == "none" {
		slog.Warn("admin: dropped tenant with audit loss accepted", "tenant_id", tid, "caller", actor, "operator", operatorFromContext(r))
	}
	if !res.AlreadyDropped && res.AuditUnchainedLoss > 0 {
		slog.Warn("admin: dropped tenant with unchained audit rows' loss accepted", "tenant_id", tid, "caller", actor, "operator", operatorFromContext(r), "count", res.AuditUnchainedLoss)
	}
	slog.Warn("admin: dropped tenant (drained)", "tenant_id", tid, "name", res.Tombstone.Name, "dropped_by", res.Tombstone.DroppedBy,
		"already_dropped", res.AlreadyDropped, "incarnation", incarnation, "audit_expectation", res.AuditExpectation, "admin", op.IsAdmin(), "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, GuardedDropTenantReplyWire{DropTenantReplyWire: dropReplyBody(res, tid), Guarded: true})
}
