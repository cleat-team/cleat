package backendkit

// THE S5 FAKE WORKER (cleat#3552, child cleat-3552-s5-2-drain-fake-worker).
//
// A test-only, in-process model of the worker's store and of the routes the guarded drain touches, served
// by two httptest servers (W1 and W2, one store). Every S5 case runs against it, so it is the correctness
// surface of all of them: a route it mis-models makes every case pass vacuously. Each behaviour listed
// here has a self-test with a known-positive in drain_fake_self_test.go, and an entry with no such test
// would be a defect. Raw net/http only; no drain symbol is used except that fakeClock has drainClock's
// method set (Now() time.Time, Sleep(ctx, d) error).
//
// FILES
//   drain_fake_test.go               this index, the model, the request pipeline, accessors
//   drain_fake_clock_test.go         fakeClock, fakeDBClock
//   drain_fake_routes_admin_test.go  the /api/admin/tenants/... routes
//   drain_fake_routes_tenant_test.go cancel, cancel-guarded, run listing, keys, both schedule families
//   drain_fake_controls_test.go      gates, DropReply, FailNth, Script, the fw.Op* acts, rounds, reaper
//   drain_fake_self_test.go          the self-tests (TestFake...)
//
// CONSTRUCTION
//   fw := newFakeWorker(t, fwOptions{...})   fw.URL() is W1, fw.URL2() is W2, fw.HTTPClient() has no
//   keep-alives. fw.Clock is the fakeClock; fw.DB is the fake DATABASE clock (drop-plan `now`, every
//   not_after). fw.Set(func(*fwOptions)) changes a mode while the test runs.
//
// NO KEEP-ALIVES, NO REPLAY. W1 and W2 turn keep-alives off, so no connection is reused and net/http
// never replays an idempotent request (its retry needs a reused connection: net/http/transport.go
// shouldRetryRequest, READ). A DropReply is therefore always seen by the client, and one helper read is
// one round.
//
// ORIGIN. Origin is the credential, fixed by who HOLDS the key. fw.opAdmin (used only by fw.Op*) is
// fwOriginOperator; every other key, including every key the fake mints and writes into a caller's
// KeyStore or returns to the code under test (create, POST /api/keys, fw.MintTenantKey, recovery-key), is
// fwOriginHelper. fw.UnguardedWrites(origin) counts the arrivals of the unguarded writes: /cancel, core
// enable/disable, plugin PUT/DELETE/trigger, admin suspend/resume, DELETE tenant, drop-checked. Every case
// asserts fw.UnguardedWrites(fwOriginHelper) == 0. drop-checked is a stricter addition to the plan's
// list, counted the same way.
//
// ROUTES AND THEIR ROUTE NAMES (fwMatch.Route, fw.Count): create-tenant, delete-tenant, drop-plan,
// suspend, resume, drop-checked, suspend-drained, drop-drained, resume-drained, recovery-key,
// delete-tombstone, list-workflows, cancel, cancel-guarded, keys-list, keys-mint, core-schedules,
// core-enable, core-disable, core-set-enabled-guarded, plugin-schedules, plugin-update, plugin-delete,
// plugin-trigger, plugin-set-enabled-guarded, unmatched.
//
// MODES (fwOptions, all settable with fw.Set)
//   OldWorker / Mixed / MixedStartNew   cancel-guarded answers the unguarded 404 {"error":"not found"},
//                                       no `guarded`, changes nothing; Mixed alternates old, new, old...
//                                       (MixedStartNew starts new)
//   OldWorkerSchedules                  both set-enabled-guarded routes answer that same 404
//   LockUnavailable, PluginLockUnavailable
//                                       501 incarnation_lock_unavailable from cancel-guarded and the core
//                                       set-enabled-guarded / from the plugin one
//   NoTenantTable                       cancel-guarded and the CORE set-enabled-guarded answer the other 501,
//                                       the one with no `detail` (a dialect with no tenant row to lock). The
//                                       plugin route's own version of it is not modelled.
//   NoProvisioner                       drop-plan and the three drained routes answer 501 (a MySQL or sharded
//                                       worker has no provisioner): the drained ones with `guarded`, with
//                                       provisionActor's text, the reply a worker WITHOUT a provisioner
//                                       writes (the text of a provisioner that merely lacks the drained
//                                       methods differs; helpers read the status and `guarded`, not the text)
//   PreS5d                              no fence in drop-plan; a fenced drained send is a strict-decode 400;
//                                       an unfenced one executes with no fence check
//   Gate403                             the old allow-list: the drained POSTs answer the scope gate's 403 to
//                                       a PROVISION-scoped key; an admin key passes the gate and meets the
//                                       tenant tail's unguarded 404 (so a (f2) leg needs a provision key)
//   OlderResume, OlderResumeExecutesPlain
//                                       resume-drained answers the unguarded 404 and writes nothing; the
//                                       known-positive switch makes it perform a plain resume by id,
//                                       counted unguarded under the REQUESTING key's origin
//   FenceCompareOff                     removes the fence compare ((o6g)(1b)'s mutation)
//   LegacyDropPlan, NoInternalCount, DropPlan403   the drop-plan shapes
//   KeysLegacyNoHeader                  a key resolver that reports NO incarnation (an older resolver, or no
//                                       auth): GET /api/keys, cancel-guarded and both set-enabled-guarded send
//                                       no X-Cleat-Tenant-Incarnation, and the two guarded routes answer 403
//                                       incarnation_unauthenticated (guardIncarnation)
//   PluginAbsent, PluginHTML200, Plugin500   GET /schedules: JSON 404 / an HTML 200 / a 500
//   Script.CoreGuarded(n), Script.PluginGuarded(n)   X-Cleat-Schedules-Guarded on the n-th listing; the
//                                       fake NEVER decides it (design 3939-3941)
//   NoEligibleWorker                    live tenants' stale leases are not reaped until
//                                       fw.OpStartEligibleWorker()
//   SettleAfterPolls (default 2), ReapEvery (30s), ReclaimWindow (2m), PageCap (100)
//
// CONTROLS (drain_fake_controls_test.go; each takes an fwMatch{Route, Tenant, Origin, Server, BodyField,
// Value, Nth}; Nth 0 or 1 is the first match)
//
//   A GATE FIRES ONLY ON A REQUEST THAT REACHES `apply`. A request refused on arrival never reaches it, so
//   a gate on one is never released and fw.WaitArrived reports "never reached": an old-worker 404, a 400,
//   the early 409 incarnation_moved, the scope gate's 403 and a 501 mode all answer before any gate is
//   consulted. Gate a request that is going to be applied (or refused under the lock: suspended, settled,
//   dropped and recreated), and use fw.FailNth or fw.Script to shape the others.
//
//   fw.Gate(m) *fwGate           a match finishes `arrive`, is logged, signals g.arrived, parks until
//                                g.Release() or the bound below, then runs `apply` (it reads the store at
//                                RELEASE, not at arrival). fw.WaitArrived(g) fails the test if nothing
//                                arrives. The bound is fw.waitCtx: t.Deadline() less 30s, or 10 minutes
//                                from now when t.Deadline reports no deadline (-timeout 0). A gate never
//                                released reports through fw.errorf and answers 503, no `guarded`.
//   fw.DropReply(m)              apply, then hijack and close with nothing written; the first match only
//   fw.FailNth(m, status, body)  a canned reply, nothing applied (case (o1)'s 503)
//   fw.Script(m, fwReply)        a per-request answer, applied first when Apply is set
//
// OUT-OF-DRAIN ACTS, operator origin, each returning (status, body) where it is a route:
//   fw.OpSuspend(t), fw.OpResumeDrained(t, inc), fw.OpSuspendAndDrop(t) (the real routes: suspend, then
//   drop; an unsettled run, internal too, is a 409 unsettled_runs and the tenant stays suspended),
//   fw.OpDeleteTombstone(t), fw.OpRecoveryKey(t, inc, ks), and in-process fw.OpForceFail(run),
//   fw.OpEnterDeferPhase(run) (status terminating, marker set), fw.OpClaimDeferSegment(run) (status
//   running, marker set, leased: a defer segment a worker has claimed), fw.OpRecreate(t) (the id at I2),
//   fw.OpStartOwnTenantWorker(t), fw.OpStartEligibleWorker().
//
// SETUP (acts as the helper's creator, not logged): fw.NewTenant(name) id, fw.NewTenantFor(name, principal)
// id (a tenant another principal created), fw.InsertRun(t, fwRunSpec) id,
// fw.AddSchedule(t, fwSchedSpec) id, fw.MintTenantKey(t, ks), fw.MintProvisionKey(principal),
// fw.HelperAdminKey(), fw.HelperProvisionKey(), fw.StartRunEveryRound(t), fw.Round(t).
//
// ACCESSORS: fw.Log(), fw.Arrivals(m), fw.Count(route, origin), fw.UnguardedWrites(origin), fw.Run(id),
// fw.Runs(t), fw.Tenant(id), fw.Schedules(), fw.Tombstone(id), fw.Do(key, method, path, hdr, body) (W1),
// fw.Do2(key, method, path, hdr, body) (the same on W2), and fw.NewTenantFor(...) (setup, below).
//
// WHAT THE STORE MODELS
//   Tenants: incarnation from one sequence seeded at 1 (migration 032); fence from ONE global sequence,
//   moved by every resume and never by a suspend; a drop writes a tombstone and removes the tenant's runs,
//   schedules and keys; create of a tombstoned id is 409 reason=tenant_id_dropped; the admin deleting the
//   tombstone and the creator recreating the id gives I2.
//   Runs: status, the owed-phase marker (pendingTerminal, which is what cancel-guarded keys on, as
//   engine/db.go pgRefuseIfDeferPhase does), terminating, lease, internal. The status vocabulary is the
//   engine's: ready, running, suspended, terminating (unsettled) and done, failed, dead_lettered,
//   terminated, cancelled (settled); `pending` is a promise's status and no run has it. A run that
//   something starts (a source, a plugin trigger) is `ready`. UNSETTLED is a deny-list, as the drop plan's
//   SQL is: every status not among the five settled counts, whatever it is called.
//   A CANCEL has two forms and the fake keeps them apart. Cooperative (no `preemptive`, the default of
//   /cancel and cancel-guarded): only a cancellation flag is set (fw.Run's CancelRequested); status and
//   marker stay, nothing settles, because no guest here ever reads the flag. Pre-emptive (`preemptive:
//   true`): a run in a claimable status that owes defers (fwRunSpec.OwesDefers) is marked and goes
//   `terminating`; any other run is cancelled in one write, no marker. A helper that omits `preemptive`
//   therefore leaves its runs running and a drain stalls, as it would on a real worker. The unguarded
//   /cancel on a `terminating` run clears the marker (cutting its defers short) only in the pre-emptive form. An internal run is hidden from
//   the listing, 404 to cancel-guarded, and counted in drop-plan's unsettled_runs AND unsettled_internal_runs
//   and in the drained routes' unsettled count. A ROUND is one drop-plan read of a tenant; a LIVE tenant's
//   marked run settles when the round count since its mark reaches its settle count (so at the poll that
//   reaches it the counts already show it settled), or when 5 minutes of fake time passed since its mark,
//   except fwNever. A SUSPENDED tenant's marked runs never settle (design 3684-3686).
//   Sources add one run per round to a tenant that is neither suspended nor dropped.
//
// WHERE THE FAKE FOLLOWS THE CODE AND NOT THE DESIGN PROSE (all READ at e229a0c24; the Deviations)
//   - drop-drained with no disposition header: 400 reason=audit_disposition_required
//     (api_admin_drop.go readAuditDisposition); both headers, or one twice: a plain 400, no reason.
//   - create of a tombstoned id: 409 {"error", "reason":"tenant_id_dropped"} (writeProvisionError).
//   - recovery-key names incarnation_moved in `detail` and its other refusals in `reason`.
//   - the three drained routes send NO X-Cleat-Tenant-Incarnation, though design 835/3126 says every
//     guarded route echoes it: only GET /api/keys, cancel-guarded and both set-enabled-guarded routes call
//     the setter (git grep -n setTenantIncarnationHeader, MEASURED 2026-12-28).
//   - the drained routes' 409s carry `detail` (writeDrainedRefusal); drop-checked's carry `reason`.
//
// NOT MODELLED, declared so a case does not rely on it
//   - drop-drained's audit comparison: a well-formed X-Audit-Expect (unpadded base64url of a JSON object)
//     is decoded and then ACCEPTED, so audit_moved and audit_unchained never come from the fake itself
//     (fw.Script produces them). A malformed X-Audit-Expect is 400 "invalid X-Audit-Expect header".
//   - a cooperative guest: nothing ever reads a run's cancellation flag, so a cooperative cancel never
//     settles anything; a case that needs the guest to settle must cancel pre-emptively.
//   - recovery-key's other 501 ("recovery keys are not available on this worker": a provisioner that
//     lacks the minter), and the plugin set-enabled-guarded route's no-tenant-table 501.
//   - on a pre-S5d worker, a drop-drained REPEAT: the fake answers `already_dropped` with no fence compare,
//     as a worker whose code has none would (UNMEASURED: no pre-S5d code is in the tree to read). The
//     merged server answers a repeat that sends no fence `fence_required`.
//   - uuid.Parse's stray byte at the brace positions of a braced id.
//   - the handler's own 403 on resume-drained for a non-admin key (the gate answers first, so it is never
//     reached), quotas, confirm, the 413 body bounds, org handling beyond "give exactly one", and the
//     tenant routes' own 401 body (an unknown or dropped key's 401 is a plain JSON error).
//   - a tenant key on /api/admin/* answers the handler's 403 text; an operator key on a non-admin route
//     answers the confinement 403 (auth/operator_middleware.go).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fwOrigin string

const (
	fwOriginHelper   fwOrigin = "helper"
	fwOriginOperator fwOrigin = "operator"
)

// fwNever is a settle count that never settles.
const fwNever = -1

type fwKeyKind int

const (
	fwKindAdmin fwKeyKind = iota + 1
	fwKindProvision
	fwKindTenant
)

type fwKey struct {
	id, secret  string
	kind        fwKeyKind
	principal   string
	tenant      string
	incarnation int64
	origin      fwOrigin
	revoked     bool
}

type fwTenant struct {
	id, name        string
	incarnation     int64
	suspended       bool
	fence           int64
	createdBy       string
	runEveryRound   bool
	ownTenantWorker bool
}

type fwTombstone struct {
	id, name    string
	incarnation int64
	fence       *int64 // nil: written before S5d (PreS5d mode)
	createdBy   string
	droppedBy   string
	droppedAt   time.Time
}

type fwRun struct {
	id              string
	seq             int
	tenant          string
	incarnation     int64
	status          string
	internal        bool
	defName         string
	owesDefers      bool
	defersRan       bool
	cancelRequested bool // a cooperative cancel: the lease's flag, nothing else moves (engine/store_signals.go)
	pendingTerminal string
	markedAt        time.Time
	assignedTo      string
	heartbeatAt     time.Time
	pollsSinceMark  int
	settleAfter     int
}

type fwSchedule struct {
	id, name string
	tenant   string
	enabled  bool
	plugin   bool
	db       int // 1 = D1, 2 = D2
}

// fwRunSpec describes a run InsertRun adds. Status defaults to "running".
type fwRunSpec struct {
	Status      string
	DefName     string // default "wf"
	Internal    bool
	OwesDefers  bool
	SettleAfter int // 0: opts.SettleAfterPolls; fwNever: never
	AssignedTo  string
	HeartbeatAt time.Time
}

// fwSchedSpec describes a schedule AddSchedule adds. DB 0 means D1.
type fwSchedSpec struct {
	Name    string
	Plugin  bool
	DB      int
	Enabled bool
}

// Snapshots handed to tests.
type fwRunSnap struct {
	ID, Tenant, Status, PendingTerminal, AssignedTo  string
	Incarnation                                      int64
	Internal, OwesDefers, DefersRan, CancelRequested bool
	PollsSinceMark                                   int
	MarkedAt                                         time.Time
}

type fwTenantSnap struct {
	ID, Name, CreatedBy           string
	Incarnation, Fence            int64
	Suspended, Exists, Tombstoned bool
}

type fwSchedSnap struct {
	ID, Name, Tenant string
	Enabled, Plugin  bool
	DB               int
}

type fwScript struct {
	CoreGuarded   func(n int) bool
	PluginGuarded func(n int) bool
}

type fwOptions struct {
	SettleAfterPolls int
	ReapEvery        time.Duration
	ReclaimWindow    time.Duration
	PageCap          int
	NoEligibleWorker bool

	OldWorker, Mixed, MixedStartNew bool
	OldWorkerSchedules              bool
	LockUnavailable                 bool
	NoTenantTable                   bool
	PluginLockUnavailable           bool
	NoProvisioner                   bool
	PreS5d                          bool
	Gate403                         bool
	OlderResume                     bool
	OlderResumeExecutesPlain        bool
	FenceCompareOff                 bool
	LegacyDropPlan                  bool
	NoInternalCount                 bool
	DropPlan403                     bool
	KeysLegacyNoHeader              bool
	PluginAbsent                    bool
	PluginHTML200                   bool
	Plugin500                       bool
	Script                          fwScript

	// Test injection (the self-tests of the gate bound): recorders and a wait context.
	errorf  func(format string, args ...any)
	fatalf  func(format string, args ...any)
	waitCtx context.Context
}

// fwRequest is one logged arrival.
type fwRequest struct {
	Seq            int
	Server         int
	Method, Path   string
	Route          string
	Origin         fwOrigin
	Tenant         string
	KeyIncarnation int64
	Header         http.Header
	Body           []byte
	Status         int
	Guarded        bool
}

type fakeWorker struct {
	t     *testing.T
	Clock *fakeClock
	DB    *fakeDBClock

	mu   sync.Mutex
	o    fwOptions
	srv1 *httptest.Server
	srv2 *httptest.Server
	hc   *http.Client

	tenants map[string]*fwTenant
	tombs   map[string]*fwTombstone
	former  map[string]*fwTenant // the last tenant that held an id, for OpRecreate
	runs    map[string]*fwRun
	keys    map[string]*fwKey
	scheds  []*fwSchedule

	incSeq, fenceSeq, runSeq, keySeq, schedSeq, tenantSeq int
	logSeq                                                int
	log                                                   []*fwRequest
	routeCount                                            map[string]int // route|origin
	unguarded                                             map[fwOrigin]int
	listings                                              map[string]int
	mixedCalls                                            int
	lastReap                                              time.Time
	eligibleWorker                                        bool

	gates   []*fwGate
	drops   []*fwControl
	fails   []*fwControl
	scripts []*fwControl

	opAdmin, helperAdmin, helperProvision *fwKey

	waitCtx context.Context
	errorf  func(format string, args ...any)
	fatalf  func(format string, args ...any)
}

func newFakeWorker(t *testing.T, opts fwOptions) *fakeWorker {
	t.Helper()
	clock := newFakeClock()
	fw := &fakeWorker{
		t: t, Clock: clock, o: opts,
		tenants: map[string]*fwTenant{}, tombs: map[string]*fwTombstone{}, former: map[string]*fwTenant{}, runs: map[string]*fwRun{}, keys: map[string]*fwKey{},
		routeCount: map[string]int{}, unguarded: map[fwOrigin]int{}, listings: map[string]int{},
		incSeq: 1, fenceSeq: 100, lastReap: clock.Now(),
	}
	fw.DB = &fakeDBClock{clock: clock}
	if fw.o.SettleAfterPolls == 0 {
		fw.o.SettleAfterPolls = 2
	}
	if fw.o.ReapEvery == 0 {
		fw.o.ReapEvery = 30 * time.Second
	}
	if fw.o.ReclaimWindow == 0 {
		fw.o.ReclaimWindow = 2 * time.Minute
	}
	if fw.o.PageCap == 0 {
		fw.o.PageCap = 100
	}
	fw.errorf, fw.fatalf = opts.errorf, opts.fatalf
	if fw.errorf == nil {
		fw.errorf = t.Errorf
	}
	if fw.fatalf == nil {
		fw.fatalf = t.Fatalf
	}
	fw.waitCtx = opts.waitCtx
	if fw.waitCtx == nil {
		ctx, cancel := fwWaitContext(t)
		t.Cleanup(cancel)
		fw.waitCtx = ctx
	}
	fw.opAdmin = fw.newKeyLocked(fwKindAdmin, "operator-admin", "", 0, fwOriginOperator)
	fw.helperAdmin = fw.newKeyLocked(fwKindAdmin, "helper-admin", "", 0, fwOriginHelper)
	fw.helperProvision = fw.newKeyLocked(fwKindProvision, fwHelperPrincipal, "", 0, fwOriginHelper)
	clock.OnTick(fw.onTick)

	for i, dst := range []**httptest.Server{&fw.srv1, &fw.srv2} {
		s := httptest.NewUnstartedServer(fw.handler(i + 1))
		s.Config.SetKeepAlivesEnabled(false)
		s.Start()
		*dst = s
	}
	fw.hc = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	t.Cleanup(func() {
		fw.releaseAllGates()
		fw.srv1.Close()
		fw.srv2.Close()
		fw.hc.CloseIdleConnections()
	})
	return fw
}

const fwHelperPrincipal = "helper-provisioner"

// fwWaitContext is the gate bound: t.Deadline() less 30s, or 10 minutes from now when there is none.
func fwWaitContext(t *testing.T) (context.Context, context.CancelFunc) {
	if d, ok := t.Deadline(); ok {
		return context.WithDeadline(context.Background(), d.Add(-30*time.Second))
	}
	return context.WithTimeout(context.Background(), 10*time.Minute)
}

// URL is W1's base URL; URL2 is W2's (the peer that holds D2's schedules).
func (fw *fakeWorker) URL() string  { return fw.srv1.URL }
func (fw *fakeWorker) URL2() string { return fw.srv2.URL }

// HTTPClient is a client with keep-alives off.
func (fw *fakeWorker) HTTPClient() *http.Client { return fw.hc }

// Set changes the options under the store's lock.
func (fw *fakeWorker) Set(f func(*fwOptions)) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	f(&fw.o)
}

func (fw *fakeWorker) HelperAdminKey() string     { return fw.helperAdmin.secret }
func (fw *fakeWorker) HelperProvisionKey() string { return fw.helperProvision.secret }

func (fw *fakeWorker) newKeyLocked(kind fwKeyKind, principal, tenant string, inc int64, origin fwOrigin) *fwKey {
	fw.keySeq++
	k := &fwKey{id: fmt.Sprintf("key-%d", fw.keySeq), kind: kind, principal: principal, tenant: tenant, incarnation: inc, origin: origin}
	k.secret = fmt.Sprintf("fwsk-%d-%s", fw.keySeq, origin)
	fw.keys[k.secret] = k
	return k
}

// MintProvisionKey returns a helper-origin provision key for principal (a creator other than the helper's,
// for the OnlyCreator rows).
func (fw *fakeWorker) MintProvisionKey(principal string) string {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.newKeyLocked(fwKindProvision, principal, "", 0, fwOriginHelper).secret
}

// ---- request pipeline ----

type fwReq struct {
	srv    int
	method string
	path   string
	query  url.Values
	hdr    http.Header
	raw    []byte
	route  string
	p1     string // the tenant id (admin routes), run id, schedule name or schedule id
	tenant string // the path tenant, or the key's tenant on a tenant route
	key    *fwKey
	entry  *fwRequest
	body   map[string]json.RawMessage
	isObj  bool
}

// fwResp is one reply. A JSON object body is `obj`, any other JSON `val`, anything else `raw`.
type fwResp struct {
	status  int
	header  http.Header
	obj     map[string]any
	val     any
	raw     []byte
	ctype   string
	guarded bool
	drop    bool
}

func fwObj(status int, kv ...any) *fwResp {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return &fwResp{status: status, obj: m}
}

func fwErr(status int, msg string) *fwResp { return fwObj(status, "error", msg) }

func (r *fwResp) G() *fwResp { r.guarded = true; return r }

func (r *fwResp) H(k, v string) *fwResp {
	if r.header == nil {
		r.header = http.Header{}
	}
	r.header.Set(k, v)
	return r
}

// fwPlain is http.Error's reply: text/plain, the body and a newline (the scope gate's).
func fwPlain(status int, body string) *fwResp {
	return &fwResp{status: status, raw: []byte(body + "\n"), ctype: "text/plain; charset=utf-8"}
}

func (fw *fakeWorker) handler(srv int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		q := &fwReq{srv: srv, method: r.Method, path: r.URL.Path, query: r.URL.Query(), hdr: r.Header.Clone(), raw: raw}

		fw.mu.Lock()
		fw.classify(q)
		fw.resolveKeyLocked(q)
		fw.logLocked(q)
		failC := fw.matchControlLocked(fw.fails, q)
		var scriptC *fwControl
		if failC == nil {
			scriptC = fw.matchControlLocked(fw.scripts, q)
		}
		var early *fwResp
		var apply func() *fwResp
		switch {
		case failC != nil:
			early = failC.reply.resp()
		case scriptC != nil && !scriptC.reply.Apply:
			early = scriptC.reply.resp()
		default:
			early, apply = fw.dispatchLocked(q)
		}
		var gate *fwGate
		if early == nil {
			gate = fw.matchGateLocked(q)
		}
		fw.mu.Unlock()

		if gate != nil {
			switch fw.park(gate, r) {
			case fwParkAbandoned:
				return
			case fwParkBound:
				fw.finish(w, q, fwErr(http.StatusServiceUnavailable, "fake worker: gate was never released"))
				return
			}
		}

		fw.mu.Lock()
		resp := early
		if resp == nil {
			resp = apply()
		}
		if scriptC != nil && scriptC.reply.Apply {
			resp = scriptC.reply.resp()
		}
		if c := fw.matchControlLocked(fw.drops, q); c != nil {
			resp.drop = true
		}
		fw.mu.Unlock()
		fw.finish(w, q, resp)
	}
}

// finish records the reply's status and writes it.
func (fw *fakeWorker) finish(w http.ResponseWriter, q *fwReq, resp *fwResp) {
	fw.mu.Lock()
	q.entry.Status, q.entry.Guarded = resp.status, resp.guarded
	fw.mu.Unlock()
	if resp.drop {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				conn.Close()
				return
			}
		}
		fw.errorf("fake worker: DropReply could not hijack the connection")
		return
	}
	for k, v := range resp.header {
		w.Header()[k] = v
	}
	if resp.raw != nil {
		w.Header().Set("Content-Type", resp.ctype)
		w.WriteHeader(resp.status)
		_, _ = w.Write(resp.raw)
		return
	}
	var body any = resp.val
	if resp.obj != nil {
		if resp.guarded {
			resp.obj["guarded"] = true
		}
		body = resp.obj
	}
	b, err := json.Marshal(body)
	if err != nil {
		fw.errorf("fake worker: marshal reply: %v", err)
		b = []byte(`{}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.status)
	_, _ = w.Write(append(b, '\n'))
}

func (fw *fakeWorker) logLocked(q *fwReq) {
	fw.logSeq++
	e := &fwRequest{Seq: fw.logSeq, Server: q.srv, Method: q.method, Path: q.path, Route: q.route,
		Header: q.hdr, Body: append([]byte(nil), q.raw...), Tenant: q.tenant}
	if q.key != nil {
		e.Origin, e.KeyIncarnation = q.key.origin, q.key.incarnation
	}
	q.entry = e
	fw.log = append(fw.log, e)
	fw.routeCount[q.route+"|"+string(e.Origin)]++
	if fwUnguardedRoutes[q.route] {
		fw.unguarded[e.Origin]++
	}
}

// fwUnguardedRoutes are the routes that write without the guard; a helper must never send one.
var fwUnguardedRoutes = map[string]bool{
	"cancel": true, "core-enable": true, "core-disable": true, "plugin-update": true, "plugin-delete": true,
	"plugin-trigger": true, "suspend": true, "resume": true, "delete-tenant": true, "drop-checked": true,
}

// classify names the route and its path parameters.
func (fw *fakeWorker) classify(q *fwReq) {
	q.route = "unmatched"
	p := q.path
	switch {
	case p == "/api/admin/tenants":
		if q.method == http.MethodPost {
			q.route = "create-tenant"
		}
	case strings.HasPrefix(p, "/api/admin/tenants/"):
		rest := strings.TrimPrefix(p, "/api/admin/tenants/")
		id, tail, hasTail := strings.Cut(rest, "/")
		q.p1, q.tenant = id, id
		if !hasTail {
			if q.method == http.MethodDelete {
				q.route = "delete-tenant"
			}
			return
		}
		switch tail {
		case "drop-plan", "suspend", "resume", "drop-checked", "suspend-drained", "drop-drained", "resume-drained", "recovery-key":
			q.route = tail
		case "tombstone":
			if q.method == http.MethodDelete {
				q.route = "delete-tombstone"
			}
		}
	case p == "/api/workflows":
		if q.method == http.MethodGet {
			q.route = "list-workflows"
		}
	case strings.HasPrefix(p, "/api/workflows/"):
		id, tail, _ := strings.Cut(strings.TrimPrefix(p, "/api/workflows/"), "/")
		q.p1 = id
		if q.method == http.MethodPost && (tail == "cancel" || tail == "cancel-guarded") {
			q.route = tail
		}
	case p == "/api/keys":
		switch q.method {
		case http.MethodGet:
			q.route = "keys-list"
		case http.MethodPost:
			q.route = "keys-mint"
		}
	case p == "/api/schedules":
		if q.method == http.MethodGet {
			q.route = "core-schedules"
		}
	case strings.HasPrefix(p, "/api/schedules/"):
		name, tail, _ := strings.Cut(strings.TrimPrefix(p, "/api/schedules/"), "/")
		q.p1 = name
		if q.method == http.MethodPost {
			switch tail {
			case "enable":
				q.route = "core-enable"
			case "disable":
				q.route = "core-disable"
			case "set-enabled-guarded":
				q.route = "core-set-enabled-guarded"
			}
		}
	case p == "/schedules":
		if q.method == http.MethodGet {
			q.route = "plugin-schedules"
		}
	case strings.HasPrefix(p, "/schedules/"):
		id, tail, hasTail := strings.Cut(strings.TrimPrefix(p, "/schedules/"), "/")
		q.p1 = id
		switch {
		case !hasTail && q.method == http.MethodPut:
			q.route = "plugin-update"
		case !hasTail && q.method == http.MethodDelete:
			q.route = "plugin-delete"
		case tail == "trigger" && q.method == http.MethodPost:
			q.route = "plugin-trigger"
		case tail == "set-enabled-guarded" && q.method == http.MethodPost:
			q.route = "plugin-set-enabled-guarded"
		}
	}
	if len(q.raw) > 0 {
		var m map[string]json.RawMessage
		if json.Unmarshal(q.raw, &m) == nil && m != nil {
			q.body, q.isObj = m, true
		}
	}
}

// resolveKeyLocked finds the bearer key. A tenant key of a dropped incarnation does not resolve.
func (fw *fakeWorker) resolveKeyLocked(q *fwReq) {
	auth := q.hdr.Get("Authorization")
	secret, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok {
		return
	}
	k := fw.keys[secret]
	if k == nil || k.revoked {
		return
	}
	if k.kind == fwKindTenant {
		t := fw.tenants[k.tenant]
		if t == nil || t.incarnation != k.incarnation {
			return
		}
		if !strings.HasPrefix(q.path, "/api/admin/") {
			q.tenant = k.tenant
		}
	}
	q.key = k
}

// ---- accessors ----

// Do sends a raw request to W1 with the bearer key and returns status, headers and body. A transport
// error (a dropped reply) is status 0 with the error's text as the body.
func (fw *fakeWorker) Do(key, method, path string, hdr http.Header, body any) (int, http.Header, []byte) {
	return fw.do(fw.srv1.URL, key, method, path, hdr, body)
}

// Do2 is Do against W2.
func (fw *fakeWorker) Do2(key, method, path string, hdr http.Header, body any) (int, http.Header, []byte) {
	return fw.do(fw.srv2.URL, key, method, path, hdr, body)
}

func (fw *fakeWorker) do(base, key, method, path string, hdr http.Header, body any) (int, http.Header, []byte) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case string:
		rd = strings.NewReader(b)
	default:
		enc, err := json.Marshal(b)
		if err != nil {
			fw.t.Fatalf("fake worker: marshal request: %v", err)
		}
		rd = bytes.NewReader(enc)
	}
	req, err := http.NewRequest(method, base+path, rd)
	if err != nil {
		fw.t.Fatalf("fake worker: build request: %v", err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := fw.hc.Do(req)
	if err != nil {
		return 0, nil, []byte(err.Error())
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, b
}

// Log is a copy of every arrival, in order.
func (fw *fakeWorker) Log() []fwRequest {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	out := make([]fwRequest, len(fw.log))
	for i, e := range fw.log {
		out[i] = *e
	}
	return out
}

// Arrivals is the arrivals that match m (the match's Nth is ignored).
func (fw *fakeWorker) Arrivals(m fwMatch) []fwRequest {
	var out []fwRequest
	for _, e := range fw.Log() {
		if m.matchesEntry(e) {
			out = append(out, e)
		}
	}
	return out
}

// Count is the number of arrivals of route from origin.
func (fw *fakeWorker) Count(route string, origin fwOrigin) int {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.routeCount[route+"|"+string(origin)]
}

// UnguardedWrites is the number of arrivals of an unguarded write from origin.
func (fw *fakeWorker) UnguardedWrites(origin fwOrigin) int {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.unguarded[origin]
}

func (fw *fakeWorker) Run(id string) (fwRunSnap, bool) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	r := fw.runs[id]
	if r == nil {
		return fwRunSnap{}, false
	}
	return snapRun(r), true
}

func snapRun(r *fwRun) fwRunSnap {
	return fwRunSnap{ID: r.id, Tenant: r.tenant, Status: r.status, PendingTerminal: r.pendingTerminal, AssignedTo: r.assignedTo,
		Incarnation: r.incarnation, Internal: r.internal, OwesDefers: r.owesDefers, DefersRan: r.defersRan, CancelRequested: r.cancelRequested,
		PollsSinceMark: r.pollsSinceMark, MarkedAt: r.markedAt}
}

// Runs is the tenant's runs, oldest first.
func (fw *fakeWorker) Runs(tenant string) []fwRunSnap {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var out []fwRunSnap
	for _, r := range fw.sortedRunsLocked() {
		if r.tenant == tenant {
			out = append(out, snapRun(r))
		}
	}
	return out
}

func (fw *fakeWorker) Tenant(id string) fwTenantSnap {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	_, tomb := fw.tombs[id]
	t := fw.tenants[id]
	if t == nil {
		return fwTenantSnap{ID: id, Tombstoned: tomb}
	}
	return fwTenantSnap{ID: id, Name: t.name, CreatedBy: t.createdBy, Incarnation: t.incarnation, Fence: t.fence,
		Suspended: t.suspended, Exists: true, Tombstoned: tomb}
}

// Tombstone reports whether id has a tombstone, and its incarnation and fence (0 when it has none).
func (fw *fakeWorker) Tombstone(id string) (incarnation, fence int64, ok bool) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	tb := fw.tombs[id]
	if tb == nil {
		return 0, 0, false
	}
	if tb.fence != nil {
		fence = *tb.fence
	}
	return tb.incarnation, fence, true
}

func (fw *fakeWorker) Schedules() []fwSchedSnap {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	out := make([]fwSchedSnap, 0, len(fw.scheds))
	for _, s := range fw.scheds {
		out = append(out, fwSchedSnap{ID: s.id, Name: s.name, Tenant: s.tenant, Enabled: s.enabled, Plugin: s.plugin, DB: s.db})
	}
	return out
}
