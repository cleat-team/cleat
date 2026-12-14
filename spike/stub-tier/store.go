//go:build cgo && stubtier

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const defaultTenantID = "00000000-0000-0000-0000-000000000000"

// The eight documented lifecycle statuses (workflow-lifecycle.md "The statuses").
const (
	stReady  = "ready"
	stRun    = "running"
	stDone   = "done"
	stFailed = "failed"
)

type event struct {
	N          int      `json:"n"`
	Type       string   `json:"type"` // now sleep timer_fired await signal_delivered await_timed_out
	Ms         int64    `json:"ms,omitempty"`
	DurationMs int64    `json:"duration_ms,omitempty"`
	WakeAtMs   int64    `json:"wake_at_ms,omitempty"`
	Names      []string `json:"names,omitempty"`
	DeadlineMs int64    `json:"deadline_ms,omitempty"`
	Name       string   `json:"name,omitempty"`
	Payload    string   `json:"payload,omitempty"`
	SignalSeq  int      `json:"signal_seq,omitempty"`
}

type signalRec struct {
	Seq     int    `json:"signal_seq"`
	Name    string `json:"name"`
	Payload string `json:"payload"`
}

// waitState is what a suspended run is waiting for: a timer, or signals with a deadline.
type waitState struct {
	TimerAtMs  int64    `json:"timer_at_ms,omitempty"`
	Names      []string `json:"signal_names,omitempty"`
	DeadlineMs int64    `json:"deadline_ms,omitempty"`
}

type runState struct {
	ID, Tenant, Name, Entry, Input string
	Version                        int
	Status                         string
	Result, Error, ErrorCode       string
	CreatedAt                      string
	Events                         []event
	Inbox                          []signalRec
	Waiting                        *waitState
	WakeDue                        bool
	Query                          map[string]string
	Attempts                       int
}

type defRec struct {
	Tenant  string   `json:"tenant_id"`
	Name    string   `json:"name"`
	Version int      `json:"version"`
	SHA     string   `json:"wasm_sha256"`
	Entries []string `json:"entries"`
}

type idemEntry struct{ RunID, DefName, Digest string }

// Record payloads.
type (
	tenantData  struct{ ID, Name, OrgID string }
	orgData     struct{ ID, Name string }
	keyData     struct{ KeySHA256, TenantID string }
	startedData struct {
		ID, TenantID, Name, Input, Entry, IdemKey, IdemDigest, CreatedAt string
		Version                                                          int
	}
	eventData struct {
		RunID string `json:"run_id"`
		Event event  `json:"event"`
	}
	stateData struct {
		RunID     string            `json:"run_id"`
		Status    string            `json:"status"`
		Result    string            `json:"result,omitempty"`
		Error     string            `json:"error,omitempty"`
		ErrorCode string            `json:"error_code,omitempty"`
		Waiting   *waitState        `json:"waiting_on,omitempty"`
		Query     map[string]string `json:"query_state,omitempty"`
		SetQuery  bool              `json:"set_query,omitempty"`
	}
	signalData struct {
		RunID, TenantID, Name, Payload, IdemKey, IdemDigest string
		Seq                                                 int `json:"signal_seq"`
	}
)

type store struct {
	mu       sync.Mutex // process-local: guards every map below and the journal
	j        *journal
	dir      string
	tenants  map[string]tenantData
	orgs     map[string]orgData
	keys     map[string]string // sha256(key) -> tenant
	defs     map[string]defRec // tenant\x00name -> latest
	runs     map[string]*runState
	order    []string // run ids in creation order
	startIdm map[string]idemEntry
	sigIdm   map[string]idemEntry
	queue    []string
	queued   map[string]bool
	wake     chan struct{}
}

func newStore(dir string) (*store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "wasm"), 0o700); err != nil {
		return nil, err
	}
	s := &store{
		dir: dir, tenants: map[string]tenantData{}, orgs: map[string]orgData{}, keys: map[string]string{},
		defs: map[string]defRec{}, runs: map[string]*runState{}, startIdm: map[string]idemEntry{},
		sigIdm: map[string]idemEntry{}, queued: map[string]bool{}, wake: make(chan struct{}, 1),
	}
	j, err := openJournal(filepath.Join(dir, "journal.jsonl"), s.applyLocked)
	if err != nil {
		return nil, err
	}
	s.j = j
	return s, nil
}

func mkrec(kind string, v any) record {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // the payload types above always marshal
	}
	return record{Kind: kind, Data: b}
}

func (s *store) applyLocked(r record) error {
	dec := func(v any) error { return json.Unmarshal(r.Data, v) }
	switch r.Kind {
	case "tenant":
		var d tenantData
		if err := dec(&d); err != nil {
			return err
		}
		s.tenants[d.ID] = d
	case "org":
		var d orgData
		if err := dec(&d); err != nil {
			return err
		}
		s.orgs[d.ID] = d
	case "api_key":
		var d keyData
		if err := dec(&d); err != nil {
			return err
		}
		s.keys[d.KeySHA256] = d.TenantID
	case "definition":
		var d defRec
		if err := dec(&d); err != nil {
			return err
		}
		s.defs[d.Tenant+"\x00"+d.Name] = d
	case "run_started":
		var d startedData
		if err := dec(&d); err != nil {
			return err
		}
		s.runs[d.ID] = &runState{ID: d.ID, Tenant: d.TenantID, Name: d.Name, Entry: d.Entry, Input: d.Input,
			Version: d.Version, Status: stReady, WakeDue: true, CreatedAt: d.CreatedAt, Query: map[string]string{}}
		s.order = append(s.order, d.ID)
		if d.IdemKey != "" {
			s.startIdm[d.TenantID+"\x00"+d.IdemKey] = idemEntry{d.ID, d.Name, d.IdemDigest}
		}
	case "run_event":
		var d eventData
		if err := dec(&d); err != nil {
			return err
		}
		run := s.runs[d.RunID]
		if run == nil {
			return fmt.Errorf("run_event for unknown run %s", d.RunID)
		}
		if d.Event.N != len(run.Events) {
			run.Status, run.Error, run.ErrorCode = stFailed, fmt.Sprintf("event n=%d, want %d", d.Event.N, len(run.Events)), "journal_corrupt"
			return nil
		}
		run.Events = append(run.Events, d.Event)
		if d.Event.Type == "timer_fired" || d.Event.Type == "await_timed_out" {
			run.Waiting, run.WakeDue = nil, true
		}
	case "run_state":
		var d stateData
		if err := dec(&d); err != nil {
			return err
		}
		run := s.runs[d.RunID]
		if run == nil {
			return fmt.Errorf("run_state for unknown run %s", d.RunID)
		}
		run.Status, run.Result, run.Error, run.ErrorCode, run.Waiting = d.Status, d.Result, d.Error, d.ErrorCode, d.Waiting
		if d.Status == stRun {
			run.WakeDue = false
			run.Attempts++
		}
		if d.SetQuery {
			run.Query = d.Query
		}
	case "signal":
		var d signalData
		if err := dec(&d); err != nil {
			return err
		}
		run := s.runs[d.RunID]
		if run == nil {
			return fmt.Errorf("signal for unknown run %s", d.RunID)
		}
		run.Inbox = append(run.Inbox, signalRec{d.Seq, d.Name, d.Payload})
		if d.IdemKey != "" {
			s.sigIdm[d.TenantID+"\x00"+d.IdemKey] = idemEntry{d.RunID, "", d.IdemDigest}
		}
	default:
		return fmt.Errorf("unknown record kind %q", r.Kind)
	}
	return nil
}

// txn runs fn with the projection current and the journal held exclusively.
// fn decides from the projection and returns the records to append; nothing it
// decides is visible until they are durable.
func (s *store) txn(fn func() ([]record, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.txnLocked(fn)
}

func (s *store) txnLocked(fn func() ([]record, error)) error {
	if s.j.poisoned {
		return errJournalPoisoned
	}
	if err := s.j.lock(true); err != nil {
		return err
	}
	defer s.j.unlock()
	if err := s.j.catchUp(true); err != nil {
		return err
	}
	recs, err := fn()
	if err != nil || len(recs) == 0 {
		return err
	}
	if err := s.j.append(recs); err != nil {
		return err
	}
	for _, r := range recs {
		if err := s.applyLocked(r); err != nil {
			return err
		}
	}
	return nil
}

// refreshLocked catches up with lines other processes wrote (operator commands).
func (s *store) refreshLocked() {
	if err := s.j.lock(false); err != nil {
		return
	}
	defer s.j.unlock()
	_ = s.j.catchUp(false)
}

func hashKey(key string) string { h := sha256.Sum256([]byte(key)); return hex.EncodeToString(h[:]) }

func (s *store) tenantForKey(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.keys[hashKey(key)]; ok {
		return t, true
	}
	s.refreshLocked()
	t, ok := s.keys[hashKey(key)]
	return t, ok
}

// ---- operator commands (run as separate processes against the same directory) ----

func (s *store) seedDefaultTenant() error {
	return s.txn(func() ([]record, error) {
		if _, ok := s.tenants[defaultTenantID]; ok {
			return nil, nil
		}
		return []record{mkrec("tenant", tenantData{ID: defaultTenantID, Name: "default"})}, nil
	})
}

func (s *store) createOrg(name string) (string, error) {
	id := uuid.NewString()
	return id, s.txn(func() ([]record, error) { return []record{mkrec("org", orgData{id, name})}, nil })
}

func (s *store) createTenant(name, org string) (string, error) {
	id := uuid.NewString()
	return id, s.txn(func() ([]record, error) {
		if _, ok := s.orgs[org]; !ok {
			return nil, fmt.Errorf("unknown org %q", org)
		}
		return []record{mkrec("tenant", tenantData{id, name, org})}, nil
	})
}

func (s *store) mintKey(tenant string) (string, error) {
	var raw [32]byte
	if _, err := readRandom(raw[:]); err != nil {
		return "", err
	}
	key := hex.EncodeToString(raw[:])
	return key, s.txn(func() ([]record, error) {
		if _, ok := s.tenants[tenant]; !ok {
			return nil, fmt.Errorf("unknown tenant %q", tenant)
		}
		return []record{mkrec("api_key", keyData{hashKey(key), tenant})}, nil
	})
}

// ---- definitions ----

func (s *store) deploy(tenant, name string, version int, sha string, entries []string) (int, error) {
	var out int
	err := s.txn(func() ([]record, error) {
		out = version
		if out == 0 {
			out = s.defs[tenant+"\x00"+name].Version + 1
		}
		return []record{mkrec("definition", defRec{tenant, name, out, sha, entries})}, nil
	})
	return out, err
}

// ---- start ----

var (
	errDefNotFound = errors.New("definition_not_found")
	errIdemDef     = errors.New("idempotency_key_definition_mismatch")
	errIdemInput   = errors.New("idempotency_key_input_mismatch")
	errAmbiguous   = errors.New("stub: ambiguous entry point")
	errStateConfl  = errors.New("state_conflict")
	errRunNotFound = errors.New("not_found")
)

// canonicalDigest hashes decoded-then-re-encoded JSON, so key order and
// whitespace do not count as a changed input.
func canonicalDigest(parts ...any) (string, error) {
	h := sha256.New()
	for _, p := range parts {
		// The raw-or-JSON discriminator is a byte outside any JSON value, so
		// raw text p and the JSON object {"Raw":"p"} cannot share a digest.
		if rt, ok := p.(rawText); ok {
			h.Write([]byte{'R'})
			h.Write([]byte(rt.Raw))
		} else {
			b, err := json.Marshal(p)
			if err != nil {
				return "", fmt.Errorf("stub: cannot canonicalise input: %w", err)
			}
			h.Write([]byte{'J'})
			h.Write(b)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// canonicalNumber spells an exact rational, which always comes from a decimal
// literal and so has a denominator 2^a*5^b, as a valid JSON number.
func canonicalNumber(r *big.Rat) string {
	den := new(big.Int).Set(r.Denom())
	a, b := 0, 0
	two, five, zero := big.NewInt(2), big.NewInt(5), new(big.Int)
	m := new(big.Int)
	for {
		q, rem := new(big.Int).QuoRem(den, two, m)
		if rem.Cmp(zero) != 0 {
			break
		}
		den, a = q, a+1
	}
	for {
		q, rem := new(big.Int).QuoRem(den, five, m)
		if rem.Cmp(zero) != 0 {
			break
		}
		den, b = q, b+1
	}
	n := a
	if b > n {
		n = b
	}
	s := r.FloatString(n)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}
	return s
}

// rawText marks a payload that is not JSON, so the bytes p and the JSON text
// "p" do not share a digest.
type rawText struct{ Raw string }

// decodeJSON decodes one JSON value, keeping every number exact and giving
// equal numbers one spelling: 1, 1.0 and 1e0 are one input (the documented
// start comparison), while 9007199254740992 and 9007199254740993 stay two
// (the database tier's float64 round trip makes those collide; this stub
// does not reproduce that). Anything that is not exactly one JSON value
// comes back as rawText.
func decodeJSON(raw []byte) any {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if len(raw) == 0 || dec.Decode(&v) != nil {
		return rawText{string(raw)}
	}
	if _, err := dec.Token(); err != io.EOF {
		return rawText{string(raw)}
	}
	return normNumbers(v)
}

func normNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if r, ok := new(big.Rat).SetString(string(x)); ok {
			return json.Number(canonicalNumber(r))
		}
		return x
	case map[string]any:
		for k, e := range x {
			x[k] = normNumbers(e)
		}
	case []any:
		for i, e := range x {
			x[i] = normNumbers(e)
		}
	}
	return v
}

type startResult struct {
	ID, Status, CreatedAt string
	Replay                bool
}

func (s *store) startRun(tenant, name, entry string, input json.RawMessage, idemKey string) (startResult, error) {
	var res startResult
	id := uuid.NewString()
	err := s.txn(func() ([]record, error) {
		def, ok := s.defs[tenant+"\x00"+name]
		if !ok {
			return nil, errDefNotFound
		}
		chosen := entry
		if chosen == "" {
			if m, ok := decodeJSON(input).(map[string]any); ok {
				if e, ok := m["__entry_point"].(string); ok {
					chosen = e
				}
			}
		}
		if chosen == "" {
			switch len(def.Entries) {
			case 1:
				chosen = def.Entries[0]
			default:
				return nil, fmt.Errorf("%w: %v", errAmbiguous, def.Entries)
			}
		}
		digest, derr := canonicalDigest(decodeJSON(input), chosen)
		if derr != nil {
			return nil, derr
		}
		if idemKey != "" {
			if prev, ok := s.startIdm[tenant+"\x00"+idemKey]; ok {
				if prev.DefName != name {
					return nil, errIdemDef
				}
				if prev.Digest != digest {
					return nil, errIdemInput
				}
				r := s.runs[prev.RunID]
				res = startResult{ID: r.ID, Status: r.Status, CreatedAt: r.CreatedAt, Replay: true}
				return nil, nil
			}
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		res = startResult{ID: id, Status: stReady, CreatedAt: now}
		return []record{mkrec("run_started", startedData{ID: id, TenantID: tenant, Name: name, Input: string(input),
			Entry: chosen, IdemKey: idemKey, IdemDigest: digest, CreatedAt: now, Version: def.Version})}, nil
	})
	if err == nil && !res.Replay {
		s.mu.Lock()
		s.enqueueLocked(id)
		s.mu.Unlock()
	}
	return res, err
}

// ---- signal ----

func (s *store) signal(tenant, runID, name, payload, idemKey string) (replay bool, err error) {
	err = s.txn(func() ([]record, error) {
		run := s.runs[runID]
		if run == nil || run.Tenant != tenant {
			return nil, errRunNotFound
		}
		digest, derr := canonicalDigest(runID, name, decodeJSON([]byte(payload)))
		if derr != nil {
			return nil, derr
		}
		if idemKey != "" {
			if prev, ok := s.sigIdm[tenant+"\x00"+idemKey]; ok {
				if prev.Digest != digest {
					return nil, errIdemInput
				}
				replay = true
				return nil, nil
			}
		}
		if run.Status == stDone || run.Status == stFailed {
			return nil, errStateConflict
		}
		seq := len(run.Inbox) + 1
		return []record{mkrec("signal", signalData{RunID: runID, TenantID: tenant, Name: name, Payload: payload,
			IdemKey: idemKey, IdemDigest: digest, Seq: seq})}, nil
	})
	if err == nil && !replay {
		s.mu.Lock()
		// The signal and this check both run under mu, as does commit's re-check
		// of the live inbox: whichever happens second sees the other's write.
		if run := s.runs[runID]; run != nil && run.Status == stReady && run.Waiting != nil && matchesAny(run.Waiting.Names, undelivered(run)) {
			s.enqueueLocked(runID)
		}
		s.mu.Unlock()
	}
	return replay, err
}

var errStateConflict = errStateConfl

// undelivered lists inbox entries no signal_delivered event names.
func undelivered(r *runState) []signalRec {
	delivered := map[int]bool{}
	for _, e := range r.Events {
		if e.Type == "signal_delivered" {
			delivered[e.SignalSeq] = true
		}
	}
	var out []signalRec
	for _, sg := range r.Inbox {
		if !delivered[sg.Seq] {
			out = append(out, sg)
		}
	}
	return out
}

func matchesAny(names []string, sigs []signalRec) bool {
	for _, sg := range sigs {
		for _, n := range names {
			if sg.Name == n {
				return true
			}
		}
	}
	return false
}

// ---- queue ----

func (s *store) enqueueLocked(id string) {
	if !s.queued[id] {
		s.queued[id] = true
		s.queue = append(s.queue, id)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *store) pop() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return "", false
	}
	id := s.queue[0]
	s.queue = s.queue[1:]
	delete(s.queued, id)
	return id, true
}

// recoverQueue enqueues, at startup, every run that is owed an attempt.
func (s *store) recoverQueue() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.order {
		r := s.runs[id]
		switch {
		case r.Status == stRun:
			s.enqueueLocked(id)
		case r.Status == stReady && r.WakeDue:
			s.enqueueLocked(id)
		case r.Status == stReady && r.Waiting != nil && matchesAny(r.Waiting.Names, undelivered(r)):
			s.enqueueLocked(id)
		}
	}
}

// runsFor returns the tenant's runs, newest first.
func (s *store) runsFor(tenant string) []*runState {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*runState
	for i := len(s.order) - 1; i >= 0; i-- {
		if r := s.runs[s.order[i]]; r.Tenant == tenant {
			c := *r
			out = append(out, &c)
		}
	}
	return out
}

func (s *store) getRun(tenant, id string) (*runState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil || r.Tenant != tenant {
		return nil, false
	}
	c := *r
	c.Query = map[string]string{}
	for k, v := range r.Query {
		c.Query[k] = v
	}
	return &c, true
}

func readRandom(b []byte) (int, error) { return rand.Read(b) }
