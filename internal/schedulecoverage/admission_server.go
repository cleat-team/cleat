package schedulecoverage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Admission lease and cap. Both are chosen bounds, not measurements: see "Task 5 as built"
// in docs/design/schedule-coverage-guard.md for what would settle them.
const (
	// admissionLease is how long a handle lives without a successful Redeem. A crashed
	// worker, or a Release that never arrived, therefore costs at most one lease before the
	// controller's own admission is released and a revoke's Drain stops waiting for it.
	admissionLease = 30 * time.Second
	// maxAdmissionsPerLineage bounds one lineage's live handles, so one lineage's abandoned
	// handles cannot starve another's.
	maxAdmissionsPerLineage = 1024
)

type admissionToken struct {
	hash    [32]byte
	lineage uuid.UUID
}

type handleEntry struct {
	adm     Admission
	lineage uuid.UUID
	expires time.Time
}

// admissions is the worker-facing admit/redeem/release surface. The controller's own
// Admit/Redeem/Release are in-process; this is the wire in front of them, and the handle
// table that keeps the controller's sequential admission id inside the process.
type admissions struct {
	c      *Controller
	tokens []admissionToken

	now           func() time.Time // a test hook; time.Now otherwise
	lease         time.Duration
	maxPerLineage int

	mu       sync.Mutex // the handle table; never held across a Controller call
	handles  map[string]*handleEntry
	reserved map[uuid.UUID]int // live handles plus Admits in flight, per lineage
}

// EnableAdmissions serves the admission routes. tokens maps each lineage that may admit
// workers to ITS admission credential: a credential identifies exactly one lineage, so a
// token that is empty, equal to the worker or operator token, or shared by two lineages is
// refused. It starts one goroutine that releases expired handles until ctx ends. Without a
// call to it, no admission route is served at all.
func (s *Server) EnableAdmissions(ctx context.Context, tokens map[uuid.UUID]string) error {
	if s.adm != nil {
		return errors.New("admissions are already enabled")
	}
	a := &admissions{c: s.c, now: time.Now, lease: admissionLease, maxPerLineage: maxAdmissionsPerLineage,
		handles: map[string]*handleEntry{}, reserved: map[uuid.UUID]int{}}
	seen := map[[32]byte]bool{}
	for l, tok := range tokens {
		if _, ok := s.c.reg.Lineage(l); !ok {
			return errors.New("an admission token names a lineage that is not in the registry")
		}
		if tok == "" {
			return errors.New("an admission token is empty")
		}
		h := sha256.Sum256([]byte(tok))
		switch {
		case subtle.ConstantTimeCompare(h[:], s.workerHash[:]) == 1:
			return errors.New("an admission token equals the worker token: the shared worker credential must not open the admission routes")
		case s.hasOp && subtle.ConstantTimeCompare(h[:], s.operator[:]) == 1:
			return errors.New("an admission token equals the operator token")
		case seen[h]:
			return errors.New("two lineages share one admission token: a credential must identify exactly one lineage")
		}
		seen[h] = true
		a.tokens = append(a.tokens, admissionToken{hash: h, lineage: l})
	}
	if len(a.tokens) == 0 {
		return errors.New("no admission token was given")
	}
	s.adm = a
	go a.sweeper(ctx)
	return nil
}

func (a *admissions) sweeper(ctx context.Context) {
	t := time.NewTicker(a.lease / 2)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.sweep(uuid.Nil)
		}
	}
}

// sweep releases every expired handle of one lineage, or of all of them for uuid.Nil.
func (a *admissions) sweep(lineage uuid.UUID) {
	now := a.now()
	var expired []*handleEntry
	a.mu.Lock()
	for h, e := range a.handles {
		if (lineage == uuid.Nil || e.lineage == lineage) && !now.Before(e.expires) {
			expired = append(expired, e)
			delete(a.handles, h)
			a.reserved[e.lineage]--
		}
	}
	a.mu.Unlock()
	for _, e := range expired {
		a.c.Release(e.adm)
	}
}

// drop is the one way a handle leaves the table: it deletes the entry under the lock, then
// releases the controller's admission straight after, outside it. The order is
// delete-then-release so no later redeem or release can find the handle while its admission
// is being released; the admission is released on this same call, so it does not outlive the
// call that dropped its handle. Release is idempotent and wakes a draining revoke.
func (a *admissions) drop(handle string, e *handleEntry) {
	a.mu.Lock()
	if cur, ok := a.handles[handle]; ok && cur == e {
		delete(a.handles, handle)
		a.reserved[e.lineage]--
	}
	a.mu.Unlock()
	a.c.Release(e.adm)
}

func (a *admissions) caller(r *http.Request) (uuid.UUID, bool) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return uuid.Nil, false
	}
	got := sha256.Sum256([]byte(strings.TrimPrefix(h, "Bearer ")))
	var who uuid.UUID
	found := 0
	for _, t := range a.tokens { // every token is compared: no early exit
		if m := subtle.ConstantTimeCompare(got[:], t.hash[:]); m == 1 {
			who, found = t.lineage, 1
		}
	}
	return who, found == 1
}

func writeAdmission(w http.ResponseWriter, status int, body AdmissionResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func unauthorized(w http.ResponseWriter) {
	writeAdmission(w, http.StatusUnauthorized, AdmissionResponse{Status: "rejected", Code: "unauthorized", Reason: "unauthorized"})
}

// admissionRefusal maps a controller refusal on Admit or Redeem. ErrStaleGeneration is not
// in the operator routes' errorTable, which stays as it is.
func admissionRefusal(w http.ResponseWriter, err error) {
	table := []struct {
		err    error
		status int
		code   string
	}{
		{ErrStaleGeneration, http.StatusConflict, "stale_generation"},
		{ErrLineageMarked, http.StatusConflict, "lineage_marked"},
		{ErrNotReconciled, http.StatusConflict, "not_reconciled"},
		{ErrNotConfigured, http.StatusServiceUnavailable, "not_configured"},
	}
	for _, e := range table {
		if errors.Is(err, e.err) {
			st := "refused"
			if e.status == http.StatusServiceUnavailable {
				st = "unavailable"
			}
			writeAdmission(w, e.status, AdmissionResponse{Status: st, Code: e.code, Reason: err.Error()})
			return
		}
	}
	writeAdmission(w, http.StatusInternalServerError, AdmissionResponse{Status: "error", Code: "internal", Reason: "unexpected error"})
}

func staleHandle(w http.ResponseWriter) {
	admissionRefusal(w, ErrStaleGeneration)
}

func (s *Server) admissionRoute(w http.ResponseWriter, r *http.Request) {
	a := s.adm
	// Authentication comes first, on every path and method, before a body is read: an
	// unauthenticated request learns nothing about aliases, handles or routes.
	lineage, ok := a.caller(r)
	if !ok {
		unauthorized(w)
		return
	}
	switch r.URL.Path {
	case AdmissionsPath, RedeemPath, ReleasePath:
	default:
		writeAdmission(w, http.StatusNotFound, AdmissionResponse{Status: "rejected", Code: "not_found", Reason: "not found"})
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeAdmission(w, http.StatusMethodNotAllowed, AdmissionResponse{Status: "rejected", Code: "method_not_allowed", Reason: "method not allowed"})
		return
	}
	switch r.URL.Path {
	case AdmissionsPath:
		a.admit(w, r, lineage)
	case RedeemPath:
		a.redeem(w, r, lineage)
	case ReleasePath:
		a.release(w, r, lineage)
	}
}

func (a *admissions) admit(w http.ResponseWriter, r *http.Request, caller uuid.UUID) {
	var req AdmitRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	if len(req.Alias) > maxFieldLen {
		unauthorized(w)
		return
	}
	// An alias that is not the caller's lineage's (unknown, another lineage's) answers the
	// same 401 as a bad token, so the alias space is no registry oracle.
	t, err := a.c.reg.Engine(req.Alias)
	if err != nil || t.Lineage != caller {
		unauthorized(w)
		return
	}
	a.sweep(caller)
	a.mu.Lock()
	if a.reserved[caller] >= a.maxPerLineage {
		a.mu.Unlock()
		writeAdmission(w, http.StatusServiceUnavailable, AdmissionResponse{Status: "unavailable", Code: "busy", Reason: "too many admissions are held for this lineage"})
		return
	}
	a.reserved[caller]++
	a.mu.Unlock()
	adm, err := a.c.Admit(caller)
	if err != nil {
		a.mu.Lock()
		a.reserved[caller]--
		a.mu.Unlock()
		admissionRefusal(w, err)
		return
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		a.c.Release(adm)
		a.mu.Lock()
		a.reserved[caller]--
		a.mu.Unlock()
		writeAdmission(w, http.StatusInternalServerError, AdmissionResponse{Status: "error", Code: "internal", Reason: "unexpected error"})
		return
	}
	handle := hex.EncodeToString(raw[:])
	a.mu.Lock()
	a.handles[handle] = &handleEntry{adm: adm, lineage: caller, expires: a.now().Add(a.lease)}
	a.mu.Unlock()
	writeAdmission(w, http.StatusOK, AdmissionResponse{Status: "ok", AdmissionID: handle,
		Permit: permitBody(Permit{Deployment: adm.Deployment, Lineage: adm.Lineage, Incarnation: adm.Incarnation, Generation: adm.Generation})})
}

func (a *admissions) redeem(w http.ResponseWriter, r *http.Request, caller uuid.UUID) {
	var req AdmissionRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	a.mu.Lock()
	e, ok := a.handles[req.AdmissionID]
	var expired bool
	if ok {
		expired = !a.now().Before(e.expires)
	}
	a.mu.Unlock()
	switch {
	case !ok || e.lineage != caller:
		// Unknown, foreign and expired handles are indistinguishable to the caller.
		staleHandle(w)
		return
	case expired:
		a.drop(req.AdmissionID, e)
		staleHandle(w)
		return
	case req.Permit != *permitBody(Permit{Deployment: e.adm.Deployment, Lineage: e.adm.Lineage, Incarnation: e.adm.Incarnation, Generation: e.adm.Generation}):
		// A tuple that is not the handle's own refuses and keeps the entry: it proves
		// nothing about the handle's owner.
		staleHandle(w)
		return
	}
	if err := a.c.Redeem(e.adm); err != nil {
		if errors.Is(err, ErrStaleGeneration) || errors.Is(err, ErrLineageMarked) {
			// Terminal: ids are never reused and marks are permanent. The controller's
			// admission is released with the handle, so a revoke's Drain is not held by it.
			a.drop(req.AdmissionID, e)
		}
		admissionRefusal(w, err)
		return
	}
	a.mu.Lock()
	if cur, ok := a.handles[req.AdmissionID]; ok && cur == e {
		e.expires = a.now().Add(a.lease)
	}
	a.mu.Unlock()
	writeAdmission(w, http.StatusOK, AdmissionResponse{Status: "ok"})
}

func (a *admissions) release(w http.ResponseWriter, r *http.Request, caller uuid.UUID) {
	var req ReleaseRequest
	if !decodeStrict(w, r, &req) {
		return
	}
	a.mu.Lock()
	e, ok := a.handles[req.AdmissionID]
	a.mu.Unlock()
	// An unknown or foreign handle is a no-op: Release is idempotent, and it never ends
	// another lineage's admission.
	if ok && e.lineage == caller {
		a.drop(req.AdmissionID, e)
	}
	writeAdmission(w, http.StatusOK, AdmissionResponse{Status: "ok"})
}
