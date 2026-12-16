package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

// TenantQuotaWire is the complete quota returned on a successful GET or PUT.
type TenantQuotaWire struct {
	LimitCount    int64 `json:"limit_count"`
	WindowSeconds int32 `json:"window_seconds"`
	Enforce       bool  `json:"enforce"`
}

func (s *apiServer) handleAdminQuota(w http.ResponseWriter, r *http.Request, tenant, resource string) {
	// A client resolving an ambiguous write needs a fresh read, including
	// when it authenticates with X-Cleat-API-Key through a shared proxy.
	w.Header().Set("Cache-Control", "no-store")
	creator, ok := s.requireProvisionOperator(w, r)
	if !ok {
		return
	}
	if r.URL.RawPath != "" {
		s.writeError(w, http.StatusNotFound, "not found")
		return
	}
	id, err := uuid.Parse(tenant)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "tenant must be a UUID")
		return
	}
	if id.String() != tenant {
		s.writeError(w, http.StatusNotFound, "not found")
		return
	}

	op, _ := auth.OperatorFromContext(r.Context())
	onlyCreator := &creator
	if op.IsAdmin() {
		onlyCreator = nil
	}
	write := r.Method == http.MethodPut
	var match string
	var body TenantQuotaWire
	var reply quotaRevision
	prepared := false
	err = s.adminQuota.withTenant(r.Context(), id, onlyCreator, write, func() bool {
		auth.NoteAuditTarget(r.Context(), id)
		if write {
			match = quotaPrecondition(r.Header)
			if match == "" {
				s.writeError(w, http.StatusPreconditionRequired, "supply If-None-Match: * or one strong If-Match ETag")
				return false
			}
			body, ok = s.readQuotaBody(w, r)
			if !ok {
				return false
			}
		}
		prepared = true
		return true
	}, func(ctx context.Context, tx plugin.PluginTx) error {
		var err error
		if write {
			reply, err = setAdminQuota(ctx, tx, tenant, resource, match, body)
		} else {
			reply, err = readAdminQuota(ctx, tx, tenant, resource)
			if errors.Is(err, sql.ErrNoRows) {
				return auth.ErrTenantNotFound
			}
		}
		return err
	})
	switch {
	case errors.Is(err, auth.ErrTenantNotFound):
		s.writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, errQuotaUnavailable):
		s.writeError(w, http.StatusNotImplemented, "tenant quotas are unavailable on this worker")
	case errors.Is(err, errQuotaConflict):
		s.writeError(w, http.StatusPreconditionFailed, "quota precondition failed")
	case err != nil:
		s.writeStoreErrorDuring(w, r, "accessing the tenant quota", err)
	case prepared:
		w.Header().Set("ETag", reply.etag())
		s.writeJSON(w, http.StatusOK, reply.body)
	}
}

func quotaPrecondition(header http.Header) string {
	match, none := header.Values("If-Match"), header.Values("If-None-Match")
	switch {
	case len(match) == 0 && len(none) == 1 && none[0] == "*":
		return "*"
	case len(none) == 0 && len(match) == 1 && strongQuotaTag(match[0]):
		return match[0]
	default:
		return ""
	}
}

func strongQuotaTag(tag string) bool {
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		b := tag[i]
		if b <= ' ' || b == '"' || b == 0x7f {
			return false
		}
	}
	return true
}

func (s *apiServer) readQuotaBody(w http.ResponseWriter, r *http.Request) (TenantQuotaWire, bool) {
	raw, ok := s.readBody(w, r, s.configuredBodyLimit())
	if !ok {
		return TenantQuotaWire{}, false
	}
	var body struct {
		LimitCount    *int64 `json:"limit_count"`
		WindowSeconds *int32 `json:"window_seconds"`
		Enforce       *bool  `json:"enforce"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid quota body: "+err.Error())
		return TenantQuotaWire{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "invalid quota body: unexpected data after the JSON object")
		return TenantQuotaWire{}, false
	}
	if body.LimitCount == nil || *body.LimitCount <= 0 || body.WindowSeconds == nil ||
		*body.WindowSeconds <= 0 || body.Enforce == nil {
		s.writeError(w, http.StatusBadRequest, "quota requires positive limit_count and window_seconds and a boolean enforce")
		return TenantQuotaWire{}, false
	}
	return TenantQuotaWire{LimitCount: *body.LimitCount, WindowSeconds: *body.WindowSeconds, Enforce: *body.Enforce}, true
}
