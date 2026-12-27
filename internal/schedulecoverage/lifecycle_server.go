package schedulecoverage

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Operator routes. They are served only when an operator token is configured, and the
// worker token opens none of them (and the operator token opens no enrollment route).
const (
	LifecyclePrefix = "/v1/lifecycle/"
	ActivatePath    = LifecyclePrefix + "activate"
	RevokePath      = LifecyclePrefix + "revoke"
	PreparePath     = LifecyclePrefix + "prepare"
	RecoverPath     = LifecyclePrefix + "recover"
	StatusPath      = LifecyclePrefix + "status"
)

// DefaultOperatorDeadline is how long an operator request may take from its arrival, lock
// wait included. It is a chosen bound, 5 s under the 60 s WriteTimeout of the binary, so
// that a response is written before the connection's write deadline drops it.
const DefaultOperatorDeadline = 55 * time.Second

// Drain bounds for a revoke request, in milliseconds. Both are chosen.
const (
	defaultDrainMS = 10_000
	maxDrainMS     = 30_000
)

// Server serves the worker enrollment route (unchanged), the operator lifecycle routes and,
// once EnableAdmissions is called, the per-lineage admission routes.
type Server struct {
	// OperatorDeadline overrides DefaultOperatorDeadline; set it before serving.
	OperatorDeadline time.Duration

	c          *Controller
	worker     http.Handler
	workerHash [32]byte
	operator   [32]byte
	hasOp      bool
	adm        *admissions // nil until EnableAdmissions
}

// NewServer builds the handler. An empty operatorToken serves no operator route.
func NewServer(c *Controller, workerToken, operatorToken string) *Server {
	s := &Server{c: c, worker: NewHandler(c, workerToken), workerHash: sha256.Sum256([]byte(workerToken))}
	if operatorToken != "" {
		s.operator, s.hasOp = sha256.Sum256([]byte(operatorToken)), true
	}
	return s
}

// LifecycleResponse is every operator route's body.
type LifecycleResponse struct {
	Status  string        `json:"status"` // ok, refused, unavailable, rejected, error
	Code    string        `json:"code,omitempty"`
	Reason  string        `json:"reason,omitempty"`
	Permit  *PermitBody   `json:"permit,omitempty"`
	Lineage []LineageBody `json:"lineages,omitempty"`
}

// PermitBody is a permit on the wire.
type PermitBody struct {
	DeploymentID  string `json:"deployment_id"`
	LineageID     string `json:"lineage_id"`
	IncarnationID string `json:"destination_incarnation_id"`
	GenerationID  string `json:"generation_id"`
}

// LineageBody is one lineage's status on the wire.
type LineageBody struct {
	LineageID   string      `json:"lineage_id"`
	State       string      `json:"state"`
	Permit      *PermitBody `json:"permit,omitempty"`
	Pending     string      `json:"pending_recovery,omitempty"`
	InFlight    int         `json:"in_flight"`
	LastOutcome string      `json:"last_outcome,omitempty"`
}

func permitBody(p Permit) *PermitBody {
	return &PermitBody{DeploymentID: p.Deployment.String(), LineageID: p.Lineage.String(),
		IncarnationID: p.Incarnation.String(), GenerationID: p.Generation.String()}
}

type lineageOnly struct {
	LineageID string `json:"lineage_id"`
}
type lineageKind struct {
	LineageID string `json:"lineage_id"`
	Kind      string `json:"kind"`
}
type lineageDrain struct {
	LineageID    string `json:"lineage_id"`
	DrainTimeout *int   `json:"drain_timeout_ms,omitempty"`
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.hasOp && strings.HasPrefix(r.URL.Path, LifecyclePrefix) {
		s.operatorRoute(w, r)
		return
	}
	if s.adm != nil && strings.HasPrefix(r.URL.Path, AdmissionsPath) {
		s.admissionRoute(w, r)
		return
	}
	s.worker.ServeHTTP(w, r)
}

func (s *Server) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return false
	}
	got := sha256.Sum256([]byte(strings.TrimPrefix(h, "Bearer ")))
	return subtle.ConstantTimeCompare(got[:], s.operator[:]) == 1
}

func decodeStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeLifecycle(w, http.StatusBadRequest, LifecycleResponse{Status: "rejected", Code: "bad_request", Reason: "the request body is not valid for this route"})
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeLifecycle(w, http.StatusBadRequest, LifecycleResponse{Status: "rejected", Code: "bad_request", Reason: "the request body is not valid for this route"})
		return false
	}
	return true
}

func (s *Server) operatorRoute(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if !s.authorized(r) {
		writeLifecycle(w, http.StatusUnauthorized, LifecycleResponse{Status: "rejected", Code: "unauthorized", Reason: "unauthorized"})
		return
	}
	switch r.URL.Path {
	case ActivatePath, RevokePath, PreparePath, RecoverPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeLifecycle(w, http.StatusMethodNotAllowed, LifecycleResponse{Status: "rejected", Code: "method_not_allowed", Reason: "method not allowed"})
			return
		}
	case StatusPath:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeLifecycle(w, http.StatusMethodNotAllowed, LifecycleResponse{Status: "rejected", Code: "method_not_allowed", Reason: "method not allowed"})
			return
		}
		s.status(w, r)
		return
	default:
		writeLifecycle(w, http.StatusNotFound, LifecycleResponse{Status: "rejected", Code: "not_found", Reason: "not found"})
		return
	}

	deadline := s.OperatorDeadline
	if deadline <= 0 {
		deadline = DefaultOperatorDeadline
	}
	end := start.Add(deadline)
	// The work outlives a disconnect: a half-finished recovery is resumable but not free.
	base := context.WithoutCancel(r.Context())
	lockBy := func(work time.Duration) (context.Context, context.CancelFunc) {
		return context.WithDeadline(base, end.Add(-work))
	}
	finishWork := s.c.markTimeout() + s.c.fenceTimeout()

	switch r.URL.Path {
	case ActivatePath:
		var req lineageOnly
		l, ok := s.lineage(w, r, &req, func() string { return req.LineageID })
		if !ok {
			return
		}
		ctx, cancel := lockBy(2 * s.c.markTimeout())
		defer cancel()
		p, err := s.c.Activate(ctx, l)
		if err != nil {
			writeError(w, err)
			return
		}
		writeLifecycle(w, http.StatusOK, LifecycleResponse{Status: "ok", Permit: permitBody(p)})
	case RevokePath:
		var req lineageDrain
		l, ok := s.lineage(w, r, &req, func() string { return req.LineageID })
		if !ok {
			return
		}
		drain := defaultDrainMS
		if req.DrainTimeout != nil {
			drain = *req.DrainTimeout
		}
		if drain < 0 || drain > maxDrainMS {
			writeLifecycle(w, http.StatusBadRequest, LifecycleResponse{Status: "rejected", Code: "bad_request", Reason: "drain_timeout_ms is outside 0..30000"})
			return
		}
		d := time.Duration(drain) * time.Millisecond
		// BeginRevoke's lock wait + the drain + CompleteRevoke's lock wait + its work stay inside the deadline.
		bctx, cancel := lockBy(d + finishWork)
		err := s.c.BeginRevoke(bctx, l)
		cancel()
		if err != nil {
			writeError(w, err)
			return
		}
		dctx, cancel := context.WithTimeout(base, d)
		defer cancel()
		cctx, cancel2 := lockBy(finishWork)
		defer cancel2()
		if err := s.c.FinishRevoke(dctx, cctx, l); err != nil {
			writeError(w, err)
			return
		}
		writeLifecycle(w, http.StatusOK, LifecycleResponse{Status: "ok"})
	case PreparePath, RecoverPath:
		var req lineageKind
		l, ok := s.lineage(w, r, &req, func() string { return req.LineageID })
		if !ok {
			return
		}
		ctx, cancel := lockBy(s.c.recoverTimeout())
		defer cancel()
		var err error
		if r.URL.Path == PreparePath {
			err = s.c.PrepareRecovery(ctx, l, req.Kind)
		} else {
			err = s.c.Recover(ctx, l, req.Kind)
		}
		if err != nil {
			writeError(w, err)
			return
		}
		writeLifecycle(w, http.StatusOK, LifecycleResponse{Status: "ok"})
	}
}

func (s *Server) lineage(w http.ResponseWriter, r *http.Request, into any, id func() string) (uuid.UUID, bool) {
	if !decodeStrict(w, r, into) {
		return uuid.Nil, false
	}
	l, err := uuid.Parse(id())
	if err != nil {
		writeLifecycle(w, http.StatusBadRequest, LifecycleResponse{Status: "rejected", Code: "bad_request", Reason: "lineage_id is not a UUID"})
		return uuid.Nil, false
	}
	return l, true
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	var ids []uuid.UUID
	if raw := r.URL.Query().Get("lineage_id"); raw != "" {
		l, err := uuid.Parse(raw)
		if err != nil {
			writeLifecycle(w, http.StatusBadRequest, LifecycleResponse{Status: "rejected", Code: "bad_request", Reason: "lineage_id is not a UUID"})
			return
		}
		ids = []uuid.UUID{l}
	} else {
		for _, t := range s.c.reg.Engines {
			ids = append(ids, t.Lineage)
		}
	}
	var out []LineageBody
	for _, l := range ids {
		st, err := s.c.Status(l)
		if err != nil {
			writeError(w, err)
			return
		}
		b := LineageBody{LineageID: l.String(), State: st.State, Pending: st.Pending, InFlight: st.InFlight, LastOutcome: st.LastOutcome}
		if st.Permit != nil {
			b.Permit = permitBody(*st.Permit)
		}
		out = append(out, b)
	}
	writeLifecycle(w, http.StatusOK, LifecycleResponse{Status: "ok", Lineage: out})
}

// errorTable maps a refusal to its status code and code name. The first match wins.
var errorTable = []struct {
	err    error
	status int
	code   string
}{
	{ErrGenerationOpen, http.StatusConflict, "generation_open"},
	{ErrLineageMarked, http.StatusConflict, "lineage_marked"},
	{ErrNotReconciled, http.StatusConflict, "not_reconciled"},
	{ErrNotPrepared, http.StatusConflict, "not_prepared"},
	{ErrRecoveryPending, http.StatusConflict, "recovery_pending"},
	{ErrNoGeneration, http.StatusConflict, "no_generation"},
	{ErrNotRevoking, http.StatusConflict, "not_revoking"},
	{ErrDrainPending, http.StatusConflict, "drain_pending"},
	{ErrBusy, http.StatusServiceUnavailable, "busy"},
	{ErrFenceUnavailable, http.StatusServiceUnavailable, "fence_unavailable"},
	{ErrEvidenceUnavailable, http.StatusServiceUnavailable, "evidence_unavailable"},
	{ErrHistoryUnrecoverable, http.StatusServiceUnavailable, "history_unrecoverable"},
	{ErrNotConfigured, http.StatusServiceUnavailable, "not_configured"},
	{ErrUnknownLineage, http.StatusUnprocessableEntity, "unknown_lineage"},
	{ErrUnknownAncestry, http.StatusUnprocessableEntity, "unknown_ancestry"},
	{ErrLostHistory, http.StatusUnprocessableEntity, "lost_history"},
	{ErrIDReused, http.StatusUnprocessableEntity, "id_reused"},
	{ErrInvalidKind, http.StatusUnprocessableEntity, "invalid_kind"},
}

func writeError(w http.ResponseWriter, err error) {
	var le *LedgerError
	if errors.As(err, &le) {
		writeLifecycle(w, http.StatusServiceUnavailable, LifecycleResponse{Status: "unavailable", Code: "ledger_unavailable", Reason: "the ledger could not record the event"})
		return
	}
	for _, e := range errorTable {
		if errors.Is(err, e.err) {
			st := "refused"
			if e.status == http.StatusServiceUnavailable {
				st = "unavailable"
			}
			writeLifecycle(w, e.status, LifecycleResponse{Status: st, Code: e.code, Reason: err.Error()})
			return
		}
	}
	writeLifecycle(w, http.StatusInternalServerError, LifecycleResponse{Status: "error", Code: "internal", Reason: "unexpected error"})
}

func writeLifecycle(w http.ResponseWriter, status int, body LifecycleResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
