//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// Access is one touch of an effect boundary: which boundary, what was done, and to what key.
type Access struct{ Boundary, Op, Key string }

// AccessLog records every access to the boundaries that have a recorder (Recording): service, log, child, promise, signal_store, update,
// schedule_store, fetch and plugin. A boundary the case does not name must have none, so a call that writes somewhere unexpected is a named
// difference and not silence.
type AccessLog struct {
	mu      sync.Mutex
	entries []Access
}

// Record appends one access.
func (l *AccessLog) Record(boundary, op, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, Access{boundary, op, key})
}

// All returns every access in order.
func (l *AccessLog) All() []Access {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Access(nil), l.entries...)
}

// Mark is the log's current length, for a run that shares the log with an earlier one: the wake pair's replay sets Input.AccessMark to the fresh
// run's mark so its Observed.Accesses hold the replay's own accesses and not the fresh half's.
func (l *AccessLog) Mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// Since returns the accesses recorded from index mark on. mark 0 is All, which is what every run with a log of its own asks for.
func (l *AccessLog) Since(mark int) []Access {
	l.mu.Lock()
	defer l.mu.Unlock()
	if mark <= 0 || mark > len(l.entries) {
		mark = min(max(mark, 0), len(l.entries))
	}
	return append([]Access(nil), l.entries[mark:]...)
}

// Entries returns the accesses to one boundary in order.
func (l *AccessLog) Entries(boundary string) []Access {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Access
	for _, a := range l.entries {
		if a.Boundary == boundary {
			out = append(out, a)
		}
	}
	return out
}

// Boundaries is the closed set of boundary names a case may put in want.effects (the prefix before the first dot).
//
// Every one has a recorder except `clock`, which has no accessor: `service` (RecordingCaller), `log` (LogHandler, the engine's logger),
// `child` (ChildStore), `promise` (PromiseStore), `signal_store` (SignalStore), `update` (UpdateStore), `schedule_store` (WorkflowStore),
// `fetch` (Fetcher), `plugin` (Plugins, both registries) and `lock` (LockStore, the concurrency-key store). Unrecorded says so for a case that
// names an unrecorded boundary, so it is UNMEASURED and never a pass on zero evidence. No K3 case names a `clock` effect.
//
// The plugin boundary is recorded by the fake's registered closures, not by engine.WithPluginCallObserver. The engine does call that observer after
// every real plugin invocation (cleat#5167), but its signature carries no call/stream discriminator, so the `plugin.call` vs `plugin.stream`
// distinction this runner records cannot be derived from it; the closures stay the recorder, unchanged.
var Boundaries = []string{"service", "log", "child", "promise", "signal_store", "update", "schedule_store", "fetch", "plugin", "lock", "clock"}

// Recording is the subset of Boundaries that has a recorder.
var Recording = []string{"service", "log", "child", "promise", "signal_store", "update", "schedule_store", "fetch", "plugin", "lock"}

// RecordingCaller answers a service call from Responses (keyed "service/operation"), else with {}, and records it. Fail is keyed the same way and
// fails the call, recording the access BEFORE the error so a failed call is still an observation -- the shape Fetcher.Fail has.
type RecordingCaller struct {
	Responses map[string]string
	Fail      map[string]error
	Log       *AccessLog
	mu        sync.Mutex
	calls     []Access
}

// Call implements engine.ServiceCaller.
func (c *RecordingCaller) Call(_ context.Context, service, operation, _ string) (string, error) {
	c.mu.Lock()
	c.calls = append(c.calls, Access{"service", "call", service + "/" + operation})
	c.mu.Unlock()
	if c.Log != nil {
		c.Log.Record("service", "call", service+"/"+operation)
	}
	if err, ok := c.Fail[service+"/"+operation]; ok {
		return "", err
	}
	if r, ok := c.Responses[service+"/"+operation]; ok {
		return r, nil
	}
	return "{}", nil
}

// Calls returns the service calls in order.
func (c *RecordingCaller) Calls() []Access {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Access(nil), c.calls...)
}

// PromiseStore is a keyed fake of the engine's promise store. It answers as Postgres does, not as a single-status fake would: an id nobody created
// reads `pending` (engine/store_promises.go, the sql.ErrNoRows branch of GetPromise), a promise of another workflow reads `pending` too, settling an
// id nobody created is ErrPromiseNotFound, and settling a settled one is ErrPromiseAlreadySettled. Every write is logged.
type PromiseStore struct {
	mu       sync.Mutex
	workflow string
	rows     map[string]*promiseRow
	// Writes is the write log, in order: "create <id>", "resolve <id>", "reject <id>".
	Writes []string
	Log    *AccessLog
}

type promiseRow struct {
	workflow, status, result, err string
}

// NewPromiseStore creates a store whose own workflow id is workflow.
func NewPromiseStore(workflow string) *PromiseStore {
	return &PromiseStore{workflow: workflow, rows: make(map[string]*promiseRow)}
}

// Workflow is the workflow id the engine runs under.
func (s *PromiseStore) Workflow() string { return s.workflow }

func (s *PromiseStore) note(op, id string) {
	if s.Log != nil {
		s.Log.Record("promise", op, id)
	}
}

// Put creates promise id in the given state under the store's workflow without logging it as a guest write.
func (s *PromiseStore) Put(workflow, id, status, result, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id] = &promiseRow{workflow, status, result, errMsg}
}

// CreatePromise implements engine.PromiseStore.
func (s *PromiseStore) CreatePromise(_ context.Context, workflowID, _ string, promiseID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "create "+promiseID)
	s.note("create", promiseID)
	s.rows[promiseID] = &promiseRow{workflow: workflowID, status: "pending"}
	return nil
}

func (s *PromiseStore) settle(id, status, result, errMsg string) error {
	row, ok := s.rows[id]
	if !ok {
		return engine.ErrPromiseNotFound
	}
	if row.status != "pending" {
		return engine.ErrPromiseAlreadySettled
	}
	row.status, row.result, row.err = status, result, errMsg
	return nil
}

// ResolvePromise implements engine.PromiseStore.
func (s *PromiseStore) ResolvePromise(_ context.Context, promiseID, result string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "resolve "+promiseID)
	s.note("resolve", promiseID)
	return s.settle(promiseID, "resolved", result, "")
}

// RejectPromise implements engine.PromiseStore.
func (s *PromiseStore) RejectPromise(_ context.Context, promiseID, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "reject "+promiseID)
	s.note("reject", promiseID)
	return s.settle(promiseID, "rejected", "", errMsg)
}

// GetPromise implements engine.PromiseStore. Reads are logged too: a read is an access.
func (s *PromiseStore) GetPromise(_ context.Context, workflowID, promiseID string) (string, string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("get", promiseID)
	row, ok := s.rows[promiseID]
	if !ok || row.workflow != workflowID {
		return "pending", "", "", nil
	}
	return row.status, row.result, row.err, nil
}

var _ engine.PromiseStore = (*PromiseStore)(nil)

// ChildStore is a keyed fake of the engine's child workflow store. An id nobody seeded reads as an empty outcome with no error, as
// engine/store_children.go answers sql.ErrNoRows, so a case that needs a completed child must seed one. The completion instant is a write the runner
// makes (Complete), and GetChildCompletedAtMs reports ok=false for a child that has none.
type ChildStore struct {
	mu     sync.Mutex
	rows   map[string]*childRow
	starts int
	Writes []string
	Log    *AccessLog
	// DropCompletedAt is the self-test's switch for the fake that loses the completion instant.
	DropCompletedAt bool
	// DropWrites is the fake that loses every seed.
	DropWrites bool
}

type childRow struct {
	outcome engine.ChildOutcome
	at      int64
	hasAt   bool
}

// NewChildStore creates an empty store.
func NewChildStore() *ChildStore { return &ChildStore{rows: make(map[string]*childRow)} }

func (s *ChildStore) note(op, id string) {
	if s.Log != nil {
		s.Log.Record("child", op, id)
	}
}

// SeedRunning seeds a child that has not finished.
func (s *ChildStore) SeedRunning(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.DropWrites {
		s.rows[id] = &childRow{}
	}
}

// Complete seeds a terminal child with the runner's completion instant (a case never writes it).
func (s *ChildStore) Complete(id string, failed bool, result, errMsg string, completedAtMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.DropWrites {
		return
	}
	s.rows[id] = &childRow{outcome: engine.ChildOutcome{Completed: true, Failed: failed, Result: result, Error: errMsg}, at: completedAtMs, hasAt: !s.DropCompletedAt}
}

// startID is the run id a start mints when the engine passes none, and it is deterministic on purpose.
//
// The engine passes childID == "" on the atomic path (children.go:247), where Postgres mints a uuid (store_children.go:90-92). A fake that
// returned the empty string wrote every start onto one row and one access key, so two child starts in one case collected on each other and
// `child.start` read [""]. A uuid would be worse: checkEffects compares keys verbatim, so a random id could never be asserted. The counter is
// per store, which is per run, so a fresh run and its replay mint the same sequence.
//
// The caller holds s.mu.
func (s *ChildStore) startID(childID, defName string) string {
	if childID != "" {
		return childID
	}
	s.starts++
	return fmt.Sprintf("child-%s-%d", defName, s.starts)
}

// StartChildWorkflow implements engine.ChildWorkflowStore. A guest that starts a child is a write, and it is logged.
func (s *ChildStore) StartChildWorkflow(_ context.Context, _, defName, _ string, _ int, _ string, _ int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.startID("", defName)
	s.Writes = append(s.Writes, "start "+id)
	s.note("start", id)
	s.rows[id] = &childRow{}
	return id, nil
}

// StartChildWorkflowAtomic implements engine.ChildWorkflowStore. The engine passes childID == "" for a new child (children.go:247) and a
// recorded id on a retry, which is returned unchanged as the stores do.
func (s *ChildStore) StartChildWorkflowAtomic(_ context.Context, childID, _, defName, _ string, _ int, _ string, _ engine.EventRecord, _ int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.startID(childID, defName)
	s.Writes = append(s.Writes, "start "+id)
	s.note("start", id)
	s.rows[id] = &childRow{}
	return id, nil
}

// GetChildResult implements engine.ChildWorkflowStore.
func (s *ChildStore) GetChildResult(_ context.Context, runID string) (engine.ChildOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("get", runID)
	if row, ok := s.rows[runID]; ok {
		return row.outcome, nil
	}
	return engine.ChildOutcome{}, nil
}

// GetChildCompletedAtMs implements engine.ChildWorkflowStore.
func (s *ChildStore) GetChildCompletedAtMs(_ context.Context, runID string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("completed_at", runID)
	if row, ok := s.rows[runID]; ok && row.hasAt {
		return row.at, true, nil
	}
	return 0, false, nil
}

// ResolveVersionByTag implements engine.ChildWorkflowStore; the runner has no version tags.
func (s *ChildStore) ResolveVersionByTag(context.Context, string, string) (int, error) {
	return 0, errors.New("the conformance runner has no version tags")
}

var _ engine.ChildWorkflowStore = (*ChildStore)(nil)

// Fetcher is a recording fake of engine.Fetcher, the `fetch` boundary. The answer is keyed by "<method> <url>" exactly as Fetch receives them:
// the engine passes the guest's method and URL through verbatim (engine/lifecycle.go:648), so a case's args and this key are the same strings.
// An unknown key answers FetchAnswer, the document the worker's own Fetcher returns; the fake answered "{}" until cleat#5240, which no typed
// decoder can read. Fail is the failure mode; a case reaches both Responses and Fail through host.fetch (leg.go's fetchAnswer), and Go's own
// tests set them directly.
//
// The fake does not read a tenant from ctx: the runner sets none (engine/plugin_call_context.go:97-100 returns ctx unchanged), so reading one
// would record an absence rather than an observation.
type Fetcher struct {
	Responses map[string]string
	Fail      map[string]error
	Log       *AccessLog
	mu        sync.Mutex
	calls     []Access
}

// FetchAnswer is the reply document the worker's Fetcher returns for a successful request: `dbServiceCaller.guardedFetch`
// (cmd/cleat-worker/setup.go) marshals {"status": <code>, "headers": <response headers>, "body": <text>}, and the header keys come from
// http.Header, so they are canonical MIME spellings. The Rust, Java, C# and TypeScript bindings decode exactly this document into a typed
// response that requires `status`; the fake answered "{}" until cleat#5240, #5223 and #5233, so they could not state the case's outcome value.
// It carries one header, so a map's iteration order cannot matter, and a non-empty body, so a decode that drops either shows. cases/fetch.json
// states the same document; TestFetchCaseValueIsTheFakesAnswer pins the two together.
const FetchAnswer = `{"status":200,"headers":{"Content-Type":"text/plain"},"body":"fetched"}`

// NewFetcher creates a fetcher that answers every request with FetchAnswer.
func NewFetcher() *Fetcher { return &Fetcher{} }

func (f *Fetcher) note(op, key string) {
	if f.Log != nil {
		f.Log.Record("fetch", op, key)
	}
}

// Fetch implements engine.Fetcher. The access is recorded before the answer is chosen, so a request the fake fails or does not know is still
// an observation of the call.
func (f *Fetcher) Fetch(_ context.Context, method, url, _, _ string) (string, error) {
	op, key := strings.ToLower(method), method+" "+url
	f.mu.Lock()
	f.calls = append(f.calls, Access{"fetch", op, url})
	f.mu.Unlock()
	f.note(op, url)
	if err, ok := f.Fail[key]; ok {
		return "", err
	}
	if r, ok := f.Responses[key]; ok {
		return r, nil
	}
	return FetchAnswer, nil
}

// Calls returns the fetches in order.
func (f *Fetcher) Calls() []Access {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Access(nil), f.calls...)
}

var _ engine.Fetcher = (*Fetcher)(nil)

// LockStore is a recording fake of engine.ConcurrencyKeyStore, the `lock` boundary. The engine takes a virtual object's scope key
// (`vo:<type>:<instance>`, engine/scope.go) and a `durable-acquire-lock` key through the same two methods, so one store serves both calls and a
// case names either with a `lock:` seed.
//
// A key is present or absent, and the holder is a LABEL for the reader and the case file, not engine state: Acquire answers (false, nil) for a key
// that is present whatever its label, because the real stores are contractually never re-entrant (engine/concurrency_key_reentrancy_test.go). A
// seeded key defaults to holder "other", so the run that tries to take it is contended rather than re-entering its own lock.
type LockStore struct {
	mu   sync.Mutex
	held map[string]string
	Log  *AccessLog
}

// NewLockStore creates an empty store.
func NewLockStore() *LockStore { return &LockStore{held: make(map[string]string)} }

func (s *LockStore) note(op, key string) {
	if s.Log != nil {
		s.Log.Record("lock", op, key)
	}
}

// SetHeld makes key present under holder, before the run. It is not logged as a guest write; a seeded key is state, and the accesses a case
// asserts are the ones the run made.
//
// It is named SetHeld rather than Seed because this file is not a _test.go file: the dead-export guard greps the whole tree for a bare identifier
// and counts anything outside a _test.go as a production caller, so a `Seed` called here made plugins/plugintest's test-only FakeSecrets.Seed read
// as used and drop out of scripts/exported-test-only-baseline.txt (measured by Lint on this branch, cleat#4193).
func (s *LockStore) SetHeld(key, holder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if holder == "" {
		holder = "other"
	}
	s.held[key] = holder
}

// freeHeld removes key as the other workflow's release would, before the replay: it is a wake settlement, not a guest write, so it records no access.
// It is unexported because the dead-export scan counts tests/ as production (see SetHeld).
func (s *LockStore) freeHeld(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.held, key)
}

// Holder reports the holder of a key, for a test that reads the store back. It records no access.
func (s *LockStore) Holder(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	holder, ok := s.held[key]
	return holder, ok
}

// AcquireConcurrencyKey implements engine.ConcurrencyKeyStore. The access is recorded before the answer, so a contended attempt is an observation
// of the call.
func (s *LockStore) AcquireConcurrencyKey(_ context.Context, key, workflowID string, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("acquire", key)
	if _, taken := s.held[key]; taken {
		return false, nil
	}
	s.held[key] = workflowID
	return true, nil
}

// ReleaseConcurrencyKey implements engine.ConcurrencyKeyStore. It removes the key only when workflowID holds it, and reports whether it did:
// releasing another workflow's key is the cleat#1188 defect, and (false, nil) is the ordinary answer for it.
func (s *LockStore) ReleaseConcurrencyKey(_ context.Context, key, workflowID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("release", key)
	if holder, taken := s.held[key]; !taken || holder != workflowID {
		return false, nil
	}
	delete(s.held, key)
	return true, nil
}

// acquireUnlogged is AcquireConcurrencyKey with no access recorded: the read-back's own read, which is not an access of the run (seeds.go's
// Verify). It takes the same lock as Acquire and answers the same way.
func (s *LockStore) acquireUnlogged(key, workflowID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.held[key]; taken {
		return false, nil
	}
	s.held[key] = workflowID
	return true, nil
}

var _ engine.ConcurrencyKeyStore = (*LockStore)(nil)

// The plugin and function names the runner's plugin fakes register. A case's args name them, so they are part of the vocabulary S3c consumes:
// conformance/echo answers PluginEchoOutput, conformance/fail returns an error, conformance/chunks is the only streaming function, and
// conformance/claim is the claim-shaped function `durable-wait-for-event` dispatches through.
//
// Exactly these four are registered by NewPlugins, and that is deliberate: a name the runner did not register stays reachable, so the engine's "not
// registered" path (engine/plugins.go:699) is measurable from a case too. A case adds functions of its own only through host.plugin (answer below),
// and parseHost refuses a name that is one of these four.
const (
	PluginName = "conformance"
	// PluginEcho is the function that succeeds.
	PluginEcho = "echo"
	// PluginEchoOutput is what conformance/echo answers, whatever its input.
	PluginEchoOutput = `{"ok":true}`
	// PluginFail is the function that fails.
	PluginFail = "fail"
	// PluginFailError is the error conformance/fail returns.
	PluginFailError = "conformance runner: plugin function conformance/fail fails by design"
	// PluginChunks is the streaming function.
	PluginChunks = "chunks"
	// PluginClaim is the claim-shaped function `durable-wait-for-event` dispatches its claim through. A claim-shaped answer carries a boolean
	// `found` (engine/wait_for_event.go's waitForEventClaimFound), which conformance/echo does not: an echo answer is refused by the engine as
	// "no boolean \"found\" field", which is the negative control of the claim fake's test.
	PluginClaim = "claim"
	// PluginClaimOutput is what conformance/claim answers once it claims: the event the wait hands its guest.
	PluginClaimOutput = `{"found":true,"event":{"kind":"approved"}}`
)

// Plugins holds the engine's two plugin registries with the canned functions above registered, and records the `plugin` boundary.
//
// The registries are the recorder: engine.WithPluginCallObserver is called by the engine after every real plugin invocation (cleat#5167), but it
// cannot say whether the call was unary or streaming, so the closure the runner registers is where that distinction is recorded. The
// closures read p.Log at CALL time and
// never capture it at Register: the fixture builds the fake before Run wires its log, so a captured pointer would be a stale nil and every
// plugin access would be silently lost.
type Plugins struct {
	Registry *engine.PluginRegistry
	Streams  *engine.PluginStreamRegistry
	Log      *AccessLog
	// ClaimFoundAfter is how many claims answer `{"found":false}` before conformance/claim answers found. 0 means the first claim claims, which is
	// the shape a case measuring a wait that answers immediately wants; `host.stores: ["claim-late"]` sets it to 1, which is the shape a case
	// measuring the claim/register/re-claim loop (and the resumable wait's code-9 re-entry) needs.
	ClaimFoundAfter int
	// claims is the counter behind ClaimFoundAfter. It lives on the Plugins value and never in a package-level var: the value is per run, so a
	// fresh run and its replay each count from zero, while a shared counter would let the second tuple's first claim answer found.
	claims int
	mu     sync.Mutex
}

// NewPlugins registers the canned functions and returns the pair.
func NewPlugins() *Plugins {
	p := &Plugins{Registry: engine.NewPluginRegistry(), Streams: engine.NewPluginStreamRegistry()}
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	must(p.Registry.Register(PluginName, PluginEcho, func(context.Context, string) (string, error) {
		p.note("call", PluginName+"/"+PluginEcho)
		return PluginEchoOutput, nil
	}))
	must(p.Registry.Register(PluginName, PluginFail, func(context.Context, string) (string, error) {
		p.note("call", PluginName+"/"+PluginFail)
		return "", errors.New(PluginFailError)
	}))
	must(p.Streams.Register(PluginName, PluginChunks, func(context.Context, string) (<-chan plugin.StreamEvent, error) {
		p.note("stream", PluginName+"/"+PluginChunks)
		// Two chunks, the last finished, then close: the engine drains until the channel closes (engine/plugins.go:963-1003), and a channel that
		// never closes hangs the run into its deadline. An empty stream would record the empty-stream marker instead of the stream path.
		ch := make(chan plugin.StreamEvent, 2)
		ch <- plugin.StreamEvent{Index: 0, Content: "a"}
		ch <- plugin.StreamEvent{Index: 1, Content: "b", Finish: true}
		close(ch)
		return ch, nil
	}))
	must(p.Registry.Register(PluginName, PluginClaim, func(context.Context, string) (string, error) {
		p.note("call", PluginName+"/"+PluginClaim)
		if p.claimFound() {
			return PluginClaimOutput, nil
		}
		return `{"found":false}`, nil
	}))
	return p
}

// answer registers one more function under PluginName in BOTH registries, answering what a case's host.plugin entry says: the response string, or
// the error. The unary registry returns it whole; the streaming registry sends it as one finished chunk, so the engine's drain sees a stream whose
// content is exactly that size. It is how a case sizes a plugin answer (L.response.over), which the four canned functions cannot do. Unexported
// on purpose: the dead-export scan counts tests/ as production.
func (p *Plugins) answer(fn string, a serviceAnswer) {
	if err := p.Registry.Register(PluginName, fn, func(context.Context, string) (string, error) {
		p.note("call", PluginName+"/"+fn)
		return a.Response, a.Err
	}); err != nil {
		panic(err)
	}
	if err := p.Streams.Register(PluginName, fn, func(context.Context, string) (<-chan plugin.StreamEvent, error) {
		p.note("stream", PluginName+"/"+fn)
		if a.Err != nil {
			return nil, a.Err
		}
		ch := make(chan plugin.StreamEvent, 1)
		ch <- plugin.StreamEvent{Index: 0, Content: a.Response, Finish: true}
		close(ch)
		return ch, nil
	}); err != nil {
		panic(err)
	}
}

// claimFound advances the claim counter and says whether this claim found the event: the first ClaimFoundAfter claims answer not-found, every
// claim after them answers found.
func (p *Plugins) claimFound() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.claims++
	return p.claims > p.ClaimFoundAfter
}

// Claims is how many claims conformance/claim has answered, for a test that asserts the loop re-claimed.
func (p *Plugins) Claims() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.claims
}

func (p *Plugins) note(op, key string) {
	if p.Log != nil {
		p.Log.Record("plugin", op, key)
	}
}

// WorkflowStore is a recording fake of engine.WorkflowStore, the `schedule_store` boundary. It answers the three methods the engine's cron path
// calls (ListSchedules, CreateSchedule, DeleteSchedule), over a schedule map that starts empty, and every other method of the interface has a
// stub that panics naming itself.
//
// A stub per method rather than an embedded nil interface, deliberately, and the difference is measured: a promoted call on a nil embedded
// interface panics as a bare nil-pointer dereference whose recovered value does not carry the method name (it is only in the stack trace), so
// the invariant "a method outside the overridden set fails loudly, naming itself" could not be tested. Through Run the panic arrives in
// Observed.Err with the name in it.
//
// No stub returns a zero. A zero is a real answer on the paths the engine can reach once this store is configured: a 0 from GetChildCount
// silently disables the child quota (engine/children.go:200-211), and (false, nil) from Heartbeat reads as a lost lease. The runner sets neither
// quota nor a worker identity today, so those paths are unreachable -- but that is a property of exec.go, not of this fake, and a panic on a
// path a future option turns on is the loud failure the contract asks for.
type WorkflowStore struct {
	mu        sync.Mutex
	schedules map[string]engine.Schedule
	Log       *AccessLog
}

// NewWorkflowStore creates an empty store.
func NewWorkflowStore() *WorkflowStore {
	return &WorkflowStore{schedules: make(map[string]engine.Schedule)}
}

func (s *WorkflowStore) note(op, key string) {
	if s.Log != nil {
		s.Log.Record("schedule_store", op, key)
	}
}

// ListSchedules implements engine.WorkflowStore. It orders by name, as every backend does (engine/schedules.go:368-370), so the array a guest
// sees does not depend on map iteration. There is no schedule id to key the read with, so the key is empty.
func (s *WorkflowStore) ListSchedules(context.Context) ([]engine.Schedule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("list", "")
	out := make([]engine.Schedule, 0, len(s.schedules))
	for _, sc := range s.schedules {
		out = append(out, sc)
	}
	slices.SortFunc(out, func(a, b engine.Schedule) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// seedSchedule stores a schedule before the run, without recording an access: a seeded row is state, and the accesses a case asserts are the ones the
// run made. Unexported on purpose (the dead-export scan counts tests/ as production).
func (s *WorkflowStore) seedSchedule(sc engine.Schedule) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.schedules[sc.Name] = sc
}

// CreateSchedule implements engine.WorkflowStore.
func (s *WorkflowStore) CreateSchedule(_ context.Context, sc engine.Schedule) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("create", sc.Name)
	s.schedules[sc.Name] = sc
	return nil
}

// DeleteSchedule implements engine.WorkflowStore. A name nobody created is engine.ErrScheduleNotFound, which the engine treats as the success a
// retry should see (engine/schedules.go:263-266); the access is recorded either way, because the call happened.
func (s *WorkflowStore) DeleteSchedule(_ context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("delete", name)
	if _, ok := s.schedules[name]; !ok {
		return engine.ErrScheduleNotFound
	}
	delete(s.schedules, name)
	return nil
}

// Schedules returns the store's schedules by name, for a test that asks what was written. It does not record an access: a test reading back what
// the run wrote must not add a `schedule_store.list` the run did not make, which would corrupt any assertion on the log made afterwards.
func (s *WorkflowStore) Schedules() []engine.Schedule {
	s.mu.Lock()
	out := make([]engine.Schedule, 0, len(s.schedules))
	for _, sc := range s.schedules {
		out = append(out, sc)
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b engine.Schedule) int { return strings.Compare(a.Name, b.Name) })
	return out
}

var _ engine.WorkflowStore = (*WorkflowStore)(nil)

// ClaimWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClaimWorkflow(context.Context, string) (*engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.ClaimWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// ClaimWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClaimWorkflows(context.Context, string, int) ([]*engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.ClaimWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// CountRunnableWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountRunnableWorkflows(context.Context) (int, error) {
	panic("conformance runner: WorkflowStore.CountRunnableWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// ClaimStickyWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClaimStickyWorkflows(context.Context, string, int) ([]*engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.ClaimStickyWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadEventHistory is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadEventHistory(context.Context, string) ([]engine.EventRecord, error) {
	panic("conformance runner: WorkflowStore.LoadEventHistory is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadEventHistoryPaginated is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadEventHistoryPaginated(context.Context, string, int, int) ([]engine.EventRecord, error) {
	panic("conformance runner: WorkflowStore.LoadEventHistoryPaginated is not implemented by the runner's fake, which overrides only the cron path")
}

// CountEventHistory is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountEventHistory(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.CountEventHistory is not implemented by the runner's fake, which overrides only the cron path")
}

// IsHistorySwept is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) IsHistorySwept(context.Context, string) (bool, error) {
	panic("conformance runner: WorkflowStore.IsHistorySwept is not implemented by the runner's fake, which overrides only the cron path")
}

// AppendEventHistory is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AppendEventHistory(context.Context, string, engine.EventRecord) error {
	panic("conformance runner: WorkflowStore.AppendEventHistory is not implemented by the runner's fake, which overrides only the cron path")
}

// AppendEventHistoryBatch is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AppendEventHistoryBatch(context.Context, string, []engine.EventRecord) error {
	panic("conformance runner: WorkflowStore.AppendEventHistoryBatch is not implemented by the runner's fake, which overrides only the cron path")
}

// VerifyWorkflowEvents is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) VerifyWorkflowEvents(context.Context, string) error {
	panic("conformance runner: WorkflowStore.VerifyWorkflowEvents is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadWASM is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadWASM(context.Context, string, int) ([]byte, error) {
	panic("conformance runner: WorkflowStore.LoadWASM is not implemented by the runner's fake, which overrides only the cron path")
}

// GetWASMLength is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetWASMLength(context.Context, string, int) (int64, error) {
	panic("conformance runner: WorkflowStore.GetWASMLength is not implemented by the runner's fake, which overrides only the cron path")
}

// ListVersions is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ListVersions(context.Context, string) ([]int, error) {
	panic("conformance runner: WorkflowStore.ListVersions is not implemented by the runner's fake, which overrides only the cron path")
}

// Heartbeat is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) Heartbeat(context.Context, string, string, int64) (bool, error) {
	panic("conformance runner: WorkflowStore.Heartbeat is not implemented by the runner's fake, which overrides only the cron path")
}

// HeartbeatBatchFenced is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) HeartbeatBatchFenced(context.Context, string, []engine.GenerationKey) ([]string, error) {
	panic("conformance runner: WorkflowStore.HeartbeatBatchFenced is not implemented by the runner's fake, which overrides only the cron path")
}

// CompleteWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CompleteWorkflow(context.Context, string, string, int64, string, map[string]string) error {
	panic("conformance runner: WorkflowStore.CompleteWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// FailWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) FailWorkflow(context.Context, string, string, int64, string, string, string, map[string]string) error {
	panic("conformance runner: WorkflowStore.FailWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// MoveToDeadLetterQueue is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) MoveToDeadLetterQueue(context.Context, string, string, int64, string, string, string, map[string]string) error {
	panic("conformance runner: WorkflowStore.MoveToDeadLetterQueue is not implemented by the runner's fake, which overrides only the cron path")
}

// RetryWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RetryWorkflow(context.Context, string) error {
	panic("conformance runner: WorkflowStore.RetryWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// ReleaseWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ReleaseWorkflow(context.Context, string, string, int64, time.Time) error {
	panic("conformance runner: WorkflowStore.ReleaseWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// ContinueAsNew is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ContinueAsNew(context.Context, string, string, int64, string, int, json.RawMessage, []engine.EventRecord, string, map[string]string, int) (string, error) {
	panic("conformance runner: WorkflowStore.ContinueAsNew is not implemented by the runner's fake, which overrides only the cron path")
}

// FinalizeWorkflowSegment is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) FinalizeWorkflowSegment(context.Context, string, string, int64, []engine.EventRecord, string, string, string, string, map[string]string, time.Time) error {
	panic("conformance runner: WorkflowStore.FinalizeWorkflowSegment is not implemented by the runner's fake, which overrides only the cron path")
}

// PublishQueryState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) PublishQueryState(context.Context, string, string, int64, map[string]string) error {
	panic("conformance runner: WorkflowStore.PublishQueryState is not implemented by the runner's fake, which overrides only the cron path")
}

// RequestCancellation is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RequestCancellation(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.RequestCancellation is not implemented by the runner's fake, which overrides only the cron path")
}

// CheckCancellation is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CheckCancellation(context.Context, string) (bool, string, error) {
	panic("conformance runner: WorkflowStore.CheckCancellation is not implemented by the runner's fake, which overrides only the cron path")
}

// DeliverSignal is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) DeliverSignal(context.Context, string, string, string) error {
	panic("conformance runner: WorkflowStore.DeliverSignal is not implemented by the runner's fake, which overrides only the cron path")
}

// PollSignal is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) PollSignal(context.Context, string, string) (engine.SignalDelivery, bool, error) {
	panic("conformance runner: WorkflowStore.PollSignal is not implemented by the runner's fake, which overrides only the cron path")
}

// ConsumeSignal is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ConsumeSignal(context.Context, string, int64) error {
	panic("conformance runner: WorkflowStore.ConsumeSignal is not implemented by the runner's fake, which overrides only the cron path")
}

// PollCancellation is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) PollCancellation(context.Context, string) (bool, string, error) {
	panic("conformance runner: WorkflowStore.PollCancellation is not implemented by the runner's fake, which overrides only the cron path")
}

// StartNewRun is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) StartNewRun(context.Context, string, string, int, json.RawMessage, string, string, int) (string, bool, error) {
	panic("conformance runner: WorkflowStore.StartNewRun is not implemented by the runner's fake, which overrides only the cron path")
}

// StartChildWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) StartChildWorkflow(context.Context, string, string, string, int, string, int) (string, error) {
	panic("conformance runner: WorkflowStore.StartChildWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// StartChildWorkflowAtomic is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) StartChildWorkflowAtomic(context.Context, string, string, string, string, int, string, engine.EventRecord, int) (string, error) {
	panic("conformance runner: WorkflowStore.StartChildWorkflowAtomic is not implemented by the runner's fake, which overrides only the cron path")
}

// GetChildResult is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetChildResult(context.Context, string) (engine.ChildOutcome, error) {
	panic("conformance runner: WorkflowStore.GetChildResult is not implemented by the runner's fake, which overrides only the cron path")
}

// GetChildCompletedAtMs is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetChildCompletedAtMs(context.Context, string) (int64, bool, error) {
	panic("conformance runner: WorkflowStore.GetChildCompletedAtMs is not implemented by the runner's fake, which overrides only the cron path")
}

// ReapStaleInstances is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ReapStaleInstances(context.Context, time.Duration, int) (int, error) {
	panic("conformance runner: WorkflowStore.ReapStaleInstances is not implemented by the runner's fake, which overrides only the cron path")
}

// GetQueryState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetQueryState(context.Context, string, string) (string, error) {
	panic("conformance runner: WorkflowStore.GetQueryState is not implemented by the runner's fake, which overrides only the cron path")
}

// ListQueryState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ListQueryState(context.Context, string) (map[string]string, error) {
	panic("conformance runner: WorkflowStore.ListQueryState is not implemented by the runner's fake, which overrides only the cron path")
}

// ListWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ListWorkflows(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.ListWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// CountWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountWorkflows(context.Context, engine.WorkflowFilter) (int, error) {
	panic("conformance runner: WorkflowStore.CountWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// GetWorkflowByID is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetWorkflowByID(context.Context, string) (*engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.GetWorkflowByID is not implemented by the runner's fake, which overrides only the cron path")
}

// GetTerminalRun is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetTerminalRun(context.Context, string) (*engine.WorkflowInstance, error) {
	panic("conformance runner: WorkflowStore.GetTerminalRun is not implemented by the runner's fake, which overrides only the cron path")
}

// SetScheduleEnabled is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) SetScheduleEnabled(context.Context, string, bool) error {
	panic("conformance runner: WorkflowStore.SetScheduleEnabled is not implemented by the runner's fake, which overrides only the cron path")
}

// GetDueSchedules is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetDueSchedules(context.Context) ([]engine.Schedule, error) {
	panic("conformance runner: WorkflowStore.GetDueSchedules is not implemented by the runner's fake, which overrides only the cron path")
}

// ClaimDueSchedule is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClaimDueSchedule(context.Context, string, time.Time, time.Time, string) (bool, error) {
	panic("conformance runner: WorkflowStore.ClaimDueSchedule is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadWorkflowConfig is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadWorkflowConfig(context.Context, string, int) (int, error) {
	panic("conformance runner: WorkflowStore.LoadWorkflowConfig is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadDAGSpec is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadDAGSpec(context.Context, string, int) (json.RawMessage, error) {
	panic("conformance runner: WorkflowStore.LoadDAGSpec is not implemented by the runner's fake, which overrides only the cron path")
}

// TraceWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) TraceWorkflow(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.TraceWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// GetCompactionCandidates is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetCompactionCandidates(context.Context, int, int) ([]string, error) {
	panic("conformance runner: WorkflowStore.GetCompactionCandidates is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadCompactionState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadCompactionState(context.Context, string) (*engine.CompactionState, error) {
	panic("conformance runner: WorkflowStore.LoadCompactionState is not implemented by the runner's fake, which overrides only the cron path")
}

// CompactHistory is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CompactHistory(context.Context, string, []byte, int, int) error {
	panic("conformance runner: WorkflowStore.CompactHistory is not implemented by the runner's fake, which overrides only the cron path")
}

// CreatePromise is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CreatePromise(context.Context, string, string, string) error {
	panic("conformance runner: WorkflowStore.CreatePromise is not implemented by the runner's fake, which overrides only the cron path")
}

// ResolvePromise is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ResolvePromise(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.ResolvePromise is not implemented by the runner's fake, which overrides only the cron path")
}

// RejectPromise is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RejectPromise(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.RejectPromise is not implemented by the runner's fake, which overrides only the cron path")
}

// GetPromise is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetPromise(context.Context, string, string) (string, string, string, error) {
	panic("conformance runner: WorkflowStore.GetPromise is not implemented by the runner's fake, which overrides only the cron path")
}

// ListPromises is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ListPromises(context.Context, string) ([]engine.PromiseInfo, error) {
	panic("conformance runner: WorkflowStore.ListPromises is not implemented by the runner's fake, which overrides only the cron path")
}

// CreateUpdateRequest is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CreateUpdateRequest(context.Context, string, string, string, string) error {
	panic("conformance runner: WorkflowStore.CreateUpdateRequest is not implemented by the runner's fake, which overrides only the cron path")
}

// GetPendingUpdateRequests is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetPendingUpdateRequests(context.Context, string) ([]engine.UpdateRequestInfo, error) {
	panic("conformance runner: WorkflowStore.GetPendingUpdateRequests is not implemented by the runner's fake, which overrides only the cron path")
}

// CompleteUpdateRequest is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CompleteUpdateRequest(context.Context, string, string, string, string) error {
	panic("conformance runner: WorkflowStore.CompleteUpdateRequest is not implemented by the runner's fake, which overrides only the cron path")
}

// AcquireConcurrencyKey is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AcquireConcurrencyKey(context.Context, string, string, time.Duration) (bool, error) {
	panic("conformance runner: WorkflowStore.AcquireConcurrencyKey is not implemented by the runner's fake, which overrides only the cron path")
}

// ReleaseConcurrencyKey is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ReleaseConcurrencyKey(context.Context, string, string) (bool, error) {
	panic("conformance runner: WorkflowStore.ReleaseConcurrencyKey is not implemented by the runner's fake, which overrides only the cron path")
}

// ReleaseWorkflowConcurrencyKeys is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ReleaseWorkflowConcurrencyKeys(context.Context, string) error {
	panic("conformance runner: WorkflowStore.ReleaseWorkflowConcurrencyKeys is not implemented by the runner's fake, which overrides only the cron path")
}

// ReapExpiredConcurrencyKeys is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ReapExpiredConcurrencyKeys(context.Context) (int64, error) {
	panic("conformance runner: WorkflowStore.ReapExpiredConcurrencyKeys is not implemented by the runner's fake, which overrides only the cron path")
}

// UpdateStickyWorker is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) UpdateStickyWorker(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.UpdateStickyWorker is not implemented by the runner's fake, which overrides only the cron path")
}

// ClearStickyWorker is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClearStickyWorker(context.Context, string) error {
	panic("conformance runner: WorkflowStore.ClearStickyWorker is not implemented by the runner's fake, which overrides only the cron path")
}

// DeployWorkflowDef is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) DeployWorkflowDef(context.Context, *engine.WorkflowDef) error {
	panic("conformance runner: WorkflowStore.DeployWorkflowDef is not implemented by the runner's fake, which overrides only the cron path")
}

// ListWorkflowDefs is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ListWorkflowDefs(context.Context, string) ([]engine.WorkflowDef, error) {
	panic("conformance runner: WorkflowStore.ListWorkflowDefs is not implemented by the runner's fake, which overrides only the cron path")
}

// GetWorkflowDef is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetWorkflowDef(context.Context, string, int) (*engine.WorkflowDef, error) {
	panic("conformance runner: WorkflowStore.GetWorkflowDef is not implemented by the runner's fake, which overrides only the cron path")
}

// MarkVersionDeprecated is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) MarkVersionDeprecated(context.Context, string, int, bool) error {
	panic("conformance runner: WorkflowStore.MarkVersionDeprecated is not implemented by the runner's fake, which overrides only the cron path")
}

// PurgeWorkflowDef is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) PurgeWorkflowDef(context.Context, string, int) error {
	panic("conformance runner: WorkflowStore.PurgeWorkflowDef is not implemented by the runner's fake, which overrides only the cron path")
}

// CountActiveInstances is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountActiveInstances(context.Context, string, int) (int, error) {
	panic("conformance runner: WorkflowStore.CountActiveInstances is not implemented by the runner's fake, which overrides only the cron path")
}

// ResolveLatestVersion is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ResolveLatestVersion(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.ResolveLatestVersion is not implemented by the runner's fake, which overrides only the cron path")
}

// ValidateVersion is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ValidateVersion(context.Context, string, int) (bool, error) {
	panic("conformance runner: WorkflowStore.ValidateVersion is not implemented by the runner's fake, which overrides only the cron path")
}

// GetActiveInstanceCountsByVersion is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetActiveInstanceCountsByVersion(context.Context) (map[string]int, error) {
	panic("conformance runner: WorkflowStore.GetActiveInstanceCountsByVersion is not implemented by the runner's fake, which overrides only the cron path")
}

// RecordWorkflowMemorySample is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RecordWorkflowMemorySample(context.Context, string, int64) error {
	panic("conformance runner: WorkflowStore.RecordWorkflowMemorySample is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadMemoryEstimates is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadMemoryEstimates(context.Context) (map[string]float64, error) {
	panic("conformance runner: WorkflowStore.LoadMemoryEstimates is not implemented by the runner's fake, which overrides only the cron path")
}

// LoadMemoryStats is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) LoadMemoryStats(context.Context) ([]engine.WorkflowMemoryStats, error) {
	panic("conformance runner: WorkflowStore.LoadMemoryStats is not implemented by the runner's fake, which overrides only the cron path")
}

// QueueDepth is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) QueueDepth(context.Context) (int64, error) {
	panic("conformance runner: WorkflowStore.QueueDepth is not implemented by the runner's fake, which overrides only the cron path")
}

// CleanupMemorySamples is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CleanupMemorySamples(context.Context, int) (int64, error) {
	panic("conformance runner: WorkflowStore.CleanupMemorySamples is not implemented by the runner's fake, which overrides only the cron path")
}

// DeleteExpiredEvents is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) DeleteExpiredEvents(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.DeleteExpiredEvents is not implemented by the runner's fake, which overrides only the cron path")
}

// ClearExpiredCompactionState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ClearExpiredCompactionState(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.ClearExpiredCompactionState is not implemented by the runner's fake, which overrides only the cron path")
}

// ResolveTenantFromAPIKey is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ResolveTenantFromAPIKey(context.Context, []byte) (uuid.UUID, error) {
	panic("conformance runner: WorkflowStore.ResolveTenantFromAPIKey is not implemented by the runner's fake, which overrides only the cron path")
}

// TerminateWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) TerminateWorkflow(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.TerminateWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// CancelWorkflow is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CancelWorkflow(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.CancelWorkflow is not implemented by the runner's fake, which overrides only the cron path")
}

// DeleteDeadLetteredWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) DeleteDeadLetteredWorkflows(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.DeleteDeadLetteredWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// DeleteCompletedWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) DeleteCompletedWorkflows(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.DeleteCompletedWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// CountExpiredEvents is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountExpiredEvents(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.CountExpiredEvents is not implemented by the runner's fake, which overrides only the cron path")
}

// CountExpiredCompactionState is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountExpiredCompactionState(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.CountExpiredCompactionState is not implemented by the runner's fake, which overrides only the cron path")
}

// CountDeadLetteredWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountDeadLetteredWorkflows(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.CountDeadLetteredWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// CountCompletedWorkflows is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) CountCompletedWorkflows(context.Context, time.Time) (int64, error) {
	panic("conformance runner: WorkflowStore.CountCompletedWorkflows is not implemented by the runner's fake, which overrides only the cron path")
}

// StreamEventHistory is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) StreamEventHistory(context.Context, string, int) (<-chan engine.EventRecord, <-chan error) {
	panic("conformance runner: WorkflowStore.StreamEventHistory is not implemented by the runner's fake, which overrides only the cron path")
}

// GetChildCount is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetChildCount(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.GetChildCount is not implemented by the runner's fake, which overrides only the cron path")
}

// OriginalChildRunIDs is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) OriginalChildRunIDs(context.Context, string) ([]string, error) {
	panic("conformance runner: WorkflowStore.OriginalChildRunIDs is not implemented by the runner's fake, which overrides only the cron path")
}

// GetConcurrencyKeyCount is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetConcurrencyKeyCount(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.GetConcurrencyKeyCount is not implemented by the runner's fake, which overrides only the cron path")
}

// GetEventCount is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetEventCount(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.GetEventCount is not implemented by the runner's fake, which overrides only the cron path")
}

// GetAllowedSignalCallers is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetAllowedSignalCallers(context.Context, string) ([]string, error) {
	panic("conformance runner: WorkflowStore.GetAllowedSignalCallers is not implemented by the runner's fake, which overrides only the cron path")
}

// SetAllowedSignalCallers is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) SetAllowedSignalCallers(context.Context, string, []string) error {
	panic("conformance runner: WorkflowStore.SetAllowedSignalCallers is not implemented by the runner's fake, which overrides only the cron path")
}

// SetWorkflowTag is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) SetWorkflowTag(context.Context, string, int, string) error {
	panic("conformance runner: WorkflowStore.SetWorkflowTag is not implemented by the runner's fake, which overrides only the cron path")
}

// RemoveWorkflowTag is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RemoveWorkflowTag(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.RemoveWorkflowTag is not implemented by the runner's fake, which overrides only the cron path")
}

// GetWorkflowTag is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetWorkflowTag(context.Context, string, string) (int, error) {
	panic("conformance runner: WorkflowStore.GetWorkflowTag is not implemented by the runner's fake, which overrides only the cron path")
}

// GetWorkflowTags is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetWorkflowTags(context.Context, string) (map[string]int, error) {
	panic("conformance runner: WorkflowStore.GetWorkflowTags is not implemented by the runner's fake, which overrides only the cron path")
}

// SetRoutingRule is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) SetRoutingRule(context.Context, string, int, float64) error {
	panic("conformance runner: WorkflowStore.SetRoutingRule is not implemented by the runner's fake, which overrides only the cron path")
}

// RemoveRoutingRule is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) RemoveRoutingRule(context.Context, string, string) error {
	panic("conformance runner: WorkflowStore.RemoveRoutingRule is not implemented by the runner's fake, which overrides only the cron path")
}

// GetRoutingRules is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) GetRoutingRules(context.Context, string) ([]engine.RoutingRule, error) {
	panic("conformance runner: WorkflowStore.GetRoutingRules is not implemented by the runner's fake, which overrides only the cron path")
}

// PickVersionByRouting is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) PickVersionByRouting(context.Context, string) (int, error) {
	panic("conformance runner: WorkflowStore.PickVersionByRouting is not implemented by the runner's fake, which overrides only the cron path")
}

// ResolveVersionByTag is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) ResolveVersionByTag(context.Context, string, string) (int, error) {
	panic("conformance runner: WorkflowStore.ResolveVersionByTag is not implemented by the runner's fake, which overrides only the cron path")
}

// AdminForceComplete is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AdminForceComplete(context.Context, string, int64, string, string) error {
	panic("conformance runner: WorkflowStore.AdminForceComplete is not implemented by the runner's fake, which overrides only the cron path")
}

// AdminForceFail is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AdminForceFail(context.Context, string, int64, string, string, string) error {
	panic("conformance runner: WorkflowStore.AdminForceFail is not implemented by the runner's fake, which overrides only the cron path")
}

// AdminReReplay is not on the cron path; see the type comment for why it panics rather than returning a zero.
func (s *WorkflowStore) AdminReReplay(context.Context, string, int64, string) error {
	panic("conformance runner: WorkflowStore.AdminReReplay is not implemented by the runner's fake, which overrides only the cron path")
}
