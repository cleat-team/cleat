package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// POST /api/admin/tenants and POST /api/admin/tenants/{id}/confirm. cleat#3552, B2b-2.
//
// The handshake, and why a create does not simply return a key, is the comment at the top of
// auth/tenant_provision.go. This file is the HTTP half: who may call it, what is accepted, what
// is answered, and what is audited.

// tenantProvisioner is what the routes need from the store. An interface so the handlers can be
// tested without a database, and so a worker that cannot provision (MySQL, sharded) is a nil
// field rather than a branch scattered through the handlers.
type tenantProvisioner interface {
	ProvisionTenant(ctx context.Context, req auth.ProvisionRequest) (auth.ProvisionResult, error)
	ConfirmProvisionedTenant(ctx context.Context, tenantID, keyID uuid.UUID, creator string) (auth.ConfirmResult, error)

	// SetTenantSuspended acts on ANY tenant in either direction, and is reached only by an admin-scoped
	// key. SuspendTenantByCreator can only suspend, and only a tenant the named creator made; it is what
	// every other operator key gets (cleat#3552, B3a). There is deliberately no resume-by-creator.
	SetTenantSuspended(ctx context.Context, tenantID uuid.UUID, suspended bool) error
	SuspendTenantByCreator(ctx context.Context, tenantID uuid.UUID, creator string) error

	// DropPlanHeader is the cheap read that decides whether a caller may see a plan; DropPlanFacts is the
	// admin-connection half of the counts and is read only after it (cleat#3552, B3b-1b). Both read-only.
	DropPlanHeader(ctx context.Context, tenantID uuid.UUID) (auth.DropPlanHeader, error)
	DropPlanFacts(ctx context.Context, tenantID uuid.UUID) (auth.DropPlanFacts, error)

	// DropTenant removes a tenant and leaves its tombstone, in one transaction (cleat#3552, B3b-2).
	DropTenant(ctx context.Context, req auth.DropRequest) (auth.DropResult, error)

	// DeleteTombstone removes a dropped tenant's tombstone and returns what it held, which allows the id to be
	// provisioned again. Reached only by an admin-scoped key (cleat#3552, B3b-2b).
	DeleteTombstone(ctx context.Context, tenantID uuid.UUID) (auth.Tombstone, error)
}

// provisionBodyLimit bounds the request. The largest legitimate body is a few short strings.
const provisionBodyLimit = 64 << 10

type provisionTenantRequest struct {
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	OrgID       string `json:"org_id"`
	OrgName     string `json:"org_name"`
	Key         struct {
		Description string `json:"description"`
	} `json:"key"`
}

type provisionTenantJSON struct {
	TenantID    string `json:"tenant_id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	OrgID       string `json:"org_id"`
}

type provisionKeyJSON struct {
	KeyID string `json:"key_id"`
	// Secret appears in this response and nowhere else, ever: the database holds its hash.
	Secret          string `json:"secret"`
	Provisional     bool   `json:"provisional"`
	ValidForSeconds int64  `json:"valid_for_seconds"`
	Confirm         string `json:"confirm"`
}

type provisionTenantResponse struct {
	Outcome string              `json:"outcome"`
	Tenant  provisionTenantJSON `json:"tenant"`
	Key     *provisionKeyJSON   `json:"key,omitempty"`
}

// requireProvisionOperator identifies who is provisioning, or writes the refusal. The creator recorded on a
// tenant, and the only principal that may replay or confirm its creation, is the operator key's
// principal, or the key itself for a key with none.
//
// An OPERATOR credential is required, and that check is not redundant with the scope gate: a
// TENANT key reaches /api/admin/* too when --enable-admin-api is on (adminAPIOnly's doc comment),
// and it must not be able to create tenants.
func (s *apiServer) requireProvisionOperator(w http.ResponseWriter, r *http.Request) (creator string, ok bool) {
	op, isOperator := auth.OperatorFromContext(r.Context())
	if !isOperator {
		s.writeError(w, http.StatusForbidden, "this route requires an operator credential")
		return "", false
	}
	if op.Principal != "" {
		return op.Principal, true
	}
	return op.String(), true
}

const tenantProvisionerUnavailable = "tenant provisioning is not available on this worker: it needs PostgreSQL or SQL Server and a worker that is not sharded"

func (s *apiServer) requireTenantProvisioner(w http.ResponseWriter) bool {
	if s.provisioner == nil {
		s.writeError(w, http.StatusNotImplemented, tenantProvisionerUnavailable)
		return false
	}
	return true
}

// provisionActor checks the operator credential and provisioner availability for lifecycle routes.
func (s *apiServer) provisionActor(w http.ResponseWriter, r *http.Request) (string, bool) {
	creator, ok := s.requireProvisionOperator(w, r)
	if !ok || !s.requireTenantProvisioner(w) {
		return "", false
	}
	return creator, true
}

func (s *apiServer) refusesRoleTenantCreate() bool {
	return s.tenantIsolation == isolationRole && (s.provisioner == nil || s.roleCreate == nil)
}

func (s *apiServer) handleProvisionTenant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	creator, ok := s.requireProvisionOperator(w, r)
	if !ok {
		return
	}
	if s.refusesRoleTenantCreate() {
		message := "tenant creation cannot provision the required database role under --tenant-isolation=role"
		if s.provisioner == nil {
			message += ". " + tenantProvisionerUnavailable
		}
		s.writeJSON(w, http.StatusNotImplemented, map[string]string{
			"error": message, "reason": "role_provisioning_unsupported",
		})
		return
	}
	if !s.requireTenantProvisioner(w) {
		return
	}

	// Bounded by readBody, which answers an oversized body with the 413 that names the limit
	// (TestEveryBoundedBodyGoesThroughTheHelper forbids bounding it here), and then decoded strictly.
	raw, ok := s.readBody(w, r, bodyLimit{provisionBodyLimit, "fixed for the tenant provisioning endpoint and not moved by --max-body-size"})
	if !ok {
		return
	}
	var body provisionTenantRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	// One object and then the end. Decode reads a single value and stops, so without this a second
	// object after the first is accepted and ignored.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "invalid request body: unexpected data after the JSON object")
		return
	}
	req := auth.ProvisionRequest{
		Name: body.Name, DisplayName: body.DisplayName, OrgName: body.OrgName,
		KeyDescription: body.Key.Description, Creator: creator,
	}
	if body.TenantID != "" {
		id, err := uuid.Parse(body.TenantID)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "tenant_id must be a UUID")
			return
		}
		if id == uuid.Nil {
			s.writeError(w, http.StatusBadRequest, "tenant_id may not be the nil UUID: it is the default tenant")
			return
		}
		req.TenantID = id // canonical from here on, whatever spelling arrived
	}
	if body.OrgID != "" {
		id, err := uuid.Parse(body.OrgID)
		if err != nil || id == uuid.Nil {
			s.writeError(w, http.StatusBadRequest, "org_id must be a non-nil UUID")
			return
		}
		req.OrgID = id
	}
	if (req.OrgID == uuid.Nil) == (strings.TrimSpace(req.OrgName) == "") {
		s.writeError(w, http.StatusBadRequest, "give exactly one of org_id and org_name")
		return
	}
	req.OrgName = strings.TrimSpace(req.OrgName)

	// cleat#3772, D82: not on a connection that is not subject to row-level security. After the body is
	// validated, so a malformed request still answers 400 and not this.
	if s.tenantCreationGuard != nil {
		refusal, err := s.tenantCreationGuard(r.Context())
		if err != nil {
			s.writeStoreErrorDuring(w, r, "checking whether this connection is subject to row-level security", err)
			return
		}
		if refusal != nil {
			s.writeError(w, http.StatusConflict, refusal.Message())
			return
		}
	}

	create := s.provisioner.ProvisionTenant
	if s.tenantIsolation == isolationRole {
		create = s.roleCreate
	}
	res, err := create(r.Context(), req)
	if errors.Is(err, errTenantRoleProvision) {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "tenant database role provisioning failed", "reason": "role_provisioning_failed",
		})
		return
	}
	if err != nil {
		s.writeProvisionError(w, err)
		return
	}
	// Said only once the tenant exists, so the audit row lands on ITS chain with the principal as
	// the subject. A refusal above names no tenant and stays on the default chain (cleat#3559).
	auth.NoteAuditTarget(r.Context(), res.Tenant.ID)
	slog.Warn("admin: provision tenant", "tenant_id", res.Tenant.ID, "outcome", string(res.Outcome),
		"creator", creator, "key_issued", res.Key != nil, "operator", operatorFromContext(r))

	out := provisionTenantResponse{
		Outcome: string(res.Outcome),
		Tenant: provisionTenantJSON{
			TenantID: res.Tenant.ID.String(), Name: res.Tenant.Name,
			DisplayName: res.Tenant.DisplayName, OrgID: res.Tenant.OrgID.String(),
		},
	}
	if res.Key != nil {
		out.Key = &provisionKeyJSON{
			KeyID: res.Key.KeyID.String(), Secret: res.Key.Secret, Provisional: true,
			ValidForSeconds: int64(res.Key.ValidFor.Seconds()),
			Confirm:         "POST /api/admin/tenants/" + res.Tenant.ID.String() + `/confirm with {"key_id":"` + res.Key.KeyID.String() + `"}`,
		}
	}
	status := http.StatusOK
	if res.Outcome == auth.ProvisionCreated {
		status = http.StatusCreated
	}
	// A response that carries a secret is never cached.
	w.Header().Set("Cache-Control", "no-store")
	s.writeJSON(w, status, out)
}

// handleConfirmProvisionedTenant makes ONE provisional key permanent: the one named in the body. It is
// sent LAST, after the creator has stored that key durably: that ordering is the whole point.
//
// The key is named because a replay can reissue it. A confirm that took no key made permanent whichever
// provisional key was live, which after a retry crossed with a stalled original is a key nobody holds
// (cleat-review, #3568). Naming it turns that into a 409 and a replay.
func (s *apiServer) handleConfirmProvisionedTenant(w http.ResponseWriter, r *http.Request, tenant string) {
	if r.Method != http.MethodPost {
		s.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	creator, ok := s.provisionActor(w, r)
	if !ok {
		return
	}
	tid, err := uuid.Parse(tenant)
	if err != nil || tid == uuid.Nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	raw, ok := s.readBody(w, r, bodyLimit{provisionBodyLimit, "fixed for the tenant provisioning endpoint and not moved by --max-body-size"})
	if !ok {
		return
	}
	var body ConfirmTenantRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, `invalid request body: send {"key_id": "<the key_id the create returned>"}: `+err.Error())
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "invalid request body: unexpected data after the JSON object")
		return
	}
	kid, err := uuid.Parse(body.KeyID)
	if err != nil || kid == uuid.Nil {
		s.writeError(w, http.StatusBadRequest, "key_id must be the UUID of the key the create returned")
		return
	}
	res, err := s.provisioner.ConfirmProvisionedTenant(r.Context(), tid, kid, creator)
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		// The same answer for an id that does not exist and for one this principal did not create.
		s.writeError(w, http.StatusNotFound, "not found")
		return
	case errors.Is(err, auth.ErrNoProvisionalKey):
		s.writeJSON(w, http.StatusConflict, map[string]any{
			"error":  err.Error(),
			"reason": "no_provisional_key",
		})
		return
	case err != nil:
		slog.Error("admin: confirm tenant failed", "tenant_id", tid, "error", err)
		s.writeError(w, http.StatusInternalServerError, "confirming the tenant failed")
		return
	}
	auth.NoteAuditTarget(r.Context(), tid)
	slog.Warn("admin: confirm tenant", "tenant_id", tid, "key_id", kid, "confirmed", res.Confirmed,
		"already_confirmed", res.AlreadyConfirmed, "creator", creator, "operator", operatorFromContext(r))
	s.writeJSON(w, http.StatusOK, ConfirmTenantReplyWire{
		TenantID: tid.String(), KeyID: kid.String(), Confirmed: res.Confirmed, AlreadyConfirmed: res.AlreadyConfirmed,
	})
}

func (s *apiServer) writeProvisionError(w http.ResponseWriter, err error) {
	var conflict *auth.ProvisionConflictError
	switch {
	case errors.As(err, &conflict):
		body := map[string]any{"error": conflict.Error(), "reason": conflict.Reason}
		if len(conflict.Fields) > 0 {
			body["fields"] = conflict.Fields
		}
		s.writeJSON(w, http.StatusConflict, body)
	case errors.Is(err, auth.ErrOrgNotFound):
		s.writeError(w, http.StatusNotFound, "org not found")
	default:
		// The detail goes to the log: a database error can name a table, a constraint or a value.
		slog.Error("admin: provision tenant failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "provisioning the tenant failed")
	}
}

// tenantProvisionerFor returns the provisioner a worker should serve, or nil when it cannot.
//
// MySQL is single-tenant by decision (tiers.yaml), so there is nothing to provision into; a
// sharded worker is refused because the rotating claim that serves many tenants is unavailable
// on it, so a tenant created there would never run anything. Nil makes both routes answer 501
// with that explanation, rather than 500 from a statement that cannot succeed.
func tenantProvisionerFor(driver string, store any, resolver *auth.TenantStore) tenantProvisioner {
	if resolver == nil {
		return nil
	}
	if driver != auth.DialectPostgres && driver != auth.DialectMSSQL {
		return nil
	}
	if _, sharded := store.(*engine.ShardedStore); sharded {
		return nil
	}
	return resolver
}
