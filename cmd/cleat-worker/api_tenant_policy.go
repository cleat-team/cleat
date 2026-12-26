package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// READ: engine.TenantPolicyRevision shares the limits row's revision. Encode the
// whole revision (including shards) as an opaque string, preserving timestamp precision.
func policyRevisionString(rev engine.TenantPolicyRevision) *string {
	if !rev.Existed && rev.Shards == nil {
		return nil
	}
	var out strings.Builder
	fmt.Fprintf(&out, "v1:%t:%s", rev.Existed, rev.UpdatedAt.UTC().Format(time.RFC3339Nano))
	keys := make([]string, 0, len(rev.Shards))
	for key := range rev.Shards {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		shard := rev.Shards[key]
		fmt.Fprintf(&out, ";%q:%t:%s", key, shard.Existed, shard.UpdatedAt.UTC().Format(time.RFC3339Nano))
	}
	value := out.String()
	return &value
}

func policyNullableDays(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}
func policyNullableLevel(v engine.ReadLoggingLevel) *engine.ReadLoggingLevel {
	if v == "" {
		return nil
	}
	return &v
}
func policyWindowJSON(v engine.RetentionWindow) (*int, *bool) {
	if v.Days == 0 && !v.Forever {
		return nil, nil
	}
	return policyNullableDays(v.Days), &v.Forever
}

func policyResponse(p engine.TenantPolicy, rev engine.TenantPolicyRevision, b engine.TenantPolicyBounds) TenantPolicyWire {
	ed, ef := policyWindowJSON(p.RetentionEvents)
	cd, cf := policyWindowJSON(p.RetentionCompleted)
	dd, df := policyWindowJSON(p.RetentionDeadLetter)
	return TenantPolicyWire{
		Revision:                   policyRevisionString(rev),
		InEffect:                   false,
		EffectNotice:               "No worker reads these values yet: audit read logging waits for S4 and retention waits for S6.",
		AuditReadLogging:           policyNullableLevel(p.ReadLogging),
		RetentionEventsDays:        ed,
		RetentionEventsForever:     ef,
		RetentionCompletedDays:     cd,
		RetentionCompletedForever:  cf,
		RetentionDeadLetterDays:    dd,
		RetentionDeadLetterForever: df,
		Bounds: TenantPolicyBoundsWire{
			AuditReadFloor:                 b.ReadFloor,
			RetentionEventsFloorDays:       policyNullableDays(b.EventsFloorDays),
			RetentionEventsCeilingDays:     policyNullableDays(b.EventsCeilingDays),
			RetentionCompletedFloorDays:    policyNullableDays(b.CompletedFloorDays),
			RetentionCompletedCeilingDays:  policyNullableDays(b.CompletedCeilingDays),
			RetentionDeadLetterFloorDays:   policyNullableDays(b.DeadLetterFloorDays),
			RetentionDeadLetterCeilingDays: policyNullableDays(b.DeadLetterCeilingDays),
		},
	}
}

type tenantPolicyWriteRequest struct {
	Revision          json.RawMessage `json:"revision" cleat:"required"`
	Level             json.RawMessage `json:"audit_read_logging"`
	EventsDays        json.RawMessage `json:"retention_events_days"`
	EventsForever     json.RawMessage `json:"retention_events_forever"`
	CompletedDays     json.RawMessage `json:"retention_completed_days"`
	CompletedForever  json.RawMessage `json:"retention_completed_forever"`
	DeadLetterDays    json.RawMessage `json:"retention_dead_letter_days"`
	DeadLetterForever json.RawMessage `json:"retention_dead_letter_forever"`
}

func policyIsNull(v json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(v), []byte("null")) }

// READ: validation applies to fields presented by this write. An operator raising
// a bound does not prevent a tenant from changing an unrelated field or clearing one.
func (req tenantPolicyWriteRequest) apply(p engine.TenantPolicy, b engine.TenantPolicyBounds) (engine.TenantPolicy, *string, error) {
	var revision *string
	if len(req.Revision) == 0 {
		return p, nil, fmt.Errorf("revision is required: use the value returned by GET, including null")
	}
	if err := json.Unmarshal(req.Revision, &revision); err != nil {
		return p, nil, fmt.Errorf("revision must be a string or null")
	}
	if len(req.Level) != 0 {
		p.ReadLogging = ""
		if !policyIsNull(req.Level) {
			var value string
			if err := json.Unmarshal(req.Level, &value); err != nil {
				return p, nil, fmt.Errorf("audit_read_logging must be all, writes_only or null")
			}
			p.ReadLogging = engine.ReadLoggingLevel(value)
			if p.ReadLogging != engine.ReadLoggingAll && p.ReadLogging != engine.ReadLoggingWritesOnly {
				return p, nil, fmt.Errorf("unknown audit_read_logging %q: allowed all or writes_only", value)
			}
			if b.ReadFloor == engine.ReadLoggingAll && p.ReadLogging == engine.ReadLoggingWritesOnly {
				return p, nil, fmt.Errorf("audit_read_logging is below audit_read_floor all")
			}
		}
	}
	for _, arm := range []struct {
		name           string
		days, forever  json.RawMessage
		value          *engine.RetentionWindow
		floor, ceiling int
	}{
		{"events", req.EventsDays, req.EventsForever, &p.RetentionEvents, b.EventsFloorDays, b.EventsCeilingDays},
		{"completed", req.CompletedDays, req.CompletedForever, &p.RetentionCompleted, b.CompletedFloorDays, b.CompletedCeilingDays},
		{"dead_letter", req.DeadLetterDays, req.DeadLetterForever, &p.RetentionDeadLetter, b.DeadLetterFloorDays, b.DeadLetterCeilingDays},
	} {
		if len(arm.days) == 0 && len(arm.forever) == 0 {
			continue
		}
		hasDays := len(arm.days) != 0 && !policyIsNull(arm.days)
		hasForever := len(arm.forever) != 0 && !policyIsNull(arm.forever)
		if hasDays && hasForever {
			return p, nil, fmt.Errorf("retention_%s_days and retention_%s_forever cannot both be non-null", arm.name, arm.name)
		}
		value := engine.RetentionWindow{}
		if hasDays {
			if err := json.Unmarshal(arm.days, &value.Days); err != nil || value.Days <= 0 || int64(value.Days) > 2147483647 {
				return p, nil, fmt.Errorf("retention_%s_days must be a positive 32-bit integer; use forever or null", arm.name)
			}
			if arm.floor > 0 && value.Days < arm.floor {
				return p, nil, fmt.Errorf("retention_%s_days is below retention_%s_floor_days %d", arm.name, arm.name, arm.floor)
			}
		}
		if hasForever {
			if err := json.Unmarshal(arm.forever, &value.Forever); err != nil {
				return p, nil, fmt.Errorf("retention_%s_forever must be a boolean or null", arm.name)
			}
		}
		if arm.ceiling > 0 && (value.Forever || value.Days > arm.ceiling) {
			return p, nil, fmt.Errorf("retention_%s exceeds retention_%s_ceiling_days %d (forever is refused against a written ceiling)", arm.name, arm.name, arm.ceiling)
		}
		*arm.value = value
	}
	return p, revision, nil
}

// handleTenantPolicy serves GET and PUT /api/tenant/policy.
//
// A method walk: the method is checked BEFORE the store and the authentication,
// so a wrong method is 405 with Allow: GET, PUT even on an unauthenticated
// request -- the reverse of the schedule routes' store-first order.
func (s *apiServer) handleTenantPolicy(w http.ResponseWriter, r *http.Request) {
	s.walkMethod(tenantPolicyRoute, w, r)
}

// tenantPolicyState runs the preamble both policy operations share: the store,
// the bounds reader, the writer, and the current policy read for update. It
// writes the response itself and returns ok=false when any of them refuses.
func (s *apiServer) tenantPolicyState(w http.ResponseWriter, r *http.Request) (engine.TenantPolicy, engine.TenantPolicyRevision, engine.TenantPolicyBounds, engine.TenantPolicyWriter, bool) {
	if s.store == nil {
		s.writeError(w, http.StatusNotImplemented, "tenant policy is not available on this worker")
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	if !s.requireAuth {
		s.writeError(w, http.StatusForbidden, "tenant policy needs authentication: start the worker with --require-auth")
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	if _, ok := auth.TenantIDFromContext(r.Context()); !ok {
		s.writeError(w, http.StatusUnauthorized, "authentication required: provide a tenant API key")
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	store, err := s.storeFor(r)
	if err != nil {
		s.writeStoreError(w, r, err)
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	boundsReader, ok := store.(engine.TenantPolicyBoundsReader)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "tenant policy bounds are not available on this store")
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	writer, ok := store.(engine.TenantPolicyWriter)
	if !ok {
		s.writeError(w, http.StatusNotImplemented, "tenant policy writing is not available on this store")
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	fail := func(err error) {
		slog.Error("tenant policy failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "tenant policy operation failed")
	}
	b, err := boundsReader.GetTenantPolicyBounds(r.Context())
	if err != nil {
		fail(err)
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	p, rev, err := writer.ReadTenantPolicyForUpdate(r.Context())
	if err != nil {
		fail(err)
		return engine.TenantPolicy{}, engine.TenantPolicyRevision{}, engine.TenantPolicyBounds{}, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	return p, rev, b, writer, true
}

// handleTenantPolicyGet serves GET /api/tenant/policy.
func (s *apiServer) handleTenantPolicyGet(w http.ResponseWriter, r *http.Request) {
	p, rev, b, _, ok := s.tenantPolicyState(w, r)
	if !ok {
		return
	}
	s.writeJSON(w, http.StatusOK, policyResponse(p, rev, b))
}

// handleTenantPolicyPut serves PUT /api/tenant/policy.
func (s *apiServer) handleTenantPolicyPut(w http.ResponseWriter, r *http.Request) {
	p, rev, b, writer, ok := s.tenantPolicyState(w, r)
	if !ok {
		return
	}
	fail := func(err error) {
		slog.Error("tenant policy failed", "error", err)
		s.writeError(w, http.StatusInternalServerError, "tenant policy operation failed")
	}
	raw, ok := s.readBody(w, r, bodyLimit{16 << 10, "fixed for the tenant policy endpoint and not moved by --max-body-size"})
	if !ok {
		return
	}
	var req tenantPolicyWriteRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		s.writeError(w, http.StatusBadRequest, "request body must be one JSON object")
		return
	}
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		s.writeError(w, http.StatusBadRequest, "unexpected data after the JSON object")
		return
	}
	next, presented, err := req.apply(p, b)
	if err != nil {
		s.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !reflect.DeepEqual(presented, policyRevisionString(rev)) {
		s.writeError(w, http.StatusConflict, "stale policy revision: GET the policy and retry")
		return
	}
	if err := writer.WriteTenantPolicy(r.Context(), next, rev); err != nil {
		if errors.Is(err, engine.ErrTenantSettingsConflict) {
			s.writeError(w, http.StatusConflict, "stale policy revision: GET the policy and retry")
			return
		}
		fail(err)
		return
	}
	p, rev, err = writer.ReadTenantPolicyForUpdate(r.Context())
	if err != nil {
		fail(err)
		return
	}
	s.writeJSON(w, http.StatusOK, policyResponse(p, rev, b))
}
