package backendkit

// Controls, setup, out-of-drain acts, rounds and the reaper of the S5 fake worker (index in
// drain_fake_test.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// fwMatch selects requests for a control. Zero fields match anything. Nth is the 1-based occurrence among
// the requests that otherwise match (0 and 1 are the first). Value is compared as text with the request
// body's BodyField (so 3, int64(3) and json.Number("3") all match a 3).
type fwMatch struct {
	Route     string
	Tenant    string
	Origin    fwOrigin
	Server    int
	BodyField string
	Value     any
	Nth       int
}

func (m fwMatch) String() string {
	s := fmt.Sprintf("{route=%q", m.Route)
	if m.Tenant != "" {
		s += " tenant=" + m.Tenant
	}
	if m.Origin != "" {
		s += " origin=" + string(m.Origin)
	}
	if m.Server != 0 {
		s += fmt.Sprintf(" server=%d", m.Server)
	}
	if m.BodyField != "" {
		s += fmt.Sprintf(" %s=%v", m.BodyField, m.Value)
	}
	if m.Nth > 1 {
		s += fmt.Sprintf(" nth=%d", m.Nth)
	}
	return s + "}"
}

func (m fwMatch) matchesEntry(e fwRequest) bool {
	if m.Route != "" && e.Route != m.Route {
		return false
	}
	if m.Tenant != "" && e.Tenant != m.Tenant {
		return false
	}
	if m.Origin != "" && e.Origin != m.Origin {
		return false
	}
	if m.Server != 0 && e.Server != m.Server {
		return false
	}
	if m.BodyField != "" {
		dec := json.NewDecoder(bytes.NewReader(e.Body))
		dec.UseNumber()
		var body map[string]any
		if dec.Decode(&body) != nil {
			return false
		}
		v, ok := body[m.BodyField]
		if !ok || fmt.Sprint(v) != fmt.Sprint(m.Value) {
			return false
		}
	}
	return true
}

// fwReply is a scripted answer. Body is a JSON object (map), a string or []byte of raw JSON, or nil.
// Apply runs the route first, then replaces its reply. Times is how many matches get it once Nth is
// reached (0 means one, -1 every one).
type fwReply struct {
	Status  int
	Header  http.Header
	Body    any
	Guarded bool
	Apply   bool
	Times   int
}

func (r fwReply) resp() *fwResp {
	out := &fwResp{status: r.Status, header: r.Header.Clone(), guarded: r.Guarded}
	switch b := r.Body.(type) {
	case nil:
		out.obj = map[string]any{}
	case string:
		out.raw, out.ctype = []byte(b), "application/json"
	case []byte:
		out.raw, out.ctype = b, "application/json"
	case map[string]any:
		out.obj = map[string]any{}
		for k, v := range b {
			out.obj[k] = v
		}
	default:
		out.val = b
	}
	return out
}

type fwControl struct {
	match fwMatch
	reply fwReply
	seen  int
	fired int
	times int
}

func (fw *fakeWorker) matchControlLocked(list []*fwControl, q *fwReq) *fwControl {
	for _, c := range list {
		if !c.match.matchesEntry(*q.entry) {
			continue
		}
		c.seen++
		if c.seen < max(c.match.Nth, 1) {
			continue
		}
		if c.times >= 0 && c.fired >= max(c.times, 1) {
			continue
		}
		c.fired++
		return c
	}
	return nil
}

// FailNth answers the Nth match with a canned reply and applies nothing (case (o1)'s 503 on the fourth
// disable). Set the nth in m.Nth.
func (fw *fakeWorker) FailNth(m fwMatch, status int, body any) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.fails = append(fw.fails, &fwControl{match: m, reply: fwReply{Status: status, Body: body}, times: 1})
}

// Script gives the matching request(s) a scripted answer.
func (fw *fakeWorker) Script(m fwMatch, r fwReply) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.scripts = append(fw.scripts, &fwControl{match: m, reply: r, times: r.Times})
}

// DropReply applies the first matching request and then closes the connection with nothing written.
func (fw *fakeWorker) DropReply(m fwMatch) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.drops = append(fw.drops, &fwControl{match: m, times: 1})
}

// ---- gates ----

type fwGate struct {
	match   fwMatch
	arrived chan struct{}
	release chan struct{}
	seen    int
	fired   bool
	once    sync.Once
}

// Release lets the parked request run its `apply`. It is safe to call twice and before arrival.
func (g *fwGate) Release() { g.once.Do(func() { close(g.release) }) }

// Gate holds the matching request between `arrive` and `apply` until g.Release().
func (fw *fakeWorker) Gate(m fwMatch) *fwGate {
	g := &fwGate{match: m, arrived: make(chan struct{}), release: make(chan struct{})}
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.gates = append(fw.gates, g)
	return g
}

// WaitArrived blocks the test goroutine until the gated request has finished `arrive`, and fails the test
// naming the gate when it never does.
func (fw *fakeWorker) WaitArrived(g *fwGate) {
	select {
	case <-g.arrived:
	case <-fw.waitCtx.Done():
		fw.fatalf("gate %s was never reached", g.match)
	}
}

func (fw *fakeWorker) matchGateLocked(q *fwReq) *fwGate {
	for _, g := range fw.gates {
		if g.fired || !g.match.matchesEntry(*q.entry) {
			continue
		}
		g.seen++
		if g.seen < max(g.match.Nth, 1) {
			continue
		}
		g.fired = true
		close(g.arrived)
		return g
	}
	return nil
}

type fwParkResult int

const (
	fwParkReleased fwParkResult = iota
	fwParkAbandoned
	fwParkBound
)

func (fw *fakeWorker) park(g *fwGate, r *http.Request) fwParkResult {
	select {
	case <-g.release:
		return fwParkReleased
	case <-r.Context().Done():
		return fwParkAbandoned
	case <-fw.waitCtx.Done():
		fw.errorf("gate %s was never released", g.match)
		return fwParkBound
	}
}

func (fw *fakeWorker) releaseAllGates() {
	fw.mu.Lock()
	gates := append([]*fwGate(nil), fw.gates...)
	fw.mu.Unlock()
	for _, g := range gates {
		g.Release()
	}
}

// ---- setup (acts as the helper's creator; not logged) ----

func fwUUID(prefix string, n int) string { return fmt.Sprintf("%s-%012d", prefix, n) }

// NewTenant creates a tenant for the helper's provision principal and returns its id.
func (fw *fakeWorker) NewTenant(name string) string { return fw.NewTenantFor(name, fwHelperPrincipal) }

// NewTenantFor creates a tenant created by principal.
func (fw *fakeWorker) NewTenantFor(name, principal string) string {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.tenantSeq++
	id := fwUUID("00000000-0000-4000-8000", fw.tenantSeq)
	fw.createTenantLocked(id, name, principal)
	return id
}

func (fw *fakeWorker) createTenantLocked(id, name, creator string) *fwTenant {
	t := &fwTenant{id: id, name: name, incarnation: int64(fw.incSeq), createdBy: creator}
	fw.incSeq++
	fw.fenceSeq++
	t.fence = int64(fw.fenceSeq)
	fw.tenants[id] = t
	return t
}

func (fw *fakeWorker) nextFenceLocked() int64 {
	fw.fenceSeq++
	return int64(fw.fenceSeq)
}

// InsertRun adds a run to tenant tid and returns its id.
func (fw *fakeWorker) InsertRun(tid string, spec fwRunSpec) string {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	t := fw.tenants[tid]
	if t == nil {
		fw.t.Fatalf("fake worker: InsertRun: no tenant %s", tid)
	}
	return fw.addRunLocked(t, spec).id
}

func (fw *fakeWorker) addRunLocked(t *fwTenant, spec fwRunSpec) *fwRun {
	fw.runSeq++
	r := &fwRun{id: fmt.Sprintf("run-%d", fw.runSeq), seq: fw.runSeq, tenant: t.id, incarnation: t.incarnation,
		status: spec.Status, defName: spec.DefName, internal: spec.Internal, owesDefers: spec.OwesDefers, settleAfter: spec.SettleAfter,
		assignedTo: spec.AssignedTo, heartbeatAt: spec.HeartbeatAt}
	if r.status == "" {
		r.status = "running"
	}
	if r.defName == "" {
		r.defName = "wf"
	}
	if r.assignedTo != "" && r.heartbeatAt.IsZero() {
		r.heartbeatAt = fw.Clock.Now()
	}
	if r.status == "terminating" {
		r.pendingTerminal, r.markedAt = "cancelled", fw.Clock.Now()
	}
	fw.runs[r.id] = r
	return r
}

// AddSchedule adds a schedule and returns its address: the name for a core schedule, the UUID id for a
// plugin one (the plugin routes parse a UUID).
func (fw *fakeWorker) AddSchedule(tid string, spec fwSchedSpec) string {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.tenants[tid] == nil {
		fw.t.Fatalf("fake worker: AddSchedule: no tenant %s", tid)
	}
	fw.schedSeq++
	s := &fwSchedule{id: fwUUID("00000000-0000-4000-9000", fw.schedSeq), name: spec.Name, tenant: tid, enabled: spec.Enabled,
		plugin: spec.Plugin, db: max(spec.DB, 1)}
	if s.name == "" {
		s.name = fmt.Sprintf("sched-%d", fw.schedSeq)
	}
	fw.scheds = append(fw.scheds, s)
	if s.plugin {
		return s.id
	}
	return s.name
}

// MintTenantKey mints a helper-origin tenant key at the tenant's current incarnation and, when ks is not
// nil, writes it into ks as the tenant's confirmed current key.
func (fw *fakeWorker) MintTenantKey(tid string, ks KeyStore) (keyID, secret string) {
	fw.mu.Lock()
	t := fw.tenants[tid]
	if t == nil {
		fw.mu.Unlock()
		fw.t.Fatalf("fake worker: MintTenantKey: no tenant %s", tid)
	}
	k := fw.newKeyLocked(fwKindTenant, "", tid, t.incarnation, fwOriginHelper)
	fw.mu.Unlock()
	if ks != nil {
		fw.storeKey(ks, tid, StoredKey{KeyID: k.id, Secret: k.secret, Confirmed: true})
	}
	return k.id, k.secret
}

func (fw *fakeWorker) storeKey(ks KeyStore, tid string, sk StoredKey) {
	ctx := context.Background()
	rec, err := ks.Load(ctx, tid)
	if err != nil {
		fw.t.Fatalf("fake worker: load key record: %v", err)
	}
	rec.Current = &sk
	if ok, err := ks.CompareAndSwap(ctx, tid, rec.Version, rec); err != nil || !ok {
		fw.t.Fatalf("fake worker: store key record: ok=%v err=%v", ok, err)
	}
}

// StartRunEveryRound makes every round of tenant tid start one run (case (k): a source nothing lists).
func (fw *fakeWorker) StartRunEveryRound(tid string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if t := fw.tenants[tid]; t != nil {
		t.runEveryRound = true
	}
}

// Round runs one round of tenant tid, as a drop-plan read does, without an HTTP request.
func (fw *fakeWorker) Round(tid string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if t := fw.tenants[tid]; t != nil {
		fw.roundLocked(t)
	}
}

// ---- rounds, settling, expiry and the reaper ----

// fwSettled is the engine's settled set (engine/status_vocabulary.go isSettledStatus), a deny-list on
// purpose: the drop plan and the drained routes count every status NOT in it (internal/tenantdrop/plan.go
// UnsettledPostgres), so `suspended` and any status this fake has never heard of count as unsettled.
func fwSettled(status string) bool {
	switch status {
	case "done", "failed", "dead_lettered", "terminated", "cancelled":
		return true
	}
	return false
}

func fwUnsettled(status string) bool { return !fwSettled(status) }

// fwClaimable is engine.claimableStatus: a run in one of these can still be dispatched, so a defer phase
// can replay it.
func fwClaimable(status string) bool {
	switch status {
	case "ready", "running", "suspended":
		return true
	}
	return false
}

func (fw *fakeWorker) sortedRunsLocked() []*fwRun {
	out := make([]*fwRun, 0, len(fw.runs))
	for _, r := range fw.runs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out
}

// roundLocked is one poll of a tenant. A suspended tenant has no round: its sources start nothing and its
// marked runs do not move (design 3684-3686).
func (fw *fakeWorker) roundLocked(t *fwTenant) {
	if t.suspended {
		return
	}
	if t.runEveryRound {
		fw.addRunLocked(t, fwRunSpec{Status: "ready"})
	}
	for _, s := range fw.scheds {
		if s.tenant == t.id && s.enabled {
			fw.addRunLocked(t, fwRunSpec{Status: "ready"})
		}
	}
	for _, r := range fw.sortedRunsLocked() {
		if r.tenant != t.id || !fwUnsettled(r.status) || r.pendingTerminal == "" {
			continue
		}
		r.pollsSinceMark++
		limit := r.settleAfter
		if limit == 0 {
			limit = fw.o.SettleAfterPolls
		}
		if limit != fwNever && r.pollsSinceMark >= limit {
			fw.settleLocked(r)
		}
	}
}

// settleLocked finishes a marked run: the defers it owed have run, its terminal status is applied and the
// marker is cleared.
func (fw *fakeWorker) settleLocked(r *fwRun) {
	if r.owesDefers {
		r.defersRan = true
	}
	if fwSettled(r.pendingTerminal) {
		r.status = r.pendingTerminal
	} else {
		r.status = "cancelled"
	}
	r.pendingTerminal, r.assignedTo = "", ""
}

const fwDeferPhaseTimeout = 5 * time.Minute

// onTick runs on every fake-clock tick: the 5-minute expiry of a live tenant's marked run, and the reaper.
func (fw *fakeWorker) onTick(now time.Time) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	for _, r := range fw.sortedRunsLocked() {
		t := fw.tenants[r.tenant]
		if t == nil || t.suspended || !fwUnsettled(r.status) || r.pendingTerminal == "" || r.settleAfter == fwNever {
			continue
		}
		if !r.markedAt.Add(fwDeferPhaseTimeout).After(now) {
			fw.settleLocked(r)
		}
	}
	if now.Sub(fw.lastReap) < fw.o.ReapEvery {
		return
	}
	fw.lastReap = now
	for _, r := range fw.sortedRunsLocked() {
		if r.assignedTo == "" || !fwUnsettled(r.status) || now.Sub(r.heartbeatAt) <= fw.o.ReclaimWindow {
			continue
		}
		t := fw.tenants[r.tenant]
		if t == nil {
			continue
		}
		eligible := !fw.o.NoEligibleWorker || fw.eligibleWorker
		if t.suspended {
			// The lease of a suspended tenant's run is reclaimed only by a worker that serves that tenant
			// (case (n), design 3726-3733).
			eligible = t.ownTenantWorker
		}
		if eligible {
			r.assignedTo = ""
			if r.status == "running" {
				r.status = "ready"
			}
		}
	}
}

// ---- out-of-drain acts (operator origin) ----

const fwOperatorReason = "an operator acts outside the drain"

func (fw *fakeWorker) opDo(method, path string, hdr http.Header, body any) (int, []byte) {
	st, _, b := fw.Do(fw.opAdmin.secret, method, path, hdr, body)
	return st, b
}

func fwTenantPath(tid, tail string) string { return "/api/admin/tenants/" + tid + tail }

// OpSuspend is the plain /suspend.
func (fw *fakeWorker) OpSuspend(tid string) (int, []byte) {
	return fw.opDo(http.MethodPost, fwTenantPath(tid, "/suspend"), nil, nil)
}

// OpResumeDrained is resume-drained with incarnation inc; the raw status and body are returned (child 6
// adapts them to ResumeReport).
func (fw *fakeWorker) OpResumeDrained(tid string, inc int64) (int, []byte) {
	return fw.opDo(http.MethodPost, fwTenantPath(tid, "/resume-drained"), nil, map[string]any{"incarnation": inc})
}

// OpSuspendAndDrop follows the real routes: suspend, then drop. An unsettled run, an internal one too, is
// a 409 unsettled_runs and the tenant stays suspended; settle it with OpForceFail first.
func (fw *fakeWorker) OpSuspendAndDrop(tid string) (int, []byte) {
	if st, b := fw.OpSuspend(tid); st != http.StatusOK {
		return st, b
	}
	return fw.opDo(http.MethodDelete, fwTenantPath(tid, ""), http.Header{"X-Confirm": {tid}, "X-Audit-Loss": {"accepted"}}, nil)
}

// OpDeleteTombstone deletes the tenant's tombstone, which lets the id be created again.
func (fw *fakeWorker) OpDeleteTombstone(tid string) (int, []byte) {
	return fw.opDo(http.MethodDelete, fwTenantPath(tid, "/tombstone"), http.Header{"X-Confirm": {tid}}, nil)
}

// OpRecoveryKey is recovery-key naming inc (0 names none). A minted key is written into ks as the
// tenant's provisional recovery key.
func (fw *fakeWorker) OpRecoveryKey(tid string, inc int64, ks KeyStore) (int, []byte) {
	body := map[string]any{"reason": fwOperatorReason}
	if inc > 0 {
		body["incarnation"] = inc
	}
	st, b := fw.opDo(http.MethodPost, fwTenantPath(tid, "/recovery-key"), http.Header{"X-Confirm": {tid}}, body)
	if st == http.StatusCreated && ks != nil {
		var reply struct {
			KeyID  string `json:"key_id"`
			Secret string `json:"secret"`
		}
		if err := json.Unmarshal(b, &reply); err != nil {
			fw.t.Fatalf("fake worker: decode recovery-key reply: %v", err)
		}
		fw.storeKey(ks, tid, StoredKey{KeyID: reply.KeyID, Secret: reply.Secret, Recovery: true})
	}
	return st, b
}

func (fw *fakeWorker) runLocked(id string) *fwRun {
	r := fw.runs[id]
	if r == nil {
		fw.t.Fatalf("fake worker: no run %s", id)
	}
	return r
}

// OpForceFail fails a run: lease and marker cleared.
func (fw *fakeWorker) OpForceFail(id string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	r := fw.runLocked(id)
	r.status, r.assignedTo, r.pendingTerminal = "failed", "", ""
}

// OpEnterDeferPhase marks a run as owing its defer phase: status terminating, the owed-phase marker set.
func (fw *fakeWorker) OpEnterDeferPhase(id string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	r := fw.runLocked(id)
	r.owesDefers = true
	r.status, r.pendingTerminal, r.markedAt, r.pollsSinceMark, r.assignedTo = "terminating", "cancelled", fw.Clock.Now(), 0, ""
}

// OpClaimDeferSegment is a worker claiming a run's defer segment: the status reads `running` and only the
// marker says it is a defer segment (engine/store_types.go, "Status cannot carry it").
func (fw *fakeWorker) OpClaimDeferSegment(id string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	r := fw.runLocked(id)
	r.owesDefers = true
	r.status, r.pendingTerminal, r.markedAt, r.pollsSinceMark = "running", "cancelled", fw.Clock.Now(), 0
	r.assignedTo, r.heartbeatAt = "w-defer", fw.Clock.Now()
}

// OpRecreate gives a dropped id (tombstone deleted) a new tenant, created by the creator of the old one,
// and returns its incarnation (I2).
func (fw *fakeWorker) OpRecreate(tid string) int64 {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.tenants[tid] != nil || fw.tombs[tid] != nil {
		fw.t.Fatalf("fake worker: OpRecreate %s: the id is still held (tenant or tombstone)", tid)
	}
	old := fw.former[tid]
	if old == nil {
		fw.t.Fatalf("fake worker: OpRecreate %s: the id was never a tenant", tid)
	}
	return fw.createTenantLocked(tid, old.name, old.createdBy).incarnation
}

// OpStartOwnTenantWorker starts a worker that serves tenant tid even while it is suspended.
func (fw *fakeWorker) OpStartOwnTenantWorker(tid string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if t := fw.tenants[tid]; t != nil {
		t.ownTenantWorker = true
	}
}

// OpStartEligibleWorker starts a worker that reaps live tenants' stale leases when
// fwOptions.NoEligibleWorker was set.
func (fw *fakeWorker) OpStartEligibleWorker() {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	fw.eligibleWorker = true
}

// fwParseUUID is uuid.Parse for the forms it documents, returning the canonical lower-case text: 36
// characters with dashes, the same in braces or after `urn:uuid:`, or 32 hex digits. Any hex case. (The
// real parser also admits a stray byte at the brace positions, which is not modelled.)
func fwParseUUID(s string) (string, bool) {
	switch {
	case len(s) == 38 && s[0] == '{' && s[37] == '}':
		s = s[1:37]
	case len(s) == 45 && strings.EqualFold(s[:9], "urn:uuid:"):
		s = s[9:]
	case len(s) == 32:
		s = s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
	}
	if len(s) != 36 {
		return "", false
	}
	for i, c := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", false
			}
		case !strings.ContainsRune("0123456789abcdefABCDEF", c):
			return "", false
		}
	}
	return strings.ToLower(s), true
}

func fwIsUUID(s string) bool { _, ok := fwParseUUID(s); return ok }
