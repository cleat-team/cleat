package main

import (
	"cmp"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/tenantctx"
	"github.com/cleat-team/cleat/migration"
	"github.com/cleat-team/cleat/monitoring/prometheus"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/wasm"
)

// ---------------------------------------------------------------------------
// WASM LRU cache
// ---------------------------------------------------------------------------

// wasmBlob is one distinct set of WASM bytes held by the cache, and how many
// entries hold it.
//
// digest is the SHA-256 of bytes AS THE WORKER COMPUTED IT, never a value the
// store reported. That is the safeguard on sharing: a blob is looked up by the
// hash of what the worker itself holds, so a corrupt row, or a digest column that
// disagrees with its bytes, can only ever produce an entry whose bytes are its
// own, and cannot place wrong bytes in front of another tenant's key. Whether the
// store AGREES with those bytes is a separate question, answered per entry by
// wasmLRUEntry.digest and checkedAt.
type wasmBlob struct {
	digest string
	bytes  []byte
	refs   int

	// capOnce guards the capability pre-flight's derived required set for these bytes (cleat#4946 slice 3c):
	// capIDs is the sorted required call.* ids and capReason a non-empty unmeasured reason. It is computed once per DISTINCT set of
	// bytes -- blobs are shared by content across tenants, so this is stronger than once per key -- and lives on the blob so its
	// lifetime is the bytes' lifetime, rather than a second map with its own eviction rules. sync.Once is the synchronization: the
	// claim path runs on many goroutines and wasmLRUCache.get hands the bytes out after releasing c.mu, so a field read "under the
	// mutex" is not possible without holding the lock across the parse. Only ever read through wasmLRUCache.requiredCallIDs.
	capOnce   sync.Once
	capIDs    []string
	capReason string
}

// wasmLRUEntry is stored in container/list for LRU ordering.
type wasmLRUEntry struct {
	key  string
	blob *wasmBlob
	// digest is the SHA-256 the store last agreed these bytes have, and
	// checkedAt is when. Both are zero for an entry put without them, which
	// loadWASM treats as "not yet verified" (cleat#3516). They belong to the
	// ENTRY, not the blob: two tenants holding one blob are revalidated against
	// their own rows.
	digest    string
	checkedAt time.Time
}

// wasmLRUCache is a bounded LRU cache for WASM byte slices keyed by
// "tenant/defName:version". Evicts LRU when entry count or total bytes exceeded.
//
// BYTES ARE SHARED BY CONTENT (cleat#3540). N tenants that installed one library
// version, or deployed identical bytes, are N entries over ONE blob, and the byte
// budget counts each distinct blob once. Before, each key held its own copy, so a
// library installed by 1000 tenants cost 1000 copies of up to ~19MB and the
// budget evicted real work to hold duplicates.
type wasmLRUCache struct {
	mu       sync.Mutex
	list     *list.List
	index    map[string]*list.Element
	blobs    map[string]*wasmBlob
	maxBytes int64
	maxEnts  int
}

func newWasmLRUCache(maxEntries, maxMB int) *wasmLRUCache {
	return &wasmLRUCache{
		list:     list.New(),
		index:    make(map[string]*list.Element),
		blobs:    make(map[string]*wasmBlob),
		maxEnts:  maxEntries,
		maxBytes: int64(maxMB) * 1024 * 1024,
	}
}

// wasmCacheKey is the one place the cache key "tenant/defName:version" is built. loadWASM and the capability pre-flight's blob lookup
// must agree exactly, or the pre-flight could read a blob interned under a different key -- so the format is spelled once.
func wasmCacheKey(cacheTenant, defName string, defVersion int) string {
	return cacheTenant + "/" + defName + ":" + strconv.Itoa(defVersion)
}

// requiredCallIDs returns the required call.* ids and the unmeasured reason for the module a claim just loaded, computing them once
// per distinct blob (cleat#4946 slice 3c).
//
// The blob pointer is read while c.mu is held, and only the pointer: putDigested rewrites e.blob under the same mutex on a force-replace
// (setup.go's adoptWASM/loadWASM remove+intern paths), so dereferencing it after the unlock would be a data race. Everything after the
// unlock is safe: wasmBlob.bytes is immutable once interned, and sync.Once gives the happens-before for capIDs/capReason. The
// derivation runs outside the lock on purpose -- holding c.mu across a parse would serialize every claim on the cache.
//
// The loaded bytes are compared with the blob's by IDENTITY (length plus the address of the first byte), not by content. loadWASM
// returns the blob's own slice on a hit and the slice it just interned on a miss, so identity holds; when it does not -- a concurrent
// force-replace between loadWASM returning and this lookup, or equal bytes interned from a different slice for another tenant -- the
// bytes in hand are derived directly and uncached. That is still correct, just not free, and it is O(1) where bytes.Equal over a 19 MB
// module would be a full memcmp on every claim, larger than the 108-790 ns parse the cache exists to avoid.
func (c *wasmLRUCache) requiredCallIDs(key string, wasmBytes []byte) ([]string, string) {
	var b *wasmBlob
	c.mu.Lock()
	if elem, ok := c.index[key]; ok {
		b = elem.Value.(*wasmLRUEntry).blob
	}
	c.mu.Unlock()

	if b != nil {
		sameBytes := len(b.bytes) == len(wasmBytes) &&
			(len(wasmBytes) == 0 || &b.bytes[0] == &wasmBytes[0])
		if sameBytes {
			b.capOnce.Do(func() { b.capIDs, b.capReason = deriveRequiredCallIDs(b.bytes) })
			return b.capIDs, b.capReason
		}
	}
	return deriveRequiredCallIDs(wasmBytes)
}

// deriveRequiredCallIDs is the seam the once-per-blob test swaps for a counter: the property that test pins is call FREQUENCY through
// the sync.Once, which a stub measures exactly and a production counter could not justify. The third value of requiredCallIDsFor is
// deliberately dropped: an err yields "nothing required, run it", the same verdict the unmeasured skip gives and the only one the
// wrapper's header permits a claim-path caller (it is unreachable in a running worker -- startup exits 1 if the registry does not load).
var deriveRequiredCallIDs = func(wasmBytes []byte) ([]string, string) {
	ids, reason, _ := requiredCallIDsFor(wasmBytes)
	return ids, reason
}

func (c *wasmLRUCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.index[key]; ok {
		c.list.MoveToFront(elem)
		return elem.Value.(*wasmLRUEntry).blob.bytes, true
	}
	return nil, false
}

// put stores data under key. It hashes data to find the blob that shares it, so
// every caller gets the sharing, at the cost of one SHA-256 on a miss.
func (c *wasmLRUCache) put(key string, data []byte) {
	c.putDigested(key, data, engine.WASMDigest(data))
}

// putDigested is put for a caller that has already hashed data. digest MUST be
// the SHA-256 of data computed by this process: it names the blob, and a digest
// that was merely reported by the store would let wrong bytes be shared. Both
// callers in this file (adoptWASM, and loadWASM's disk path, which compares the
// store's digest with engine.WASMDigest of the bytes before putting them) pass
// the worker's own hash.
func (c *wasmLRUCache) putDigested(key string, data []byte, digest string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.index[key]; ok {
		c.list.MoveToFront(elem)
		e := elem.Value.(*wasmLRUEntry)
		old := e.blob
		e.blob = c.internLocked(digest, data)
		c.releaseLocked(old)
		e.digest, e.checkedAt = "", time.Time{}
		return
	}
	// Room for the new entry. What it costs in bytes depends on whether its blob is
	// already held, and evicting can change that answer, so it is asked each time
	// round. The Len() > 0 guard is for an entry larger than the whole budget: with
	// nothing left to evict the loop could not make progress, and it is held anyway.
	for c.list.Len() > 0 && (c.list.Len() >= c.maxEnts || c.sizeBytesLocked()+c.costLocked(digest, len(data)) > c.maxBytes) {
		c.evictLocked()
	}
	blob := c.internLocked(digest, data)
	entry := &wasmLRUEntry{key: key, blob: blob}
	c.index[key] = c.list.PushFront(entry)
}

// costLocked is the bytes a new entry for (digest, n) adds to the budget: nothing
// if its blob is already held.
func (c *wasmLRUCache) costLocked(digest string, n int) int64 {
	if _, held := c.blobs[digest]; held {
		return 0
	}
	return int64(n)
}

// internLocked returns the blob for digest, creating it from data if no entry
// holds it, and counts one more holder.
func (c *wasmLRUCache) internLocked(digest string, data []byte) *wasmBlob {
	b, ok := c.blobs[digest]
	if !ok {
		b = &wasmBlob{digest: digest, bytes: data}
		c.blobs[digest] = b
	}
	b.refs++
	return b
}

// releaseLocked drops one holder, and the blob with the last of them.
func (c *wasmLRUCache) releaseLocked(b *wasmBlob) {
	b.refs--
	if b.refs <= 0 {
		delete(c.blobs, b.digest)
	}
}

// putVerified stores data with the digest the store agreed it had at `at`. digest
// must be the worker's own hash of data (see putDigested); the two call sites
// compare it with the store's before relying on it.
func (c *wasmLRUCache) putVerified(key string, data []byte, digest string, at time.Time) {
	c.putDigested(key, data, digest)
	c.markChecked(key, digest, at)
}

// markChecked records that the store held the bytes with this digest at `at`.
func (c *wasmLRUCache) markChecked(key, digest string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.index[key]; ok {
		e := elem.Value.(*wasmLRUEntry)
		e.digest, e.checkedAt = digest, at
	}
}

// verification returns what markChecked recorded for key, zero values if none.
func (c *wasmLRUCache) verification(key string) (digest string, checkedAt time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.index[key]; ok {
		e := elem.Value.(*wasmLRUEntry)
		return e.digest, e.checkedAt
	}
	return "", time.Time{}
}

// sizeBytesLocked is the bytes held, each distinct blob counted once.
func (c *wasmLRUCache) sizeBytesLocked() int64 {
	var total int64
	for _, b := range c.blobs {
		total += int64(len(b.bytes))
	}
	return total
}

// stats reports the cache's occupancy for cleat_wasm_cache_entries and
// cleat_wasm_cache_bytes (cleat#1317). Both gauges existed, were registered and
// described, and nothing ever called them -- so an operator sizing
// --wasm-cache-max-mb had no way to see what the cache actually held.
//
// Reuses sizeBytesLocked rather than tracking a running total, because a
// running total is a second source of truth for a number this already computes
// and would drift silently on any future eviction path that forgot to update
// it. The walk is over at most --wasm-cache-max-entries blobs, once per memory
// tick. Bytes are the DISTINCT bytes held, so entries can exceed what the bytes
// figure divided by a module's size would suggest: that gap is the sharing.
func (c *wasmLRUCache) stats() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.index), c.sizeBytesLocked()
}

func (c *wasmLRUCache) evictLocked() {
	if elem := c.list.Back(); elem != nil {
		entry := elem.Value.(*wasmLRUEntry)
		delete(c.index, entry.key)
		c.list.Remove(elem)
		c.releaseLocked(entry.blob)
	}
}

func (c *wasmLRUCache) remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.index[key]; ok {
		entry := elem.Value.(*wasmLRUEntry)
		delete(c.index, key)
		c.list.Remove(elem)
		c.releaseLocked(entry.blob)
	}
}

// ---------------------------------------------------------------------------
// Loop context
// ---------------------------------------------------------------------------

// loopContext holds a per-loop cancellation signal and a done channel used by
// restartLoop to synchronise replacement of a stale background goroutine.
type loopContext struct {
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// ---------------------------------------------------------------------------
// dbServiceCaller
// ---------------------------------------------------------------------------

// serviceGrantChecker answers "may this tenant call this service?".
//
// *engine.ServiceGrantStore is the production implementation; the interface
// exists so the call-path tests answer without a database, and so a store that
// fails the test if called can prove a path does not consult it. cleat#4515 S4.
type serviceGrantChecker interface {
	Granted(ctx context.Context, tenant, service string) (bool, error)
}

type fetchDialFunc func(context.Context, string, string) (net.Conn, error)

// dbServiceCaller implements engine.ServiceCaller for the worker.
type dbServiceCaller struct {
	store       engine.WorkflowStore
	workerID    string
	benchSvcURL string

	// serviceCallTimeout is the HTTP client Timeout every per-call client this
	// caller builds for a workflow-blocking request must use -- see
	// durableCallClientTimeout's doc comment (cleat#3279). Set once at
	// construction from the worker's own configured heartbeat
	// (durableCallClientTimeout(w.heartbeatInterval)), not read live: a
	// dbServiceCaller is built per workflow execution
	// (executeWorkflow), so there is no live value to track and no benefit to
	// re-deriving it per call.
	//
	// Zero in every test that constructs a bare &dbServiceCaller{} directly
	// (most of this package's tests), which makes http.Client{Timeout: 0}
	// -- unbounded, not zero-and-instant. That is correct for a test against
	// an httptest.Server that always responds promptly; nothing in this
	// package's test suite relies on these clients' Timeout value firing.
	serviceCallTimeout time.Duration

	// traceID is this run's W3C trace-id, propagated on guest-initiated
	// fetches so the callee joins the caller's trace. cleat#1596.
	//
	// A FIELD, not a context value, because this caller is already per-run:
	// it is constructed inside executeWorkflow alongside engine.WithTraceID,
	// from the same traceID. Reaching for context plumbing would add a second
	// way to answer a question this struct's lifetime already answers.
	traceID string

	// tenantID, runID and workflowName are the CALLER IDENTITY the worker puts
	// on every declared-service request (cleat#4515 S3, row 17): X-Cleat-Tenant,
	// X-Cleat-Run-Id and X-Cleat-Workflow. Like traceID they are FIELDS because
	// this caller is already per-run.
	//
	// NOT READ FROM THE CONTEXT, deliberately, and the reason is one of the
	// three callers: call/forwardToService and ReplayUnderOriginalKey are
	// tenant-scoped by the engine, but ResolveCall is called with the
	// un-scoped host-call context (engine/callintent.go). A ctx read would
	// silently omit X-Cleat-Tenant on exactly the caller row 17 requires it on.
	// The run IS the caller's context, and these three fields are it.
	//
	// runID is the workflow INSTANCE id (wf.ID), stable across replays, not the
	// per-execution run id; workflowName is the definition name (wf.DefName).
	// Both are recorded readings of a point the design leaves open (S-d).
	tenantID     string
	runID        string
	workflowName string

	// egress is the network policy for guest-initiated fetches. Nil means the
	// strict default, which is what production builds -- main.go never sets
	// this, and TestNoProductionCodeAllowsLoopbackEgress keeps it that way.
	// It is a field only so that tests pinning non-egress behaviour can reach
	// an httptest server. cleat#1565.
	egress *engine.EgressGuard

	// fetchDial is an optional final dial, after the workflow fetch guard checks policy.
	fetchDial fetchDialFunc

	// privateHosts is the operator's set of hosts permitted to be private
	// addresses, from --plugin-egress-allow-private. Never nil: the zero value
	// permits nothing.
	privateHosts *pluginPrivateHosts

	// egressAllow is the per-tenant allowlist source. Nil denies every
	// guest-initiated fetch, which is the correct behaviour for a worker
	// that was not given one: an absent policy is not permission.
	egressAllow *engine.TenantEgressStore

	// serviceGrants answers the per-tenant grant question for a service whose
	// declaration says grants: required. Nil fails CLOSED: a required service is
	// refused, never opened. An open service, and every legacy
	// --service-endpoints entry, never consults it. cleat#4515 S4.
	serviceGrants serviceGrantChecker

	// operatorEgress is the DEPLOYMENT's egress policy, from
	// --egress-allowlist. Nil or empty permits every public host -- the
	// operator layer defaults open where the tenant layer defaults closed,
	// because the floor sits underneath it. cleat#1565.
	operatorEgress *engine.HostAllowlist

	// serviceEndpoints maps a service name to its declaration (base URL, grants,
	// optional path template and operations list), from --service-endpoints and
	// --services-file merged. Empty means no service is registered and every named
	// call falls through to --bench-svc-url or to a permanent refusal.
	//
	// A MAP RATHER THAN A DB LOOKUP, deliberately, and this is the first half of
	// a two-step. A flag map removes the worker rebuild for a deployment whose
	// service set is fixed at boot, which is most of them, and costs no
	// migration, no cache and no per-call query. A tenant-scoped
	// service_endpoints table is the half that makes the set changeable without
	// a restart and different per tenant -- and it needs a cache, because this
	// sits on the call path.
	serviceEndpoints map[string]serviceDecl

	// ambiguityLookup maps "service.operation" to the lookup mapping
	// configured for it, from --ambiguity-lookup. Nil or empty means this
	// caller does not implement ResolveCall usefully -- see ResolveCall's own
	// doc comment -- and WithAmbiguityResolver is not wired at all in that
	// case (executeWorkflow), so an unconfigured deployment pays nothing.
	ambiguityLookup map[string]ambiguityLookupEntry

	// idempotencyKeyOps is the set of "service.operation" keys declared
	// --idempotency-key-ops, consulted by ReplayUnderOriginalKey. Disjoint
	// from ambiguityLookup's keys by boot-time validation (see
	// validateIdempotencyKeyOps). Nil or empty means this caller does not
	// implement IdempotencyKeyReplayer usefully, and
	// WithIdempotencyKeyReplayer is not wired at all in that case, same
	// reasoning as ambiguityLookup above.
	//
	// The retention bound (--idempotency-key-retention) is NOT duplicated
	// here: engine.execSession.replayUnderOriginalKey checks it BEFORE ever
	// calling ReplayUnderOriginalKey, so this caller never needs to know it.
	idempotencyKeyOps map[string]bool

	// secrets resolves ${secret:name} in a request on the way OUT to the
	// service, and the direction is the whole point.
	//
	// THE ORDERING IS WHAT KEEPS THE SECRET OUT OF THE HISTORY, exactly as it
	// does for plugins at withSecrets. engine/durablecalls.go calls
	// callService(..., requestJSON, ...) and then records `Request:
	// requestJSON` from the SAME variable; freshCallWithIntent writes its
	// intent row from that variable too, before dispatch. Because the
	// substitution happens in HERE -- past both of those -- neither the event
	// nor the intent can observe it: history keeps the reference the workflow
	// wrote.
	//
	// Move this any earlier -- into callService, into the host call, into the
	// guest -- and the recorded request becomes the plaintext credential. The
	// only thing standing between that and an operator reading it is
	// engine.Redact, a field-name heuristic that matches seven substrings and
	// returns non-JSON input untouched. That is a guess; this is a guarantee.
	secrets *engine.SecretStore

	// metrics records each declared-service attempt (cleat#4515 S5). Nil
	// records nothing: most tests build a bare &dbServiceCaller{}.
	metrics *prometheus.Metrics
	// logger receives the one Info line per declared-service attempt. Nil is
	// slog.Default(); a field so a test can read the line without swapping the
	// process-wide default.
	logger *slog.Logger
}

func (c *dbServiceCaller) log() *slog.Logger {
	if c.logger != nil {
		return c.logger
	}
	return slog.Default()
}

// serviceAttempt is how one declared-service HTTP attempt settled: the one
// outcome, and the response status when a response arrived (0 otherwise). The
// zero value is "not a declared-service attempt" and records nothing.
type serviceAttempt struct {
	outcome prometheus.ServiceCallOutcome
	status  int
}

func settled(o prometheus.ServiceCallOutcome, status int) serviceAttempt {
	return serviceAttempt{outcome: o, status: status}
}

// outcomeOfClassified maps a classified error to an outcome: permanent is
// permOutcome, anything else (transient, unclassified) is transOutcome.
func outcomeOfClassified(err error, permOutcome, transOutcome prometheus.ServiceCallOutcome) prometheus.ServiceCallOutcome {
	var ce *engine.CleatError
	if errors.As(err, &ce) && ce.Code == engine.ErrPermanent {
		return permOutcome
	}
	return transOutcome
}

// grantOutcome: a permanent requireGrant refusal is not_granted; a transient
// one (the grant store could not be read) is server_error, because an outage is
// not a policy answer.
func grantOutcome(err error) prometheus.ServiceCallOutcome {
	return outcomeOfClassified(err, prometheus.ServiceCallNotGranted, prometheus.ServiceCallServerError)
}

// statusErrorOutcome follows serviceStatusError's permanent/transient
// classification, not the raw status class: permanent is client_error, anything
// else server_error.
func statusErrorOutcome(err error) prometheus.ServiceCallOutcome {
	return outcomeOfClassified(err, prometheus.ServiceCallClientError, prometheus.ServiceCallServerError)
}

// transportOutcome classifies a failure to get a response (or to read it). An
// egress refusal is refused, because the worker refused and nothing reached the
// service; a deadline is timeout; everything else, caller cancellation
// included, is server_error, because the outcome set has no neutral value.
func transportOutcome(err error) prometheus.ServiceCallOutcome {
	var denied *engine.EgressDeniedError
	if errors.As(err, &denied) {
		return prometheus.ServiceCallRefused
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return prometheus.ServiceCallTimeout
	}
	return prometheus.ServiceCallServerError
}

// settleServiceCall records one declared-service attempt and writes its Info
// line: service, outcome, duration and status, and nothing the workflow or the
// service chose (no operation, body, header, key or secret).
func (c *dbServiceCaller) settleServiceCall(ctx context.Context, msg, service string, a serviceAttempt, d time.Duration) {
	if a.outcome == (prometheus.ServiceCallOutcome{}) {
		return
	}
	if c.metrics != nil {
		c.metrics.RecordServiceCall(ctx, service, a.outcome, d)
	}
	c.log().InfoContext(ctx, msg, "service", service, "outcome", a.outcome.String(),
		"duration_ms", d.Milliseconds(), "status", a.status)
}

func (c *dbServiceCaller) Call(ctx context.Context, service, operation, requestJSON string) (string, error) {
	return c.call(ctx, service, operation, requestJSON, "")
}

// CallWithIdempotencyKey implements engine.IdempotentCaller.
//
// The key is stable across every replay of the same logical step, so a service
// that honours it returns the original outcome instead of performing the work
// again after a crash. See engine/idempotency.go and IMPROVEMENT-PLAN §1.4
// phase B.
//
// NOTE (WS-2 -> WS-3): cmd/cleat-worker/ is WS-3's under
// WORKSTREAM.md's shared-files table. Added here because the engine-side mechanism is inert
// without a caller that implements it, and shipping a mechanism nothing calls is
// the exact shape of the §1.4 defect this phase exists to avoid. Additive: the
// existing Call is unchanged in behaviour and delegates to the same helper.
func (c *dbServiceCaller) CallWithIdempotencyKey(ctx context.Context, service, operation, requestJSON, idempotencyKey string) (string, error) {
	return c.call(ctx, service, operation, requestJSON, idempotencyKey)
}

// requireGrant refuses a call to a grants: required service the tenant has not
// been granted. cleat#4515 S4.
//
// PERMANENT for "no tenant" and "not granted" (neither can change without an
// operator or the workflow changing, so a retry spends a budget on a typo).
// TRANSIENT for a read failure: a database outage is not a grant decision, and
// the retry after it succeeds. An open service, and every legacy
// --service-endpoints entry, never consults the store.
//
// Called BEFORE resolveSecrets and before any dial in both callers, so a
// refused call resolves no secret and sends no request.
func (c *dbServiceCaller) requireGrant(ctx context.Context, d serviceDecl, service string) error {
	switch d.grants {
	case serviceGrantsOpen:
		return nil
	case serviceGrantsRequired:
		// The check below.
	default:
		// The zero value must not mean permission. No production path reaches
		// this -- parseServiceEndpoints sets "open", the file loader sets one of
		// the two modes, and the --bench-svc-url fall-through sets "open" -- so
		// this arm guards a future writer, not a deployment. It is a refusal
		// rather than a return nil because an unknown grants mode is not a mode
		// anybody decided.
		return engine.NewPermanentError("", "", fmt.Errorf(
			"service %q: grants mode %q is not one this worker applies", service, d.grants))
	}
	tid, ok := tenantctx.From(ctx) // ok, NOT uuid == uuid.Nil: the default tenant is ok=true
	if !ok {
		return engine.NewPermanentError("", "", fmt.Errorf(
			"service %q requires a grant and this call has no tenant", service))
	}
	if c.serviceGrants == nil {
		return engine.NewPermanentError("", "", fmt.Errorf(
			"service %q requires a grant but this worker has no service-grant store", service))
	}
	granted, err := c.serviceGrants.Granted(ctx, tid.String(), service)
	if err != nil {
		return engine.NewTransientError("", "", fmt.Errorf(
			"service %q: reading the tenant's service grants: %w", service, err))
	}
	if !granted {
		return engine.NewPermanentError("", "", fmt.Errorf(
			"tenant is not granted service %q", service))
	}
	return nil
}

func (c *dbServiceCaller) call(ctx context.Context, service, operation, requestJSON, idempotencyKey string) (string, error) {
	// A registered service is settled here, once per call, so the grant and
	// allowlist refusals below are counted as well as the dial. The engine calls
	// this once per attempt, so this is once per HTTP attempt. http.fetch and the
	// --bench-svc-url fall-through are not recorded: the guest chooses `service`
	// on those, and recording it would publish an unbounded label. cleat#4515 S5.
	if !(service == "http" && operation == "fetch") {
		if d, ok := c.serviceEndpoints[service]; ok {
			started := time.Now()
			body, att, err := c.callDeclared(ctx, d, service, operation, requestJSON, idempotencyKey)
			c.settleServiceCall(ctx, "declared service call", service, att, time.Since(started))
			return body, err
		}
	}
	requestJSON, err := c.resolveSecrets(ctx, service, operation, requestJSON)
	if err != nil {
		return "", err
	}
	if service == "http" && operation == "fetch" {
		return c.handleHTTPFetch(ctx, requestJSON, idempotencyKey)
	}
	if c.benchSvcURL != "" {
		body, _, err := c.forwardToService(ctx, serviceDecl{base: c.benchSvcURL, grants: serviceGrantsOpen, legacy: true}, service, operation, requestJSON, idempotencyKey)
		return body, err
	}
	// Names the way out, because "not configured" without it sends a reader to
	// look for a plugin they do not need to write.
	return "", engine.NewPermanentError("call", "", fmt.Errorf(
		"service %s.%s not configured: no endpoint registered. Register one with "+
			"--service-endpoints %s=https://your-service, or implement it as a plugin",
		service, operation, service))
}

// callDeclared runs a registered service's pre-dial refusals in their S1-S4
// order, then dials. Every return names its outcome; the first reached wins.
//
// THE OPERATIONS ALLOWLIST COMES BEFORE a tenant secret is substituted into a
// request that is then refused and before any dial. A registered endpoint wins
// over the --bench-svc-url catch-all. cleat#4515.
func (c *dbServiceCaller) callDeclared(ctx context.Context, d serviceDecl, service, operation, requestJSON, idempotencyKey string) (string, serviceAttempt, error) {
	// The GRANT comes first: an ungranted tenant learns nothing about the
	// service's operations list, and no secret is resolved for a call that is
	// going to be refused. cleat#4515 S4.
	if err := c.requireGrant(ctx, d, service); err != nil {
		return "", settled(grantOutcome(err), 0), err
	}
	if err := d.permits(service, operation); err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), err
	}
	// Row 18. BEFORE resolveSecrets, so a name the allowlist refuses is never
	// resolved, never put into the request and never dialled.
	if err := d.permitsSecrets(service, operation, requestJSON); err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), err
	}
	requestJSON, err := c.resolveSecrets(ctx, service, operation, requestJSON)
	if err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), err
	}
	return c.forwardToService(ctx, d, service, operation, requestJSON, idempotencyKey)
}

// resolveSecrets substitutes ${secret:name} in a request on its way to the
// service, and is the ONE funnel both entry points already share -- Call and
// CallWithIdempotencyKey both delegate to call, so a single resolution here
// covers the plain path, the idempotency-key path, and (because callService
// and freshCallWithIntent both dispatch through engine.ServiceCaller) the
// write-ahead-intent path as well.
//
// DONE HERE RATHER THAN IN A DECORATOR, and that is not a style preference.
// engine.IdempotentCaller EMBEDS engine.ServiceCaller, and
// engine/idempotency.go type-asserts `s.engine.caller.(IdempotentCaller)` to
// decide whether to forward an idempotency key at all. A wrapper implementing
// only Call would fail that assertion silently: every call would keep working,
// keys would stop being forwarded, and exactly-once would quietly degrade to
// at-least-once with nothing red anywhere. Resolving inside the existing type
// cannot make that mistake.
//
// A tenantless context passes through rather than guessing. This mirrors
// withSecrets: one worker serves many tenants, a reference cannot be resolved
// against "some default tenant", and letting the literal text reach the service
// fails loudly at the far end instead of silently sending another tenant's
// credential.
//
// A reference naming a secret the tenant does not have is PERMANENT, not
// retryable. ResolveSecretRefs already refuses to substitute empty for a
// missing name; retrying cannot create the secret, and a retry budget spent on
// a typo is a worse diagnostic than one clear failure.
func (c *dbServiceCaller) resolveSecrets(ctx context.Context, service, operation, requestJSON string) (string, error) {
	if c.secrets == nil {
		return requestJSON, nil
	}
	tid, ok := tenantctx.From(ctx)
	if !ok {
		return requestJSON, nil
	}
	resolved, err := engine.ResolveSecretRefs(ctx, c.secrets, tid.String(), requestJSON)
	if err != nil {
		return "", engine.NewPermanentError(service+"."+operation, "", err)
	}
	return resolved, nil
}

// applyServiceHeaders sets the operator credential (when the declaration has
// one) and the three caller-identity headers on a request that is about to be
// dialled. It is the ONE function all three callers use -- forwardToService,
// ResolveCall and ReplayUnderOriginalKey -- so a change to the identity set
// covers all three rather than one (design section 5).
//
// SET, NEVER ADDED (row 17: "overwriting any other value"). An empty identity
// value DELETES its header -- req.Header.Del(name) -- rather than skipping it:
// the worker builds the request itself so today nothing is pre-set, but "omit"
// must mean "absent from the wire" and not "leave whatever was there", or a
// future caller that clones a request would send a forged identity.
//
// A value holding a control byte is refused PERMANENTLY, BEFORE the dial. A
// header value that fails validation inside client.Do is wrapped TRANSIENT by
// forwardToService and retried, which is a loop; refusing here is the one
// refusal that cannot loop. The wrap carries no Op or WorkflowID so the message
// is passed through unchanged (CleatError.Error's classification-only case).
func (c *dbServiceCaller) applyServiceHeaders(req *http.Request, d serviceDecl) error {
	if d.credentialHeader != "" {
		if err := checkServiceHeaderValue("the operator credential", d.credential); err != nil {
			return engine.NewPermanentError("", "", err)
		}
		req.Header.Set(d.credentialHeader, d.credential)
	}
	for _, h := range []struct{ name, value string }{
		{"X-Cleat-Tenant", c.tenantID},
		{"X-Cleat-Run-Id", c.runID},
		{"X-Cleat-Workflow", c.workflowName},
	} {
		if h.value == "" {
			req.Header.Del(h.name)
			continue
		}
		if err := checkServiceHeaderValue(h.name, h.value); err != nil {
			return engine.NewPermanentError("", "", err)
		}
		req.Header.Set(h.name, h.value)
	}
	return nil
}

// checkServiceHeaderValue refuses a value holding a control byte. It names the
// header (or what the value is), never the value: an identity value is
// workflow data and a credential is a secret, and a boot/call error is logged.
func checkServiceHeaderValue(what, v string) error {
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return fmt.Errorf("%s holds a control byte (0x%02x) at offset %d; a header value may not", what, v[i], i)
		}
	}
	return nil
}

// refuseDotSegments refuses a service or operation name that is exactly "."
// or "..": interpolated into {base}/call/{service}/{operation} it is a path
// dot-segment, which a server may resolve one level up on the operator's own
// host. validServiceName ([a-zA-Z0-9._-]+) admits both, and url.PathEscape
// changes neither (every admitted character is unreserved, RFC 3986), so this
// is the bound and the escape is not. Dots inside a name ("a.b", "...", "..x")
// stay allowed. Permanent: the same name is refused next time. cleat#4515.
func refuseDotSegments(service, operation string) error {
	for _, n := range [...]string{service, operation} {
		if n == "." || n == ".." {
			return engine.NewPermanentError(service+"."+operation, "", fmt.Errorf(
				"service %q operation %q: a name that is exactly %q is a path dot-segment and is refused before dialling",
				service, operation, n))
		}
	}
	return nil
}

// forwardToService POSTs a durable call to a registered service.
//
// WHAT IT TAKES FOR A RESULT (cleat#4515): 200, 201, 203 and 204 return the
// body (an empty 204 returns the JSON literal null, so a typed call
// unmarshals into a zero value); a success body over serviceResponseMaxBytes,
// a 3xx (never followed), 202 and every other 2xx are PERMANENT errors; a name
// that is exactly "." or ".." is refused before dialling; every other status
// goes to serviceStatusError, whose classification is unchanged.
//
// TAKES THE BASE URL RATHER THAN READING c.benchSvcURL, which is the whole of
// the change that turns a benchmarking hook into an extension point. Everything
// else here was already right for the job: the conventional route, the trace
// header, the idempotency key, and an error classification that decides whether
// the engine retries.
func (c *dbServiceCaller) forwardToService(ctx context.Context, d serviceDecl, service, operation, requestJSON, idempotencyKey string) (string, serviceAttempt, error) {
	if err := refuseDotSegments(service, operation); err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), err
	}
	target := d.requestURL(service, operation)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(requestJSON))
	if err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), engine.NewPermanentError(service+"."+operation, "", fmt.Errorf("create request: %w", err))
	}
	plugin.SetTraceparent(req, c.traceID)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		// The conventional header name, as used by Stripe and others. A service
		// that does not recognise it ignores it, so this is safe to always send.
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	// The operator credential and the three caller-identity headers (S3). A
	// refusal here is PERMANENT and happens before the dial.
	if err := c.applyServiceHeaders(req, d); err != nil {
		return "", settled(prometheus.ServiceCallRefused, 0), err
	}
	// GUARDED, AND PER CALL RATHER THAN POOLED, which reverses the trade this
	// used to make. It held a package-level http.Client with a bare
	// &http.Transport{} and connection pooling, on the reasoning that a client
	// per call exhausts ephemeral ports under load. That is true, and it bought
	// the speed by skipping the egress floor entirely: the one forwarder that
	// reaches an operator-named service was the one outbound path in the worker
	// that could dial loopback, RFC1918 or 169.254.169.254.
	//
	// POOLING AND A PER-TENANT POLICY ARE NOT COMPOSABLE THE OBVIOUS WAY, which
	// is why handleHTTPFetch builds its client per call too and why copying that
	// is the fix rather than adding a guarded dialer to the shared client.
	// EgressGuard checks at DIAL. net/http keys idle connections by scheme, host
	// and proxy -- not by tenant -- so a connection opened for tenant A and
	// reused for tenant B never dials again, and B's allowlist is never
	// consulted. A shared pool with a guarded dialer would be guarded only for
	// whichever tenant happened to open the connection.
	//
	// The cost is one handshake per call on a path that today carries
	// --bench-svc-url only. If this forwarder becomes the way a workflow reaches
	// a registered service -- the "no endpoint registered" error below is
	// written as though it will -- this becomes a hot path and the answer is a
	// pool PER TENANT, not a shared one.
	client := &http.Client{
		// The smaller of the per-service timeout and the reclaim-derived
		// global -- see serviceCallTimeoutFor. A declaration without the field
		// is byte-for-byte today's behaviour.
		Timeout: c.serviceCallTimeoutFor(d),
		// NOT FOLLOWED. The service chose the redirect target and the operator
		// did not, and on 307/308 net/http would re-send the method, the body,
		// Idempotency-Key and traceparent to it.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		// THE ENDPOINT IN HAND, not c.benchSvcURL. This forwarder now serves
		// every registered service, so exempting the bench URL would grant a
		// host this call is not dialling and refuse the one it is: every
		// --service-endpoints destination on a private address would be denied,
		// which is most of them -- a sidecar on loopback, or a cluster-internal
		// name, which is RFC1918 by construction.
		//
		// declaredServiceEgressGuard narrows a file entry's exemption per range
		// class; a legacy entry keeps operatorServiceEgressGuard's class-blind
		// behaviour.
		Transport: &http.Transport{
			DialContext:     c.declaredServiceEgressGuard(ctx, d).DialContext,
			TLSClientConfig: tlsConfigFor(d),
		},
	}
	t0 := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return "", settled(transportOutcome(err), 0), engine.NewTransientError(service+"."+operation, "", err)
	}
	defer resp.Body.Close()
	limit := d.responseLimit()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return "", settled(transportOutcome(err), resp.StatusCode), engine.NewTransientError(service+"."+operation, "", fmt.Errorf("read response: %w", err))
	}
	op := service + "." + operation
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		// Permanent. Names the status and the word redirect; Location is NOT
		// copied, because the service chose it and this text is written into
		// history.
		return "", settled(prometheus.ServiceCallRedirect, resp.StatusCode), engine.NewPermanentError(op, "", fmt.Errorf(
			"service %s.%s answered %d, a redirect; a registered service call does not follow redirects",
			service, operation, resp.StatusCode))
	case resp.StatusCode == http.StatusOK, resp.StatusCode == http.StatusCreated,
		resp.StatusCode == http.StatusNonAuthoritativeInfo, resp.StatusCode == http.StatusNoContent:
		if int64(len(body)) > limit {
			return "", settled(prometheus.ServiceCallOversize, resp.StatusCode), engine.NewPermanentError(op, "", fmt.Errorf(
				"response body from service %s.%s is larger than the %d-byte cap", service, operation, limit))
		}
		if resp.StatusCode == http.StatusNoContent && len(body) == 0 {
			body = []byte("null") // a typed call unmarshals this into its zero value; "" fails to
		}
		slog.Debug("BENCH-SVC-CALL", "duration_ms", time.Since(t0).Milliseconds(), "body_bytes", len(body))
		return string(body), settled(prometheus.ServiceCallOK, resp.StatusCode), nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		// 202 is "accepted", not a result; 205, 206, 207... are not a final result either.
		return "", settled(prometheus.ServiceCallClientError, resp.StatusCode), engine.NewPermanentError(op, "", fmt.Errorf(
			"service %s.%s answered %d, which is not a result: a durable call takes 200, 201, 203 or 204",
			service, operation, resp.StatusCode))
	default:
		if int64(len(body)) > limit {
			body = body[:int(limit)] // an error status keeps the cut it always had
		}
		serr := serviceStatusError(resp.StatusCode, body)
		return "", settled(statusErrorOutcome(serr), resp.StatusCode), serr
	}
}

// ResolveCall implements engine.AmbiguityResolver. cleat#1984.
//
// It answers only for an operation named in --ambiguity-lookup; everything
// else returns AmbiguityCannotSay, exactly as no resolver being configured at
// all does, which is deliberate -- a resolver that answers about operations
// nobody declared a lookup for would be guessing.
//
// The lookup operation is called the same way forwardToService calls an
// ordinary operation -- same URL convention, same Idempotency-Key, same
// egress-guarded per-call client -- because it IS one: a service that can
// answer "what happened to idempotency key X" implements that as another
// route on itself, under the SAME service a workflow's own call reached. This
// is a sibling of forwardToService rather than a reuse of it because
// forwardToService collapses every status outside its success set into one
// classified error, and the contract here is the status code itself (see the table below), not a
// retry/non-retry classification of it.
//
// | status | outcome |
// |---|---|
// | 200 | AmbiguityResolved, response = body |
// | 404 | AmbiguityNotSent -- the service has no record; never arrived |
// | anything else, including a transport error or timeout | AmbiguityCannotSay |
//
// A 3xx is not followed (cleat#4515) and reaches "anything else": a redirect
// to a host that answers 404 is not "not sent" from a host never sent the call.
func (c *dbServiceCaller) ResolveCall(ctx context.Context, service, operation, idempotencyKey string) (string, engine.AmbiguityOutcome, error) {
	e, ok := c.ambiguityLookup[service+"."+operation]
	if !ok {
		return "", engine.AmbiguityCannotSay, nil
	}
	d, ok := c.serviceEndpoints[service]
	if !ok {
		// Configured for a service this worker has no endpoint for at all --
		// not reachable if --ambiguity-lookup and --service-endpoints are
		// validated together at boot, but ResolveCall itself does not trust
		// that validation ran (a future caller might construct this struct
		// directly), so it degrades to "cannot say" rather than panicking on
		// a zero declaration.
		return "", engine.AmbiguityCannotSay, fmt.Errorf("ambiguity lookup for %s.%s: no endpoint registered for service %q",
			service, operation, service)
	}

	// Bounded by operations: at call time as well as at boot, because this
	// method does not trust that boot validation ran.
	if err := d.permits(service, e.LookupOperation); err != nil {
		return "", engine.AmbiguityCannotSay, err
	}

	target := d.requestURL(service, e.LookupOperation)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader("{}"))
	if err != nil {
		return "", engine.AmbiguityCannotSay, fmt.Errorf("ambiguity lookup for %s.%s: create request: %w", service, operation, err)
	}
	plugin.SetTraceparent(req, c.traceID)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	// The operator credential and the caller identity, the same helper the
	// other two callers use (S3, row 17). A refusal is "cannot say" with
	// nothing dispatched, the protocol's existing safe answer.
	if err := c.applyServiceHeaders(req, d); err != nil {
		return "", engine.AmbiguityCannotSay, err
	}
	// Same per-call, egress-guarded client as forwardToService -- see that
	// method's comment for why this is not pooled, and
	// durableCallClientTimeout's doc for why the timeout is derived rather
	// than its own literal.
	client := &http.Client{
		Timeout:       c.serviceCallTimeoutFor(d),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:     c.declaredServiceEgressGuard(ctx, d).DialContext,
			TLSClientConfig: tlsConfigFor(d),
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		// A transport failure answers nothing about the call's outcome --
		// cannot say, not an error the caller must propagate. See
		// AmbiguityResolver.ResolveCall's own doc comment on why an error
		// here is not fatal: it leaves the ambiguity exactly as it was.
		return "", engine.AmbiguityCannotSay, fmt.Errorf("ambiguity lookup for %s.%s: %w", service, operation, err)
	}
	defer resp.Body.Close()
	// The per-service limit, like the call and the replay: a lookup to a
	// service capped at 4 KiB should not read 1 MiB. Still a SILENT cut --
	// the lookup records the cut body as resolved, which is unchanged.
	body, err := io.ReadAll(io.LimitReader(resp.Body, d.responseLimit()))
	if err != nil {
		return "", engine.AmbiguityCannotSay, fmt.Errorf("ambiguity lookup for %s.%s: read response: %w", service, operation, err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return string(body), engine.AmbiguityResolved, nil
	case http.StatusNotFound:
		return "", engine.AmbiguityNotSent, nil
	default:
		return "", engine.AmbiguityCannotSay, nil
	}
}

// ReplayUnderOriginalKey implements engine.IdempotencyKeyReplayer. cleat#2897,
// decision (c) on cleat#1984.
//
// It answers only for an operation named in --idempotency-key-ops; everything
// else returns IdempotencyReplayCannotSay, the same "not configured for this"
// default ResolveCall uses above.
//
// SAME URL, SAME REQUEST, DIFFERENT KEY-BEARING HEADER VALUE -- unlike
// ResolveCall, which asks a SEPARATE lookup operation. This re-issues
// service.operation itself, exactly the route forwardToService uses for an
// ordinary call, with the SAME idempotency key the original (now-ambiguous)
// attempt sent. A service that honours the key returns the original outcome
// from its own key table; that IS the mechanism, so there is no second
// operation to name in configuration the way --ambiguity-lookup needs one.
//
// Reading the status directly, like ResolveCall, rather than through
// forwardToService's classified error: the contract here is the status code
// itself (see the table below), and forwardToService's serviceStatusError
// would collapse 409 into "permanent" (see its own statusSaysPermanent,
// which does not exempt 409) -- an ordinary call response and this one mean
// different things by the same status.
//
// | status | outcome |
// |---|---|
// | 200, 201, 203, 204 | IdempotencyReplayResolved, response = body (an empty 204 is "null", as forwardToService returns it; a body over serviceResponseMaxBytes is CannotSay, not a cut Resolved) |
// | 409 | IdempotencyReplayRetryLater -- a request under this key is still being processed (Stripe's documented meaning for a concurrent same-key request) |
// | anything else -- 202, a 3xx (not followed), a 4xx other than 409 (e.g. a cached 402), 5xx, a transport error, or a timeout | IdempotencyReplayCannotSay |
//
// A service or operation named exactly "." or ".." is refused (CannotSay with
// a permanent error) for a CONFIGURED operation, before any secret is resolved
// and before dialling. An unconfigured operation still returns CannotSay with
// a nil error, as above.
func (c *dbServiceCaller) ReplayUnderOriginalKey(ctx context.Context, service, operation, requestJSON, idempotencyKey string) (string, engine.IdempotencyReplayOutcome, error) {
	if !c.idempotencyKeyOps[service+"."+operation] {
		return "", engine.IdempotencyReplayCannotSay, nil
	}
	d, ok := c.serviceEndpoints[service]
	if !ok {
		// Not reachable if --idempotency-key-ops and --service-endpoints are
		// validated together at boot, but this method does not trust that
		// validation ran, same reasoning as ResolveCall's identical guard.
		return "", engine.IdempotencyReplayCannotSay, fmt.Errorf("idempotency-key replay for %s.%s: no endpoint registered for service %q",
			service, operation, service)
	}

	// A replay is an HTTP attempt of the same call, so it settles like one
	// (cleat#4515 S5): att is set before each return below and recorded when the
	// method exits. The two returns above set none, so they record nothing:
	// neither is an attempt at a declared service. ResolveCall is not recorded:
	// it dials the operator's fixed lookup operation, a question about a call.
	// The client stays in this method, not a helper, because
	// TestDurableCallClientSitesDeriveTheirTimeoutRatherThanHardcodingOne reads it here.
	var att serviceAttempt
	started := time.Now()
	defer func() {
		c.settleServiceCall(ctx, "declared service replay", service, att, time.Since(started))
	}()

	// The grant is checked BEFORE any secret is resolved and before any dial,
	// like the first dispatch. A refusal here leaves the call [AMBIGUOUS] --
	// IdempotencyReplayCannotSay with the error -- until the operator re-grants
	// or resolves it. cleat#4515 S4, design section 4.
	if err := c.requireGrant(ctx, d, service); err != nil {
		att = settled(grantOutcome(err), 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}

	if err := refuseDotSegments(service, operation); err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}
	// An operation outside the declared list is "cannot say" with that error,
	// before any secret is resolved and before any dial.
	if err := d.permits(service, operation); err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}
	// Row 18 applies to the replay too: it re-sends the same body, so an
	// allowlist that covered only the first dispatch could be walked around by
	// replaying. Checked before resolveSecrets, so a refused name is never
	// resolved or sent.
	if err := d.permitsSecrets(service, operation, requestJSON); err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}

	// requestJSON is the ORIGINAL request the workflow wrote, which may
	// carry a ${secret:name} reference exactly like a first dispatch does
	// (call()/resolveSecrets above). Unlike ResolveCall's lookup operation,
	// which sends a fixed "{}" body and never touches this, a replay sends
	// requestJSON itself, so it needs the same substitution or the service
	// receives the literal, unresolved reference text (cleat#2911 G1). A
	// resolution failure is CannotSay with nothing dispatched -- the same
	// contract resolveSecrets's own doc comment states for call().
	requestJSON, err := c.resolveSecrets(ctx, service, operation, requestJSON)
	if err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}

	target := d.requestURL(service, operation)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(requestJSON))
	if err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, fmt.Errorf("idempotency-key replay for %s.%s: create request: %w", service, operation, err)
	}
	plugin.SetTraceparent(req, c.traceID)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	// The operator credential and the caller identity (S3, row 17), via the
	// same helper as the other two callers. A refusal is "cannot say".
	if err := c.applyServiceHeaders(req, d); err != nil {
		att = settled(prometheus.ServiceCallRefused, 0)
		return "", engine.IdempotencyReplayCannotSay, err
	}
	// Same per-call, egress-guarded client as forwardToService and
	// ResolveCall -- see forwardToService's comment for why this is not
	// pooled, and durableCallClientTimeout's doc for why the timeout is
	// derived rather than its own literal.
	client := &http.Client{
		Timeout:       c.serviceCallTimeoutFor(d),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext:     c.declaredServiceEgressGuard(ctx, d).DialContext,
			TLSClientConfig: tlsConfigFor(d),
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		// A transport failure answers nothing about the call's outcome --
		// cannot say, not an error the caller must propagate. Same reasoning
		// as ResolveCall's identical branch.
		att = settled(transportOutcome(err), 0)
		return "", engine.IdempotencyReplayCannotSay, fmt.Errorf("idempotency-key replay for %s.%s: %w", service, operation, err)
	}
	defer resp.Body.Close()
	limit := d.responseLimit()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		att = settled(transportOutcome(err), resp.StatusCode)
		return "", engine.IdempotencyReplayCannotSay, fmt.Errorf("idempotency-key replay for %s.%s: read response: %w", service, operation, err)
	}
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		att = settled(prometheus.ServiceCallRedirect, resp.StatusCode)
		return "", engine.IdempotencyReplayCannotSay, nil
	case resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated ||
		resp.StatusCode == http.StatusNonAuthoritativeInfo || resp.StatusCode == http.StatusNoContent:
		if int64(len(body)) > limit {
			att = settled(prometheus.ServiceCallOversize, resp.StatusCode)
			return "", engine.IdempotencyReplayCannotSay, fmt.Errorf(
				"idempotency-key replay for %s.%s: response body is larger than the %d-byte cap", service, operation, limit)
		}
		if resp.StatusCode == http.StatusNoContent && len(body) == 0 {
			body = []byte("null")
		}
		att = settled(prometheus.ServiceCallOK, resp.StatusCode)
		return string(body), engine.IdempotencyReplayResolved, nil
	case resp.StatusCode == http.StatusConflict:
		att = settled(prometheus.ServiceCallClientError, resp.StatusCode)
		return "", engine.IdempotencyReplayRetryLater, nil
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		// Same as the first dispatch: 202, 205 ... are not a result (permanent).
		att = settled(prometheus.ServiceCallClientError, resp.StatusCode)
		return "", engine.IdempotencyReplayCannotSay, nil
	default:
		// A pure classification call; its error is discarded, the replay answers CannotSay.
		att = settled(statusErrorOutcome(serviceStatusError(resp.StatusCode, body)), resp.StatusCode)
		return "", engine.IdempotencyReplayCannotSay, nil
	}
}

// serviceStatusError turns a status outside forwardToService's success set and
// outside 2xx and 3xx (those are decided there, cleat#4515) into a classified
// error, preferring what the service SAID over what its status implies.
//
// TWO CHANNELS, IN ORDER.
//
// If the body is the structured error contract -- a JSON object with a
// non-empty "code" -- the service has described its own failure, and this
// keeps that description intact: the code a workflow's non-retryable
// declarations match, a correlation id linking to the callee's logs, and the
// service's own statement about whether retrying is worth anything. A stated
// "retryable" wins over the status, because a service knows things a status
// code cannot express -- a 500 that is genuinely permanent, a 400 that will
// succeed once a dependency catches up.
//
// Otherwise the status decides, exactly as before: 4xx means the service
// understood the request and rejected it, so sending the same bytes again
// produces the same rejection; 408 and 429 are the documented exceptions,
// explicit invitations to try again; everything else, including every 5xx,
// stays retryable. That path is what every service not speaking this contract
// gets, and it is unchanged.
//
// THE CLASSIFICATION IS DECIDED HERE AND NOWHERE ELSE. ServiceError
// deliberately does not implement RetryableError, so there is no second
// answer for errors.As to find first depending on unwrap order.
//
// WHAT IS NOT CARRIED YET: a diagnostic tier. A service's internal detail is
// useful to a caller inside the same trust boundary and must not leave it, and
// cleat cannot tell those apart until exposure classes exist. Until then this
// carries only the part that is contract.
func serviceStatusError(status int, body []byte) error {
	statusSaysPermanent := status >= 400 && status < 500 &&
		status != http.StatusRequestTimeout && status != http.StatusTooManyRequests

	if se := engine.ParseServiceError(body, status); se != nil {
		permanent := statusSaysPermanent
		if stated, retryable := se.RetryableFromService(); stated {
			permanent = !retryable
		}
		if permanent {
			return engine.NewPermanentError("service", "", se)
		}
		return engine.NewTransientError("service", "", se)
	}

	err := fmt.Errorf("%s", string(body))
	if statusSaysPermanent {
		return engine.NewPermanentError("service", "", err)
	}
	return engine.NewTransientError("service", "", err)
}

// egressGuard is the policy this caller enforces for one request.
//
// Built per call rather than once, because the allowlist is PER TENANT and the
// tenant comes from the context of the workflow being executed --
// engine.execSession.callService scopes it (cleat#1565).
func (c *dbServiceCaller) egressGuard(ctx context.Context) *engine.EgressGuard {
	if c.egress != nil {
		return c.egress // a test supplied one
	}
	g := &engine.EgressGuard{OperatorAllows: operatorAllowFunc(c.operatorEgress), Dial: c.fetchDial}
	if c.egressAllow == nil {
		// No allowlist source configured: AllowHost stays nil and the guard
		// denies. Deliberately not a nil-check that opens the gate.
		return g
	}
	tid, ok := auth.TenantIDFromContext(ctx)
	if !ok {
		return g // no tenant, so no list, so nothing is permitted
	}
	tenant := tid.String()
	g.AllowHost = func(ctx context.Context, host string) (bool, error) {
		list, err := c.egressAllow.For(ctx, tenant)
		if err != nil {
			// An error is NOT a grant. Returned rather than swallowed so the
			// refusal says "could not read the allowlist" instead of "not on
			// the allowlist", which would send someone to edit a list that is
			// not the problem.
			return false, err
		}
		return list.Permits(host), nil
	}
	return g
}

// httpFetchMaxBody is the response-body cap on the DurableCall("http", "fetch")
// path, which has always been 1 MiB and which truncates silently. cleat_fetch
// takes its own cap (--workflow-fetch-max-response-bytes) and refuses an
// oversized body instead.
const httpFetchMaxBody = 1 << 20

// serviceResponseMaxBytes is the DEFAULT response-body cap for a call to a
// registered service -- what a declaration without max_response_bytes gets. A
// declaration with the field uses its own value (serviceDecl.responseLimit) in
// all three readers. forwardToService and ReplayUnderOriginalKey read one byte
// past the cap, so "exactly the cap" and "more than the cap" can be told apart,
// as guardedFetch does, and refuse a success body over it. ResolveCall still
// cuts its lookup's body SILENTLY and records the cut body as resolved -- now
// at the per-service limit, not only this default
// (TestResolveCall_BodyIsLimited pins the silent cut on a default-limit decl).
const serviceResponseMaxBytes = 1 << 20

// serviceCallTimeoutFor returns the client timeout for one declared service:
// the smaller of the per-service timeout and the reclaim-derived global.
//
// NOT min(d.timeout, c.serviceCallTimeout), because zero means "unset" on both
// sides, and min(0, global) is 0 -- which http.Client reads as NO timeout,
// disabling the very bound this exists to impose. A zero decl timeout is the
// global, exactly as today; a zero global (a bare test caller) yields the
// decl's own timeout when set, else stays zero.
//
// The loader refuses timeout <= 0, so a negative value cannot arrive from a
// file; the > 0 guard is for hand-built declarations, which bypass the loader.
func (c *dbServiceCaller) serviceCallTimeoutFor(d serviceDecl) time.Duration {
	t := c.serviceCallTimeout
	if d.timeout > 0 && (t == 0 || d.timeout < t) {
		t = d.timeout
	}
	return t
}

// tlsConfigFor is the per-call TLS configuration a declaration asks for: nil
// unless it named a ca_file, in which case the system roots plus that bundle.
// Nil is the zero value http.Transport already uses, so every existing caller
// is unchanged.
func tlsConfigFor(d serviceDecl) *tls.Config {
	if d.caPool == nil {
		return nil
	}
	return &tls.Config{RootCAs: d.caPool}
}

func (c *dbServiceCaller) handleHTTPFetch(ctx context.Context, requestJSON, idempotencyKey string) (string, error) {
	var req fetchRequest
	if err := json.Unmarshal([]byte(requestJSON), &req); err != nil {
		return "", engine.NewPermanentError("http.fetch", "", fmt.Errorf("invalid request JSON: %w", err))
	}
	return c.guardedFetch(ctx, req, idempotencyKey, httpFetchMaxBody, false)
}

// guardedFetch performs one guest-named HTTP request through the egress guard.
// It is the single implementation behind both DurableCall("http", "fetch") and
// cleat_fetch (workflowFetcher), so the two cannot differ on what they refuse.
//
// maxBody bounds the response body. With overflowIsError false a larger body is
// cut to maxBody and returned as if complete -- the original http.fetch
// behaviour, kept as it was. With it true the call fails and the message names
// the cap, because a guest that cannot tell its answer was cut is the
// cleat#1312 defect again.
func (c *dbServiceCaller) guardedFetch(ctx context.Context, req fetchRequest, idempotencyKey string, maxBody int64, overflowIsError bool) (string, error) {
	if req.URL == "" {
		return "", engine.NewPermanentError("http.fetch", "", errors.New("url is required"))
	}
	if req.Method == "" {
		req.Method = "GET"
	}
	var body io.Reader
	if req.Body != "" {
		body = strings.NewReader(req.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.Method, req.URL, body)
	if err != nil {
		return "", engine.NewPermanentError("http.fetch", "", fmt.Errorf("invalid request %s %q: %w", req.Method, req.URL, err))
	}
	// cleat#1565. Scheme first, because a refused scheme should not depend on
	// whether the host happens to resolve.
	if err := engine.CheckScheme(httpReq.URL.Scheme); err != nil {
		return "", engine.NewPermanentError("http.fetch", "", err)
	}
	for k, v := range req.Headers {
		httpReq.Header.Set(k, v)
	}
	// The engine's replay-stable key, AFTER the guest's headers so a guest that
	// set its own keeps it. cleat#1837.
	//
	// http.fetch is the only way a workflow reaches an external service without
	// a Go plugin and a worker rebuild, so it is the path a team takes when they
	// do what this architecture pushes them toward: keep the workflow an
	// orchestrator and put the rest behind an idempotent HTTP API. That depends
	// on the service being able to deduplicate. The engine computed exactly the
	// value it would deduplicate on -- DurableCallIdempotencyKey, stable across
	// replays -- handed it down the whole chain, and this function dropped it.
	//
	// It compounds with a default: --write-ahead-intent-ops is "" unless set, so
	// an unflagged DurableCall is at-least-once. At-least-once dispatch with no
	// key means a duplicate side effect that the receiver cannot notice.
	//
	// THE EMPTY-STRING CASE IS DELIBERATE, and it is the one the traceparent
	// comment below records getting wrong. Get() returns "" both for a header
	// the guest never set and for one it set empty, and both take the engine's
	// key here. A guest that wants no deduplication has to mean it some other
	// way, because the alternative -- an empty header silently disabling
	// deduplication -- is the failure this change exists to remove, and it would
	// be reachable by accident.
	if idempotencyKey != "" && httpReq.Header.Get("Idempotency-Key") == "" {
		httpReq.Header.Set("Idempotency-Key", idempotencyKey)
	}
	// AFTER the guest's headers. SetTraceparent leaves a non-empty traceparent
	// alone, so a guest that set one deliberately keeps it either way -- the
	// ordering is NOT what protects that, and an earlier version of this
	// comment claimed it was. Moving the call above the loop passes every test
	// but one.
	//
	// The one it fails is the reason for the placement: a guest supplying
	// traceparent as an EMPTY STRING. After the loop, SetTraceparent sees no
	// usable value and supplies the run's trace; before it, the loop's empty
	// value wins and the hop goes silent. Pinned by
	// TestAnEmptyGuestTraceparentDoesNotSilenceTheHop. cleat#1596.
	plugin.SetTraceparent(httpReq, c.traceID)
	// The guard is on the TRANSPORT, not on req.URL, and that placement is the
	// whole point: a stock client follows up to ten redirects and re-resolves
	// each hop, so a check on the guest's URL says nothing about where the
	// request finally goes. See engine.EgressGuard.
	//
	// Timeout derived, not a literal -- see durableCallClientTimeout's doc:
	// http.fetch is a workflow step blocking on an arbitrary external call,
	// the same category as forwardToService, just without a registered
	// service name.
	client := &http.Client{
		Timeout:   c.serviceCallTimeout,
		Transport: &http.Transport{DialContext: c.egressGuard(ctx).DialContext},
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		// A refusal is PERMANENT. The generic failure below is transient, and
		// retrying a policy decision burns the attempt budget against an
		// answer that cannot change. cleat#1565 open question 5.
		var denied *engine.EgressDeniedError
		if errors.As(err, &denied) {
			return "", engine.NewPermanentError("http.fetch", "", denied)
		}
		return "", engine.NewTransientError("http.fetch", "", fmt.Errorf("request %s %q failed: %w", req.Method, req.URL, err))
	}
	defer resp.Body.Close()
	// One byte past the cap, so "exactly maxBody" and "more than maxBody" are
	// distinguishable.
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return "", engine.NewTransientError("http.fetch", "", fmt.Errorf("reading response: %w", err))
	}
	if int64(len(respBody)) > maxBody {
		if overflowIsError {
			// Permanent: the same URL answers with the same body next time.
			return "", engine.NewPermanentError("http.fetch", "", fmt.Errorf(
				"response body from %s %q is larger than the %d-byte cap (--workflow-fetch-max-response-bytes)",
				req.Method, req.URL, maxBody))
		}
		respBody = respBody[:maxBody]
	}
	respHeaders := make(map[string]string)
	for k := range resp.Header {
		respHeaders[k] = resp.Header.Get(k)
	}
	result, _ := json.Marshal(map[string]any{
		"status":  resp.StatusCode,
		"headers": respHeaders,
		"body":    string(respBody),
	})
	return string(result), nil
}

// ---------------------------------------------------------------------------
// dbWorkflowState
// ---------------------------------------------------------------------------

// dbWorkflowState implements engine.WorkflowState.
type dbWorkflowState struct {
	version       int
	minVersion    int
	priority      int
	childVersions map[string]int
}

func (s *dbWorkflowState) Version() int    { return s.version }
func (s *dbWorkflowState) MinVersion() int { return s.minVersion }
func (s *dbWorkflowState) Priority() int   { return s.priority }
func (s *dbWorkflowState) ChildVersion(name string) (int, bool) {
	if s.childVersions == nil {
		return 0, false
	}
	v, ok := s.childVersions[name]
	return v, ok
}

// ---------------------------------------------------------------------------
// hostPluginRegistryAdapter
// ---------------------------------------------------------------------------

// hostPluginRegistryAdapter bridges plugin.FuncRegistry and plugin.StreamFuncRegistry
// to engine.PluginRegistry and engine.PluginStreamRegistry.
type hostPluginRegistryAdapter struct {
	registry       *engine.PluginRegistry
	streamRegistry *engine.PluginStreamRegistry
	pluginName     string

	// secrets resolves ${secret:name} in a call's argument on the way IN to the
	// plugin. Nil when no master key is configured, in which case a call
	// carrying a reference fails rather than passing the literal text through
	// to a third-party service as if it were a credential.
	secrets *engine.SecretStore
}

func (a *hostPluginRegistryAdapter) Register(opts plugin.FuncOptions, fn plugin.PluginFunc) error {
	if opts.Name == "" {
		return fmt.Errorf("function name must not be empty")
	}
	if strings.Contains(opts.Name, "/") || strings.Contains(opts.Name, "\x00") {
		return fmt.Errorf("function name %q contains invalid characters", opts.Name)
	}
	if a.registry.Has(a.pluginName, opts.Name) {
		return fmt.Errorf("function %q already registered for plugin %q", opts.Name, a.pluginName)
	}
	// BOTH adapters must carry the split, and there are exactly two:
	// engine/app.go and cmd/cleat-worker/setup.go. Passing only Idempotent
	// through either would leave that path on the pre-cleat#1318 meaning --
	// silently, because the registry would then read SameValueOnReplay as
	// false and simply stop re-invoking, which looks exactly like the fix
	// working.
	return a.registry.RegisterWithPolicy(a.pluginName, opts.Name, a.withSecrets(fn), engine.ReplayPolicy{Idempotent: opts.Idempotent, SameValueOnReplay: opts.SameValueOnReplay}, opts.SecretOnlyFields)
}

// withSecrets wraps a plugin function so ${secret:name} in its argument is
// replaced by the value before the plugin sees it.
//
// WRAPPING AT REGISTRATION IS WHAT KEEPS THE SECRET OUT OF EVENT HISTORY, and
// that is a structural property rather than a convention. PluginCall records
// `PluginInput: inputJSON` and separately calls `fn(callCtx, inputJSON)` with
// the same variable (engine/plugins.go). Because the substitution happens
// INSIDE fn, the recorder cannot see it: history keeps the reference the
// workflow wrote. Move this substitution any earlier -- into the host call, or
// into the guest -- and the recorded input becomes the plaintext, which no
// amount of redaction reliably fixes, engine.Redact being a field-name
// heuristic.
//
// The tenant comes from the call context rather than from the adapter, because
// one worker serves many tenants and this wrapper is built once at startup.
func (a *hostPluginRegistryAdapter) withSecrets(fn plugin.PluginFunc) plugin.PluginFunc {
	if a.secrets == nil {
		return fn
	}
	return func(ctx context.Context, inputJSON string) (string, error) {
		tid, ok := tenantctx.From(ctx)
		if !ok {
			// No tenant means no secrets to resolve. A reference here would be
			// unresolvable anyway, and ResolveSecretRefs would have to guess
			// whose secret was meant -- so pass through and let the reference
			// reach the plugin as literal text rather than silently resolving
			// it against some default tenant.
			return fn(ctx, inputJSON)
		}
		resolved, err := engine.ResolveSecretRefs(ctx, a.secrets, tid.String(), inputJSON)
		if err != nil {
			return "", err
		}
		return fn(ctx, resolved)
	}
}

// withSecretsStream is withSecrets for PluginStreamFunc (cleat#1987).
//
// RegisterStream used to hand fn straight to the stream registry with no
// equivalent of withSecrets, so ${secret:NAME} in a streaming call's input --
// llm.chat_stream is the one that matters today -- reached the plugin as the
// literal reference text. Same tenant lookup, same pass-through on no tenant,
// and the same unwrapped error on resolution failure as withSecrets above:
// there is exactly one error-classification decision to make for this family,
// not one per registration path.
func (a *hostPluginRegistryAdapter) withSecretsStream(fn plugin.PluginStreamFunc) plugin.PluginStreamFunc {
	if a.secrets == nil {
		return fn
	}
	return func(ctx context.Context, inputJSON string) (<-chan plugin.StreamEvent, error) {
		tid, ok := tenantctx.From(ctx)
		if !ok {
			return fn(ctx, inputJSON)
		}
		resolved, err := engine.ResolveSecretRefs(ctx, a.secrets, tid.String(), inputJSON)
		if err != nil {
			return nil, err
		}
		return fn(ctx, resolved)
	}
}

func (a *hostPluginRegistryAdapter) RegisterStream(opts plugin.FuncOptions, fn plugin.PluginStreamFunc) error {
	if opts.Name == "" {
		return fmt.Errorf("function name must not be empty")
	}
	if strings.Contains(opts.Name, "/") || strings.Contains(opts.Name, "\x00") {
		return fmt.Errorf("function name %q contains invalid characters", opts.Name)
	}
	if a.streamRegistry == nil {
		return fmt.Errorf("stream function registry not initialized")
	}
	if a.streamRegistry.Has(a.pluginName, opts.Name) {
		return fmt.Errorf("stream function %q already registered for plugin %q", opts.Name, a.pluginName)
	}
	return a.streamRegistry.RegisterStream(a.pluginName, opts, a.withSecretsStream(fn))
}

// ---------------------------------------------------------------------------
// WASM helpers
// ---------------------------------------------------------------------------

// determineEntryPoint extracts the entry point name a workflow start should
// call. Three sources, in order:
//
//  1. an explicit "__entry_point" field in the start input;
//  2. the WASM's own cleat.metadata, which cleat build now stamps with the
//     entry points it already computed to generate the exports in the first
//     place (cleat#2066). Exactly one declared entry point resolves without
//     the caller saying so; more than one is genuinely ambiguous and errors
//     naming the candidates, rather than silently picking one.
//  3. firstHandleExport, kept for WASM built before this or by an SDK that
//     has not adopted EntryPoints yet -- see its own doc comment for why this
//     alone was never reliable.
//
// cleat#2066 measured that no SDK in this repo's codegen ever produces a
// "handle_"-prefixed export by convention (confirmed for Go, Rust, Java and
// AssemblyScript), so (2) is the one of these three that is not a guess.
func determineEntryPoint(input json.RawMessage, wasmBytes []byte) (string, error) {
	var in struct {
		EntryPoint string `json:"__entry_point"`
	}
	if err := json.Unmarshal(input, &in); err == nil && in.EntryPoint != "" {
		return in.EntryPoint, nil
	}
	if meta, err := wasm.ReadMetadata(wasmBytes); err == nil && len(meta.EntryPoints) > 0 {
		if len(meta.EntryPoints) == 1 {
			return meta.EntryPoints[0], nil
		}
		return "", fmt.Errorf("cannot determine entry point: this workflow declares %d entry points (%s) and the input named none of them via __entry_point",
			len(meta.EntryPoints), strings.Join(meta.EntryPoints, ", "))
	}
	if ep := firstHandleExport(wasmBytes); ep != "" {
		return ep, nil
	}
	return "", fmt.Errorf("cannot determine entry point: no __entry_point in input, no entry points declared in cleat.metadata, and no handle_* export in WASM binary")
}

// firstHandleExport scans a WASM binary's export section for the first
// exported function whose name starts with "handle_".
func firstHandleExport(wasmBytes []byte) string {
	if len(wasmBytes) < 8 {
		return ""
	}
	pos := 8 // skip magic + version
	sectionEnd := 0
	for pos < len(wasmBytes) {
		sectionID := wasmBytes[pos]
		pos++
		sectionLen, n := decodeULEB128(wasmBytes, pos)
		pos = n
		sectionEnd = pos + int(sectionLen)
		if sectionID == 7 { // export section
			count, n := decodeULEB128(wasmBytes, pos)
			pos = n
			for i := uint32(0); i < count; i++ {
				nameLen, n := decodeULEB128(wasmBytes, pos)
				pos = n
				name := string(wasmBytes[pos : pos+int(nameLen)])
				pos += int(nameLen)
				kind := wasmBytes[pos]
				pos++                                // kind (0=func)
				_, n = decodeULEB128(wasmBytes, pos) // index
				pos = n
				if kind == 0 && strings.HasPrefix(name, "handle_") {
					return name
				}
			}
			return ""
		}
		pos = sectionEnd
	}
	return ""
}

// decodeULEB128 reads an unsigned LEB128 value from buf at offset pos.
// Returns the value and the new offset.
func decodeULEB128(buf []byte, pos int) (uint32, int) {
	var result uint32
	var shift uint
	for {
		b := buf[pos]
		pos++
		result |= uint32(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}
	return result, pos
}

// tryClaimCumulativeAllocation atomically adds byteEstimate to counter if the
// new total would not exceed maxBytes. Returns true if the claim succeeded.
func tryClaimCumulativeAllocation(counter *atomic.Int64, byteEstimate, maxBytes int64) bool {
	for {
		cur := counter.Load()
		if cur+byteEstimate > maxBytes {
			return false
		}
		if counter.CompareAndSwap(cur, cur+byteEstimate) {
			return true
		}
	}
}

// pluginNames returns a sorted, human-readable list of plugin names from
// a map, for use in error messages.
func pluginNames(m map[string]string) string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// ---------------------------------------------------------------------------
// SQL/DB helpers
// ---------------------------------------------------------------------------

// sqlDriverName maps the --driver flag value to a database/sql driver name.
func sqlDriverName(driver string) string {
	switch driver {
	case "postgres":
		return "postgres"
	case "mysql":
		return "mysql"
	case "mssql":
		return "sqlserver"
	default:
		return driver
	}
}

// batchFlushEnabled reports whether this worker builds the adaptive batch flusher.
//
// POSTGRESQL ONLY. The batch writer's fence check and INSERT are PostgreSQL
// dialect (set_config, `$1::jsonb`, jsonb_populate_recordset, ON CONFLICT), and
// it enters batch mode on the step rate alone, so on MySQL and SQL Server a busy
// worker switched into a writer that could not succeed: every event through it
// was retried for the whole retry window and then dropped (cleat#2348). Those
// two dialects flush per step through their store (engine/flush_dialect.go).
// engine.Engine refuses the batch path for them as well, so a worker that
// somehow built a registry would still not use it.
func batchFlushEnabled(driver string, disabled, noPerStepFlush bool) bool {
	return driver == "postgres" && !disabled && !noPerStepFlush
}

// batchFlushIgnoredNotice is the one startup line for a worker on a driver that
// has no batch mode, or "" when there is nothing to say: the operator turned
// batching off, or per-step flushing off, or the driver is PostgreSQL. It is
// said even without a --batch-flush-* flag, because batch mode used to be on
// by default on every driver and a deployment reading its own log should not
// have to know that.
func batchFlushIgnoredNotice(driver string, disabled, noPerStepFlush bool) string {
	if driver == "postgres" || disabled || noPerStepFlush {
		return ""
	}
	return "adaptive batch flushing is PostgreSQL-only: this worker flushes each step directly, and --batch-flush-* settings have no effect on this driver"
}

// mysqlBaseDSN strips the database name from a MySQL DSN, producing a base DSN
// suitable for NewMySQLStoreFactory (which expects a template without a database).
// "root:pass@tcp(host:3306)/mydb?parseTime=true" → "root:pass@tcp(host:3306)/?parseTime=true"
func mysqlBaseDSN(dsn string) string {
	// Find the last '/' which separates the database name from the address.
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	// Strip the database name: keep everything up to and including '/', skip
	// the dbname, then append query params (if any).
	afterSlash := dsn[slash+1:]
	qIdx := strings.IndexByte(afterSlash, '?')
	if qIdx < 0 {
		// No query params — just return everything up to '/' plus an empty path.
		return dsn[:slash+1]
	}
	return dsn[:slash+1] + afterSlash[qIdx:]
}

// dsnWithSchema appends a PostgreSQL search_path parameter to the DSN when the
// schema is not "public".
//
// IT TAKES THE DRIVER, and that is the fix rather than a tidy-up. `search_path`
// is a PostgreSQL concept and --schema is documented as PostgreSQL-only, but
// two of the worker's three pools called this without checking the driver:
// the migration pool and the adaptive flusher pool, the second of which opens
// on every worker by default. Measured against live servers (cleat#1374):
//
//	root:...@tcp(...)/cleat?search_path=x   Error 1193: Unknown system variable
//	sqlserver://...?search_path=x            accepted and SILENTLY IGNORED
//
// So a non-default --schema broke MySQL at the first query and did nothing at
// all on SQL Server, while the main pool -- which got it right, inside its
// `case "postgres":` arm -- put its tables where they were asked for. The
// worst of the three outcomes is SQL Server's: two pools disagreeing about
// which schema they address, with no error anywhere.
//
// Deciding here rather than at each call site means a new pool cannot get it
// wrong by forgetting a check that lives somewhere else.
func dsnWithSchema(dsn, schema, driver string) string {
	if driver != "postgres" {
		return dsn
	}
	if schema == "" || schema == "public" || strings.Contains(dsn, "search_path=") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return dsn + sep + "search_path=" + schema
}

// baseDSNFromURL parses a PostgreSQL connection URL and returns the base
// connection DSN in libpq key=value format, WITHOUT user or password.
// plugin.TenantPools appends `user=<role> password=<derived>` per tenant.
//
// RESTORED. #1350 deleted this, correctly: its only production caller was the
// unreachable tenant-pool branch, so it was dead, and two guards said so --
// check-test-only-code.sh and check-unreachable-main.sh. cleat#1307 makes that
// branch reachable behind --tenant-isolation=role, so the helper is needed
// again and comes back from git, which is the cost that was accepted when it
// went. Recovered from a06a0b72^ rather than rewritten, so the format it emits
// is byte-for-byte what plugin/tenant_db.go was written against.
//
// The 5432 default and the libpq output are why role isolation is PostgreSQL
// only: this produces `host=… port=… dbname=… sslmode=…`, which no other
// driver accepts.
func baseDSNFromURL(dbURL string) string {
	u, err := url.Parse(dbURL)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	dbname := strings.TrimPrefix(u.Path, "/")
	sslmode := u.Query().Get("sslmode")
	if sslmode == "" {
		sslmode = "disable"
	}
	return fmt.Sprintf("host=%s port=%s dbname=%s sslmode=%s", host, port, dbname, sslmode)
}

// baseDSNFromDSN parses a PostgreSQL DSN in key=value format and returns a
// base DSN with user and password stripped. If the input DSN cannot be parsed,
// it is returned as-is (the tenant pool constructor will fail gracefully).
func baseDSNFromDSN(dsn string) string {
	// Simple approach: remove user=... and password=... from the DSN.
	// This handles the common case for shard connection strings.
	var parts []string
	for _, part := range strings.Fields(dsn) {
		if strings.HasPrefix(part, "user=") || strings.HasPrefix(part, "password=") {
			continue
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " ")
}

// ---------------------------------------------------------------------------
// ID generation and error helpers
// ---------------------------------------------------------------------------

func generateWorkerID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func generateTraceID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// extractTraceIDFromTraceParent extracts the trace-id from a W3C traceparent header.
// Format: "00-{trace-id}-{parent-id}-{trace-flags}"
func extractTraceIDFromTraceParent(tp string) string {
	parts := strings.Split(tp, "-")
	if len(parts) >= 2 && len(parts[1]) == 32 {
		return parts[1]
	}
	return ""
}

func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())

	// EOF IS MATCHED AS A WORD, NOT A SUBSTRING. cleat#1465.
	//
	// It used to be in the list below, and `strings.Contains` on a lowercased
	// haystack meant it matched inside any word containing "eof" -- most
	// importantly `typeof`, which is t-y-p-e-o-f. So a guest error like
	//
	//     TypeError: undefined is not a function (typeof x)
	//
	// classified as a connection error. cleat ships an AssemblyScript SDK and a
	// JS-family toolchain, where `typeof` is ordinary error text rather than an
	// exotic string.
	//
	// The consequence is liveness, not tidiness: at the :2127 call site a match
	// means releaseWorkflow and a re-claim, and a TypeError in guest code
	// reproduces deterministically, so it produces the same message every time.
	// The run never reaches a terminal state and never records an error_code.
	//
	// \b before the E is what does the work: in `typeof` the preceding `p` and
	// the `e` are both word characters, so there is no boundary and no match.
	// The trailing `f` at end-of-input IS a boundary, which is exactly why the
	// substring form matched and this does not.
	if eofWord.MatchString(s) {
		return true
	}

	// The rest stay substring matches: every one is a multi-word phrase, so the
	// collision this fixes does not arise for them.
	patterns := []string{
		"connection refused",
		"connection reset",
		"connection closed",
		"no reachable servers",
		"server closed the connection",
		"connection timed out",
		"broken pipe",
		"driver: bad connection",
	}
	for _, p := range patterns {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// eofWord matches EOF as a standalone token. Case-insensitive deliberately:
// nothing about the collision requires being stricter about case, and a driver
// emitting a lowercase `eof` token should still be caught.
var eofWord = regexp.MustCompile(`\beof\b`)

// ---------------------------------------------------------------------------
// Health tracker for background loop watchdog
// ---------------------------------------------------------------------------

// healthTracker records the last run time and panic status of each background loop
// for watchdog monitoring and auto-restart.
type healthTracker struct {
	mu           sync.Mutex
	lastRun      map[string]time.Time     // loop_name -> last successful run time
	panicked     map[string]bool          // loop_name -> has panicked
	restarts     map[string]int           // loop_name -> restart count
	intervals    map[string]time.Duration // loop_name -> expected run interval
	registeredAt map[string]time.Time     // loop_name -> when the loop was first registered

	// now stands in for time.Now in every method below. Always time.Now in
	// production; a test overrides it to advance the clock past maxAge
	// without a real sleep (cleat#2004) -- same shape as
	// engine/tenant_egress_store.go's `now func() time.Time // tests`.
	now func() time.Time
}

func newHealthTracker() healthTracker {
	return healthTracker{
		lastRun:      make(map[string]time.Time),
		panicked:     make(map[string]bool),
		restarts:     make(map[string]int),
		intervals:    make(map[string]time.Duration),
		registeredAt: make(map[string]time.Time),
		now:          time.Now,
	}
}

func (ht *healthTracker) recordRun(name string) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	ht.lastRun[name] = ht.now()
}

func (ht *healthTracker) recordPanic(name string) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	ht.panicked[name] = true
}

func (ht *healthTracker) recordRestart(name string) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	ht.restarts[name]++
}

func (ht *healthTracker) setInterval(name string, interval time.Duration) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	ht.intervals[name] = interval
}

func (ht *healthTracker) registerLoop(name string) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	ht.registeredAt[name] = ht.now()
}

// isStale re-checks a single loop atomically to prevent TOCTOU races where
// a loop recovered between the snapshot in staleLoops() and restartLoop().
func (ht *healthTracker) isStale(name string) bool {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	now := ht.now()
	lastRun, ok := ht.lastRun[name]
	if !ok {
		regAt, regOk := ht.registeredAt[name]
		if !regOk {
			return false
		}
		maxAge := 120 * time.Second
		if interval, iOk := ht.intervals[name]; iOk && interval > 0 {
			maxAge = interval * 6
		}
		return now.Sub(regAt) > maxAge
	}
	interval, iOk := ht.intervals[name]
	maxAge := 120 * time.Second
	if iOk && interval > 0 {
		maxAge = interval * 6
	}
	return now.Sub(lastRun) > maxAge
}

// registeredCount returns the total number of registered loops.
func (ht *healthTracker) registeredCount() int {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	return len(ht.registeredAt)
}

// maxAge returns the maximum allowed time since the last run for a loop,
// defined as 6x the expected interval, or 120s if no interval is set.
func (ht *healthTracker) maxAge(name string) time.Duration {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	interval, ok := ht.intervals[name]
	if ok && interval > 0 {
		return interval * 6
	}
	return 120 * time.Second
}

// staleLoops returns names of loops that haven't run within their maxAge.
// It also catches loops that were registered but never recorded a run
// (stuck during startup).
func (ht *healthTracker) staleLoops() []string {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	var stale []string
	now := ht.now()
	for name, lastRun := range ht.lastRun {
		interval, ok := ht.intervals[name]
		maxAge := 120 * time.Second
		if ok && interval > 0 {
			maxAge = interval * 6
		}
		if now.Sub(lastRun) > maxAge {
			stale = append(stale, name)
		}
	}
	// Also check loops that were registered but never recorded a run.
	for name, regAt := range ht.registeredAt {
		if _, ok := ht.lastRun[name]; ok {
			continue
		}
		interval, iOk := ht.intervals[name]
		maxAge := 120 * time.Second
		if iOk && interval > 0 {
			maxAge = interval * 6
		}
		if now.Sub(regAt) > maxAge {
			stale = append(stale, name)
		}
	}
	return stale
}

// staleLoop is one stale loop with what health needs to decide whether the database explains it.
type staleLoop struct {
	Name string
	// Since is when the loop last ticked, or when it was registered if it never has.
	Since time.Time
	// Interval is how often the loop is expected to tick (20s, a sixth of the 120s default maxAge, when none
	// was set): a database answer that started within one interval of Since cannot be told apart from the
	// database answering just before the loop got stuck.
	Interval time.Duration
}

// staleLoopDetails is staleLoops with the timestamps, for the /livez decision (cleat#2007).
func (ht *healthTracker) staleLoopDetails() []staleLoop {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	var out []staleLoop
	now := ht.now()
	consider := func(name string, since time.Time) {
		interval := 20 * time.Second
		if i, ok := ht.intervals[name]; ok && i > 0 {
			interval = i
		}
		if now.Sub(since) > interval*6 {
			out = append(out, staleLoop{Name: name, Since: since, Interval: interval})
		}
	}
	for name, lastRun := range ht.lastRun {
		consider(name, lastRun)
	}
	for name, regAt := range ht.registeredAt {
		if _, ok := ht.lastRun[name]; !ok {
			consider(name, regAt)
		}
	}
	return out
}

// snapshot returns a copy of the health tracker state for metrics reporting.
func (ht *healthTracker) snapshot() (map[string]time.Time, map[string]bool, map[string]int) {
	ht.mu.Lock()
	defer ht.mu.Unlock()
	lastRun := make(map[string]time.Time)
	panicked := make(map[string]bool)
	restarts := make(map[string]int)
	for k, v := range ht.lastRun {
		lastRun[k] = v
	}
	for k, v := range ht.panicked {
		panicked[k] = v
	}
	for k, v := range ht.restarts {
		restarts[k] = v
	}
	return lastRun, panicked, restarts
}

// ---------------------------------------------------------------------------
// Signal authorization
// ---------------------------------------------------------------------------

// signalAuthCheckFor builds the signal-authorization check the worker installs
// when --require-signal-auth is set.
//
// A named function rather than a closure inside newWorker, so a test can drive
// the thing the worker actually runs. The only coverage this had was
// engine.TestWithSignalAuthCheck, which passes a stub closure and asserts that
// the option plumbing calls it -- so it could not have seen that the real check
// denies every signal, which is what IMPROVEMENT-PLAN 3.15 is about. Replacing
// the thing under test with a stub is the shape of defect 1.3 as well.
func signalAuthCheckFor(store engine.WorkflowStore) func(ctx context.Context, targetWorkflowID, callerDefName string) error {
	return func(ctx context.Context, targetWorkflowID, callerDefName string) error {
		callers, err := store.GetAllowedSignalCallers(ctx, targetWorkflowID)
		if err != nil {
			return err
		}
		if len(callers) == 0 {
			return fmt.Errorf("signal auth denied: workflow %s has no allowed callers configured", targetWorkflowID)
		}
		if signalCallerAllowed(callers, callerDefName) {
			return nil
		}
		return fmt.Errorf("signal auth denied: %s not in allowed_signals of %s", callerDefName, targetWorkflowID)
	}
}

// signalCallerAllowed checks whether a caller (by defName or "*" wildcard)
// is permitted to signal a target workflow based on its allowed_signals list.
func signalCallerAllowed(callers []string, callerDefName string) bool {
	for _, c := range callers {
		if c == "*" || c == callerDefName {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Shard configuration loading
// ---------------------------------------------------------------------------

// loadShardConfigs reads a JSON file containing an array of ShardConfig.
// The file format is:
//
//	[
//	  {"name": "shard-0", "conn_str": "postgres://...", "tenants": ["tenant-a"]},
//	  {"name": "shard-1", "conn_str": "postgres://...", "tenants": ["tenant-b"]}
//	]
func loadShardConfigs(path string) ([]engine.ShardConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read shards file: %w", err)
	}
	var configs []engine.ShardConfig
	if err := json.Unmarshal(data, &configs); err != nil {
		return nil, fmt.Errorf("parse shards file: %w", err)
	}
	if len(configs) == 0 {
		return nil, fmt.Errorf("shards file %q contains no shard definitions", path)
	}
	for i, cfg := range configs {
		if cfg.Name == "" {
			return nil, fmt.Errorf("shards file %q: entry %d has empty name", path, i)
		}
		if cfg.ConnStr == "" {
			return nil, fmt.Errorf("shards file %q: shard %q has empty conn_str", path, cfg.Name)
		}
	}
	return configs, nil
}

// ---------------------------------------------------------------------------
// Payload encryption key loading
// ---------------------------------------------------------------------------

// loadPayloadEncryption builds a *engine.PayloadEncryption from
// --encryption-key-file and, optionally, --encryption-key-file-previous
// (cleat#1992). With no previous key it is the single-key ring
// engine.NewPayloadEncryption always was. With one, the current key seals
// every new write and the previous key is read-only -- a value already
// sealed under it still opens (via engine.PayloadFormPreviousKey), letting a
// worker roll onto a new key while a sibling still on the old one keeps
// writing readable rows. The version numbers (current=2, previous=1 by
// default -- see payloadKeyVersions and cleat#3203) match
// cmd/cleatctl/resealpayloads.go's ring, which is the only other place a
// PayloadEncryption ring is built -- a previous key's version is never
// persisted anywhere (see engine.PayloadEncryption's doc comment), so this
// is a convention, not a compatibility requirement. Keys listed in
// --encryption-key-file-retired (cleat#4843) join the ring as further
// previous keys: open-only, never sealing.
//
// Returns (nil, nil, nil) when currentKeyFile is empty: encryption is off.
//
// THE RETURNED *engine.ReloadableKeyRing IS THE SAME ONE pe IS BUILT
// AROUND (cleat#2298, PR 2) -- nil exactly when pe is nil, non-nil only
// when encryption is configured. A caller that wants to reload the key
// later (the SIGHUP handler, main.go) holds onto this return value
// directly rather than reaching inside pe, which has no exported accessor
// for it.
func loadPayloadEncryption(currentKeyFile, previousKeyFile string, versions payloadKeyVersions) (*engine.PayloadEncryption, *engine.ReloadableKeyRing, error) {
	ring, err := loadPayloadKeyRing(currentKeyFile, previousKeyFile, versions)
	if err != nil {
		return nil, nil, err
	}
	if ring == nil {
		return nil, nil, nil
	}
	reloadable := engine.NewReloadableKeyRing(ring)
	pe, err := engine.NewPayloadEncryptionWithReloadableRing(reloadable)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid encryption key ring: %w", err)
	}
	return pe, reloadable, nil
}

// payloadKeyVersions bundles cleat#3203's four --encryption-key-file-version
// flags, so loadPayloadKeyRing's signature does not grow to six bare
// strings where the current/previous and direct/file pairs are easy to
// transpose by position. Each pair is resolved fresh on every call by
// resolvePayloadKeyVersion, the same contract
// engine.SecretKeyRingFromEnv's resolveSecretKeyInput uses for
// CLEAT_SECRET_MASTER_KEY_VERSION[_FILE] -- direct and file are mutually
// exclusive, and both empty means "use the default", which is today's
// long-standing hardcoded 2 (current) / 1 (previous).
//
// A ZERO VALUE IS THE PRE-CLEAT#3203 BEHAVIOUR: every field empty resolves
// to the defaults exactly as if these flags had never been added, which is
// why existing callers (tests, cleatctl) can leave this unset rather than
// needing to learn about it.
//
// retiredFile (cleat#4843) is the one field that is not a version: it is
// --encryption-key-file-retired, the manifest of open-only retired keys.
// It lives here because this bundle is already what the boot call, the
// Worker copy and the SIGHUP reload all carry, so the manifest is re-read
// by every one of them with no new plumbing. Empty means no retired keys.
type payloadKeyVersions struct {
	current, currentFile   string
	previous, previousFile string
	retiredFile            string
}

// loadPayloadKeyRing reads --encryption-key-file and, optionally,
// --encryption-key-file-previous plus the version flags versions bundles
// (cleat#3203), and builds the *engine.KeyRing loadPayloadEncryption wraps
// in a *engine.PayloadEncryption.
//
// EXTRACTED FROM loadPayloadEncryption (cleat#2298's PR 2), rather than
// loadPayloadEncryption calling engine.NewPayloadEncryptionWithRing twice,
// so that a SIGHUP reload can build the candidate ring on its own, without
// constructing (and discarding) a *engine.PayloadEncryption it has no use
// for -- the reload swaps the live PayloadEncryption's *engine.ReloadableKeyRing
// directly, via its Reload method, not by replacing the PayloadEncryption
// value itself. Both callers read the files fresh every time, INCLUDING
// THE VERSION FILES: a boot call and a SIGHUP call are the same operation
// at two different moments, which is the property that makes reload
// meaningful at all (see engine.SecretKeyRingFromEnv's doc comment for the
// file-vs-environment reasoning; the payload side has always read from
// files, never env vars) -- and is exactly what makes a genuine rotation
// possible now: each reload can introduce a version number the live ring
// never held, the same way a secrets-side rotation always could.
//
// RETIRED KEYS (cleat#4843). versions.retiredFile, when set, names a
// manifest that loadRetiredPayloadKeys reads fresh on every call. Its keys
// join the ring as PREVIOUS keys only, so they open what they sealed and
// KeyRing.Current() -- the only key a seal uses -- is never one of them.
// The loader refuses, naming the manifest line: a missing current key, an
// unreadable or malformed entry, a duplicate version, a version equal to the
// current or previous slot's. The same key bytes under two versions are
// refused by engine.NewKeyRing alone.
//
// Returns (nil, nil) when currentKeyFile is empty: encryption is off. This
// is the same "no master key configured" state engine.NewReloadableKeyRing
// already treats as legal.
func loadPayloadKeyRing(currentKeyFile, previousKeyFile string, versions payloadKeyVersions) (*engine.KeyRing, error) {
	if currentKeyFile == "" {
		if previousKeyFile != "" {
			return nil, fmt.Errorf("--encryption-key-file-previous requires --encryption-key-file")
		}
		if versions.retiredFile != "" {
			return nil, fmt.Errorf("--encryption-key-file-retired requires --encryption-key-file")
		}
		return nil, nil
	}
	currentData, err := os.ReadFile(currentKeyFile)
	if err != nil {
		return nil, fmt.Errorf("read encryption key file %q: %w", currentKeyFile, err)
	}
	currentKey, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(currentData)))
	if err != nil {
		return nil, fmt.Errorf("decode encryption key: %w", err)
	}
	currentVersion, err := resolvePayloadKeyVersion(versions.current, versions.currentFile, "encryption-key-file-version", 2)
	if err != nil {
		return nil, err
	}
	retired, err := loadRetiredPayloadKeys(versions.retiredFile)
	if err != nil {
		return nil, err
	}
	if previousKeyFile == "" && len(retired) == 0 {
		ring, err := engine.NewKeyRing(engine.VersionedKey{Version: currentVersion, Key: currentKey})
		if err != nil {
			return nil, fmt.Errorf("invalid encryption key — expected a base64-encoded 256-bit AES key: %w", err)
		}
		return ring, nil
	}
	var prevs []engine.VersionedKey
	previousVersion := 0 // 0 = no previous key; versions are always >= 1
	if previousKeyFile != "" {
		previousData, err := os.ReadFile(previousKeyFile)
		if err != nil {
			return nil, fmt.Errorf("read previous encryption key file %q: %w", previousKeyFile, err)
		}
		previousKey, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(previousData)))
		if err != nil {
			return nil, fmt.Errorf("decode previous encryption key: %w", err)
		}
		previousVersion, err = resolvePayloadKeyVersion(versions.previous, versions.previousFile, "encryption-key-file-previous-version", 1)
		if err != nil {
			return nil, err
		}
		prevs = append(prevs, engine.VersionedKey{Version: previousVersion, Key: previousKey})
	}
	for _, r := range retired {
		if r.vk.Version == currentVersion {
			return nil, fmt.Errorf("--encryption-key-file-retired %q: line %d: version %d is the current key's version (--encryption-key-file-version)", versions.retiredFile, r.line, r.vk.Version)
		}
		if previousVersion != 0 && r.vk.Version == previousVersion {
			return nil, fmt.Errorf("--encryption-key-file-retired %q: line %d: version %d is --encryption-key-file-previous's version", versions.retiredFile, r.line, r.vk.Version)
		}
		// Previous only, never current: KeyRing.Current() is the only key a seal uses.
		prevs = append(prevs, r.vk)
	}
	ring, err := engine.NewKeyRing(engine.VersionedKey{Version: currentVersion, Key: currentKey}, prevs...)
	if err != nil {
		if len(retired) == 0 {
			return nil, fmt.Errorf("build encryption key ring: %w", err)
		}
		return nil, fmt.Errorf("build encryption key ring (with %d retired key(s) from --encryption-key-file-retired %q): %w", len(retired), versions.retiredFile, err)
	}
	return ring, nil
}

// retiredPayloadKey is one manifest line: the key, and the line it came
// from, so a later check can name the line rather than only a version.
type retiredPayloadKey struct {
	line int // 1-based line number in the manifest
	vk   engine.VersionedKey
}

// loadRetiredPayloadKeys reads --encryption-key-file-retired's manifest
// (cleat#4843): one "<version> <key-file>" per line, '#' comments and blank
// lines ignored, a relative key path resolved against the MANIFEST's
// directory (never the working directory, so a manifest and its keys
// mounted together need no absolute paths). "" yields (nil, nil). Every
// error names the manifest and the line, and the key file's path -- never
// key bytes. Entries are kept in a slice, not a map keyed by version: a map
// would let the last of two lines with one version win and the duplicate
// would never be seen.
func loadRetiredPayloadKeys(manifestPath string) ([]retiredPayloadKey, error) {
	if manifestPath == "" {
		return nil, nil
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read --encryption-key-file-retired %q: %w", manifestPath, err)
	}
	prefix := fmt.Sprintf("--encryption-key-file-retired %q: ", manifestPath)
	var out []retiredPayloadKey
	firstLine := map[int]int{}
	for i, raw := range strings.Split(string(data), "\n") {
		n := i + 1
		text := strings.TrimSpace(raw)
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) != 2 {
			return nil, fmt.Errorf("%sline %d: want \"<version> <key-file>\", got %d fields", prefix, n, len(fields))
		}
		version, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, fmt.Errorf("%sline %d: version %q is not an integer", prefix, n, fields[0])
		}
		if version < 1 {
			return nil, fmt.Errorf("%sline %d: version %d must be a positive integer", prefix, n, version)
		}
		if first, dup := firstLine[version]; dup {
			return nil, fmt.Errorf("%sversion %d is listed on lines %d and %d", prefix, version, first, n)
		}
		firstLine[version] = n
		keyPath := fields[1]
		resolved := keyPath
		if !filepath.IsAbs(keyPath) {
			resolved = filepath.Join(filepath.Dir(manifestPath), keyPath)
		}
		kd, err := os.ReadFile(resolved) //nolint:gosec // G703: the path comes from the operator's own --encryption-key-file-retired manifest, the same trust level as the manifest path read above and as every other --*-file flag this worker reads; no request-supplied value reaches it.
		if err != nil {
			return nil, fmt.Errorf("%sline %d: read key file %q: %w", prefix, n, keyPath, err)
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(kd)))
		if err != nil {
			return nil, fmt.Errorf("%sline %d: decode key file %q: %w", prefix, n, keyPath, err)
		}
		if len(key) != 32 {
			return nil, fmt.Errorf("%sline %d: key file %q must hold 32 bytes after base64 decode, got %d", prefix, n, keyPath, len(key))
		}
		out = append(out, retiredPayloadKey{line: n, vk: engine.VersionedKey{Version: version, Key: key}})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%slists no keys; to run with none, unset the flag", prefix)
	}
	return out, nil
}

// resolvePayloadKeyVersion resolves one of payloadKeyVersions' two pairs:
// direct is the flag's own value, file is its "-file" sibling, flagName is
// used only in error messages (without the leading "--"), and def is what
// an operator who sets neither still gets -- today's long-standing
// hardcoded version for that slot (2 current, 1 previous).
//
// BOTH SET IS REFUSED, not resolved by precedence -- the same contract
// engine.SecretKeyRingFromEnv's resolveSecretKeyInput uses for
// CLEAT_SECRET_MASTER_KEY_VERSION[_FILE], and the same reasoning: an
// operator who set both is most likely mid-migration from one form to the
// other, and silently preferring one would hide exactly that ambiguity.
func resolvePayloadKeyVersion(direct, file, flagName string, def int) (int, error) {
	direct = strings.TrimSpace(direct)
	file = strings.TrimSpace(file)
	if direct != "" && file != "" {
		return 0, fmt.Errorf("both --%s and --%s-file are set; set exactly one", flagName, flagName)
	}
	val := direct
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return 0, fmt.Errorf("read --%s-file: %w", flagName, err)
		}
		val = strings.TrimSpace(string(data))
	}
	return engine.KeyVersionFromEnv(val, def, "--"+flagName)
}

// checkPayloadEncryptionState is cleat#2324's startup guard.
//
// engine/encryption.go documents that a sealed column carries no envelope or
// version prefix, by design -- so a worker with no key ring configured has no
// way to recognise ciphertext by inspecting a row. Measured (cleat#2324) on a
// real worker: a keyless worker reading a sealed run's history gets a
// checksum mismatch by default, which fails the run -- misleadingly, since
// the real cause is a missing key, but at least closed -- and
// --disable-checksum-verification removes that net entirely, so the run ends
// DONE on ciphertext.
//
// So this asks a different question, one that needs no inspection at all:
// has any worker on THIS DATABASE ever had a key ring configured. store must
// implement engine.PayloadEncryptionState for the question to be answerable
// at all -- *engine.MySQLStore and *engine.MSSQLStore do not, because
// --encrypt-sensitive-payloads already refuses every driver but postgres
// (see the two driver checks in main.go), so neither can ever hold a sealed
// row and this is a silent no-op for them, not a skipped check.
//
// Returns an error describing what went wrong or what was found, matching
// checkPluginRouteSignatures' shape (plugin_stale_routes_check.go): a pure
// decision the caller logs and turns into os.Exit(1), so the decision itself
// can be unit tested without a process exiting out from under the test.
//
// Called once, in main.go, AFTER the migrate-or-verify block (the table this
// checks is created by the baseline schema, migrations/postgres/001_schema.sql) and before a non-migrate-only worker does
// anything else -- a --migrate-only job exits before reaching this point and
// never needs to answer the question, and checking any earlier would refuse
// a worker on a database that is merely not yet migrated, for the wrong
// reason.
func checkPayloadEncryptionState(ctx context.Context, store engine.WorkflowStore, payloadEncryption *engine.PayloadEncryption) error {
	pes, ok := store.(engine.PayloadEncryptionState)
	if !ok {
		return nil
	}
	if payloadEncryption != nil {
		// Marked at startup, not on first successful seal: a key present and
		// never yet used is still an operator's declared intent to encrypt,
		// and the failure direction this check should err toward is
		// "refuses a deploy that turns out to be safe" rather than "misses
		// the window before the first write".
		if err := pes.MarkPayloadEncryptionEnabled(ctx); err != nil {
			return fmt.Errorf("failed to record that payload encryption is enabled for this database: %w", err)
		}
		return nil
	}
	everEnabled, err := pes.PayloadEncryptionEverEnabled(ctx)
	if err != nil {
		return fmt.Errorf("failed to check whether payload encryption was ever enabled on this database: %w", err)
	}
	if everEnabled {
		return fmt.Errorf("this database has sensitive event payloads sealed under a key ring, but this worker was started without --encrypt-sensitive-payloads -- refusing to start: it cannot tell a sealed column from plaintext and would otherwise read ciphertext as data (cleat#2324)")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Peer schemas parsing
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// Idempotency key cleanup
// ---------------------------------------------------------------------------

// expiredIdempotencyKeysSQL returns the delete for one dialect.
//
// The predicate is expires_at, the column the insert already writes from the
// store's configured TTL (cleat#1261). It used to be `created_at < now() - 7
// days`, a Go constant that duplicated the schema default and ignored the
// configured value entirely -- so WithIdempotencyKeyTTL was computed, stored,
// indexed by idx_idempotency_expires, and read by nothing. A one-hour TTL still
// honoured a key for a week; a thirty-day one lost it after seven.
//
// No parameter: the comparison is against the database's own clock, so the
// worker's clock never enters it. That also keeps the statement portable enough
// to differ only in the clock function.
//
// ON POSTGRESQL THIS NO LONGER RUNS ON THE PLAIN POOL. idempotency_keys carried
// no policy for as long as PostgresStore.startNewRun read it before any RLS
// context existed -- migrations 031 and 061 both record that as the reason for
// declining it. cleat#1534 moved those reads onto transactions that have the
// tenant set and migration 083 gives the table its policy, at which point this
// statement, which has no tenant predicate and wants none, stops being able to
// run at all. Measured as cleat_app with no tenant set:
//
//	ERROR:  cleat.tenant_id is not set -- tenant context required for RLS-scoped query
//
// See sweepExpiredIdempotencyKeys below. MySQL and SQL Server are unchanged:
// neither has a policy on this table.
func expiredIdempotencyKeysSQL(driver string) (string, bool) {
	switch driver {
	case "postgres":
		return `DELETE FROM idempotency_keys WHERE expires_at < now()`, true
	case "mysql":
		return `DELETE FROM idempotency_keys WHERE expires_at < NOW(6)`, true
	case "mssql", "sqlserver":
		return `DELETE FROM idempotency_keys WHERE expires_at < SYSUTCDATETIME()`, true
	default:
		return "", false
	}
}

// idempotencyCleanupLoop periodically deletes idempotency keys whose expiry has
// passed.
//
// It runs on every dialect. It used to be started only under
// `if *driver == "postgres"`, and nothing removed keys on the other two
// (cleat#1256) -- so the table grew for the life of the deployment and, worse,
// a key was honoured forever there: the same client code got a fresh run on
// PostgreSQL and `already_started` from an arbitrarily old run on MySQL or SQL
// Server, with nothing in the API to say so.
//
// An unknown driver is logged once and the loop exits rather than ticking
// forever doing nothing, so a dialect added later fails loudly here instead of
// silently inheriting the old behaviour.
func idempotencyCleanupLoop(ctx context.Context, db *sql.DB, driver string, interval time.Duration) {
	// Started with `go` from two sites in main.go. cleat#1769: this ran
	// unrecovered, and it is a ticker loop doing database work, so a driver
	// panic or a nil dereference here killed the worker process.
	defer recoverBackgroundGoroutine(slog.Default(), "", "idempotency-cleanup")

	stmt, ok := expiredIdempotencyKeysSQL(driver)
	if !ok {
		slog.Warn("idempotency key cleanup not started: no delete for this driver", "driver", driver)
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if db == nil {
				continue
			}
			if err := sweepExpiredIdempotencyKeys(ctx, db, driver, stmt); err != nil {
				slog.Warn("idempotency key cleanup failed", "driver", driver, "error", err)
			}
		}
	}
}

// sweepExpiredIdempotencyKeys runs one tick's delete.
//
// POSTGRESQL runs it inside a transaction that has entered cleat_sweep, because
// migration 083 gives idempotency_keys a fail-closed policy and this statement
// is cross-tenant ON PURPOSE -- it collects every tenant's expired keys on one
// tick, which is the property cleat#1256 fixed and is worth keeping. The shape
// is migration 077's, established for the plugin tables and measured there:
//
//	idempotency_keys_tenant_isolation  TO PUBLIC       USING (tenant_id = cleat.assert_tenant_set())
//	idempotency_keys_cross_tenant      TO cleat_sweep  USING (true)
//
// SET LOCAL, so the role reverts with the transaction and cannot follow the
// connection back into the pool.
//
// A FAILURE TO ENTER THE ROLE IS REPORTED, NOT ABSORBED. The obvious
// alternative -- fall back to the plain statement when SET ROLE fails -- is the
// worst of the three options available: under the policy the fallback raises
// anyway, and on a connection that bypasses RLS it succeeds, so the fallback
// works exactly where it is not needed and fails silently into a warning
// everywhere else. The loop already logs and ticks again, so a missing grant
// shows up as a repeating, nameable error rather than a table that quietly
// stops being swept.
//
// MYSQL AND SQL SERVER keep the plain pool statement. Neither has a policy on
// this table, and SQL Server has no SET ROLE to enter even if it did -- see
// engine's markCrossTenantOnTx for why that asymmetry is structural.
func sweepExpiredIdempotencyKeys(ctx context.Context, db *sql.DB, driver, stmt string) error {
	if driver != "postgres" {
		_, err := db.ExecContext(ctx, stmt)
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SET LOCAL ROLE cleat_sweep`); err != nil {
		return fmt.Errorf(
			"could not enter cleat_sweep: %w (the connecting role needs "+
				"GRANT cleat_sweep ... WITH INHERIT FALSE; see migrations/postgres/077 and 083)",
			err)
	}
	if _, err := tx.ExecContext(ctx, stmt); err != nil {
		return err
	}
	return tx.Commit()
}

// ---------------------------------------------------------------------------
// Background loop helpers (watchdog)
// ---------------------------------------------------------------------------

// withPanicRecovery wraps a background loop function with panic recovery.
// The recovered panic is logged with stack trace, recorded in the health
// tracker, and the loop exits (the watchdog will restart it).
func (w *Worker) withPanicRecovery(name string, fn func()) func() {
	return func() {
		defer func() {
			if r := recover(); r != nil {
				w.logger.ErrorContext(w.ctx, "PANIC in loop", "worker_id", w.id, "loop", name, "error", r)
				stack := string(debug.Stack())
				w.logger.ErrorContext(w.ctx, "PANIC in loop", "worker_id", w.id, "loop", name, "error", r, "stack", stack)
				w.healthTracker.recordPanic(name)
				w.Metrics.RecordBackgroundLoop(context.Background(), name, "panic")
			}
		}()
		fn()
	}
}

// recoverBackgroundGoroutine is withPanicRecovery for goroutines that have no
// Worker to hang off. Use it as the FIRST deferred call in the goroutine body:
//
//	go func() {
//		defer recoverBackgroundGoroutine(logger, workerID, "plugin-pool-monitor")
//		...
//	}()
//
// Two such goroutines exist: the plugin connection pool monitor, which starts in
// main() well before the Worker is constructed, and idempotencyCleanupLoop,
// which is a package-level function started with `go` from two call sites. Both
// ran unrecovered until cleat#1769; a panic in either took the process down.
//
// This deliberately does NOT touch healthTracker or Metrics. Neither exists yet
// at the pool monitor's call site, and a helper that works in one of its two
// callers is the kind of partial fix cleat#1769 is about. The log line carries
// the stack, which is what an operator needs to act.
func recoverBackgroundGoroutine(logger *slog.Logger, workerID, name string) {
	r := recover()
	if r == nil {
		return
	}
	logger.ErrorContext(context.Background(),
		"PANIC in background goroutine — this loop has stopped; the worker continues",
		"worker_id", workerID, "loop", name, "error", r, "stack", string(debug.Stack()))
}

// ---------------------------------------------------------------------------
// Worker struct and background loop methods (moved from main.go)
// ---------------------------------------------------------------------------

type Worker struct {
	id     string
	logger *slog.Logger
	store  engine.WorkflowStore

	// heartbeatStore is HeartbeatBatchFenced's own store, backed by a
	// connection pool isolated from `store`'s -- nil unless
	// --heartbeat-max-connections > 0 (main.go), in which case
	// heartbeatBatchStore() prefers it. cleat#2009 investigation: `store`'s
	// pool is shared with every claim, execution and defer-phase write
	// (main.go SetMaxOpenConns(concurrency+5)), so a burst of long-held
	// connections can queue a heartbeat write behind them with no priority
	// -- indistinguishable, from the reaper's side, from the worker being
	// genuinely gone. This closes that specific cause (pool exhaustion) the
	// same way pluginDB and flusherDB are already isolated from `store`'s
	// pool; it does not address a GC pause or a network path to the
	// database degraded for this worker only, which #2009 covers instead.
	//
	// It carries every tenant's beat, not only the worker's own: another
	// tenant's runs use it re-scoped with WithTenant (heartbeatStoreForTenant),
	// on PostgreSQL and SQL Server. MySQL and a sharded store cannot be
	// re-scoped and use `store`'s pool for other tenants' beats (cleat#3571).
	//
	// Nil falls back to `store`, so a Worker built without one (tests, or
	// --heartbeat-max-connections=0) behaves exactly as before.
	heartbeatStore engine.WorkflowStore

	// storeTenantID is the tenant `store` was opened as. `store` backs the
	// dispatch, heartbeat and scheduler loops, which are worker-level and stay
	// on it.
	storeTenantID string

	// rlsBypassReasons is what main()'s startup check found: empty when this
	// connection is subject to row-level security (or when that could not be
	// determined), non-empty when every read on it sees every tenant's rows.
	//
	// It exists for the window the startup refusal cannot close. #3772 refuses
	// to START on such a connection when the database holds more than one
	// tenant, but a tenant can appear afterwards -- direct SQL, or
	// `--create-tenant` on an owner DSN, which is the documented provisioning
	// path -- and a worker already running would keep serving both until it
	// restarted. The dispatch loop checks at the TOP of every tick, at the cost of
	// one count query per tick paid only on a connection like this one
	// (cleat#3773). rlsBypassRole is the role the startup check connected as,
	// only for that message.
	//
	// Both are empty for a worker that never ran the check (non-PostgreSQL
	// drivers, tests), which is what makes the guard inert there.
	rlsBypassReasons []engine.RLSBypassReason
	rlsBypassRole    string

	// exitFunc ends the process when the runtime tenant-isolation failure is
	// found. It is os.Exit in production; a test substitutes it so the decision
	// is observable without killing the test binary (cleat#3773).
	exitFunc func(int)

	// countTenantsForIsolation answers "how many tenants does this database
	// hold", counting SUSPENDED ones, exactly as the startup refusal does. main()
	// binds it to engine.CountTenants over the connection the startup check used.
	//
	// It is called on every dispatch tick, but ONLY when rlsBypassReasons is
	// non-empty -- that is, on a connection where serving two tenants is the
	// failure D82 refuses at startup. A worker subject to the policies never
	// calls it and pays nothing (cleat#3773).
	countTenantsForIsolation func(context.Context) (int, error)

	// storeFactory opens a store scoped to a particular tenant. Execution uses
	// it; the loops above do not.
	//
	// When it is nil -- tests, and any embedding that never set one -- there is
	// no way to route, so executeWorkflow falls back to `store` and refuses
	// anything outside storeTenantID, which is what it did before routing
	// existed.
	storeFactory engine.StoreFactory

	// taskQueues is what `store` was opened with; a tenant-scoped store has to
	// poll the same set or it would see a different slice of the work.
	taskQueues []string

	// claimAcrossTenants makes the dispatch loop and the schedule loop serve
	// every tenant rather than only the worker's own, by rotating through the
	// tenant list and working under each tenant's own store (claimRotating,
	// dueSchedulesByTenant). On by default (--claim-across-tenants) and it needs
	// no database grant. It takes effect only where the worker can rotate: a
	// store factory and a store that is an engine.TenantLister, which is
	// PostgreSQL and SQL Server but not MySQL, and not a sharded worker.
	// Otherwise each loop warns once and serves the worker's own tenant.
	claimAcrossTenants bool

	// claimTenantsPerTick bounds how many tenants one rotating tick polls.
	claimTenantsPerTick int
	// idlePassPeriod is the idle sleep after a completed empty pass over the tenant list, once the ladder
	// reaches maxIdleTicks (cleat#3552). Zero (the struct's zero value) is the per-tick backoff; the 30 s
	// default lives in the flag.
	idlePassPeriod time.Duration
	// idlePassChunkGap is the least wait between two continued chunks of one unfinished empty pass
	// (cleat#4712). Zero (the struct's zero value, and the flag's default) is the burst: the next chunk goes
	// straight on. A wake cuts the wait short. Reached only in by-pass mode (idleByPass).
	idlePassChunkGap time.Duration
	// idlePassPeriodPerTenant makes the by-pass sleep max(idlePassPeriod, this x tenant count) (cleat#4712).
	// Zero is the flat period. READ: idlePassPeriodFor.
	idlePassPeriodPerTenant time.Duration
	// idleAfter is the seam the dispatch loop's idle waits take their timer from: nil is time.After. A test
	// sets it to see every requested duration and to fire it without waiting. Only the idle sleep and the
	// chunk gap use it.
	idleAfter func(time.Duration) <-chan time.Time

	// tenantRotation is the cursor the claim resumes from. Worker-local: see
	// the type's doc for why there is no shared counter table.
	tenantRotation tenantRotation

	// The two "this worker cannot serve other tenants" warnings, one per loop.
	//
	// SEPARATE, and not merged now that they say nearly the same thing: the
	// two loops reach the answer independently, so one Once covering both
	// would report whichever fired first and silence the other -- leaving an
	// operator told that cron is narrowed with nothing said about dispatch, or
	// the reverse, according to which ticked first after boot.
	rotatingSchedulesUnavailableOnce sync.Once
	rotatingUnavailableOnce          sync.Once

	concurrency       int
	maxReclaimPerTick int

	// unservableBackoff is how long a run waits before it can be claimed again
	// after a worker released it for a sibling. Zero means
	// defaultUnservableBackoff. cleat#1710.
	unservableBackoff time.Duration

	// unservableWarned remembers when releaseForAnotherWorker last logged at
	// WARN for a (workflow, check) pair, so a run nobody can serve is reported
	// once per unservableWarnEvery instead of once per backoff. At the default
	// 5s backoff a single stuck run wrote ~17,000 identical WARN lines a day
	// (~23 MB). The counter cleat_workflow_releases_total still counts every
	// release. Keyed by workflow id + check; entries for runs that stop being
	// released are dropped when the map is swept in releaseForAnotherWorker.
	unservableWarned sync.Map

	// bgPlugins are the plugins implementing plugin.HasBackground, started by
	// Run once the health tracker and metrics exist. cleat#1347.
	bgPlugins []plugin.HasBackground

	// finalizeObservers are the plugins implementing plugin.HasFinalizeObserver
	// -- discovered the same way as bgPlugins, above. Called after a run
	// reaches "done" or "failed"; see that interface's doc comment for what
	// the hook does and does not guarantee. cleat#1715.
	finalizeObservers []plugin.HasFinalizeObserver

	// bgWg is main()'s waitgroup, NOT w.wg, and the difference is load
	// bearing. w.wg is awaited by Run itself with no timeout; bgWg is awaited
	// after Run returns, under a 30-second cap. A plugin loop is third-party
	// code that may not honour ctx promptly, and putting one on w.wg would let
	// it block shutdown indefinitely.
	bgWg                 *sync.WaitGroup
	maxQueued            int
	heartbeatInterval    time.Duration
	reclaimTimeout       time.Duration // 0 = derive from heartbeatInterval; see reclaimAfter
	heldReclaimFlag      time.Duration // --held-reclaim-after; see heldReclaim
	flushRetryWindow     time.Duration // 0 = engine.DefaultFlushRetryWindow; see --flush-retry-window
	pollInterval         time.Duration
	pluginRegistry       *engine.PluginRegistry
	pluginStreamRegistry *engine.PluginStreamRegistry

	// streamHub is the worker-local live tail of plugin stream chunks, shared
	// between the engines this worker builds and the SSE route that serves
	// them. cleat#1572.
	streamHub *engine.StreamHub

	tenantPools *plugin.TenantPools
	plugList    []*plugin.LoadedPlugin

	// privateHosts is the operator's --plugin-egress-allow-private set, carried
	// to every dbServiceCaller.
	privateHosts *pluginPrivateHosts

	// egress is a test-supplied guard, mirroring dbServiceCaller.egress and
	// carrying the same caveat: production never sets it, and
	// TestNoProductionCodeAllowsLoopbackEgress keeps it that way. It exists
	// because a test driving executeWorkflow builds a Worker rather than a
	// caller, so the caller's own field is out of reach from there.
	egress *engine.EgressGuard

	// fetchDial is an optional final dial, after the workflow fetch guard checks policy.
	fetchDial fetchDialFunc

	// serviceEndpoints maps a service name to its declaration, from
	// --service-endpoints and --services-file. Passed to every dbServiceCaller
	// this worker builds.
	serviceEndpoints map[string]serviceDecl

	// ambiguityLookup maps "service.operation" to its configured lookup
	// mapping, from --ambiguity-lookup. Passed to every dbServiceCaller this
	// worker builds, which implements engine.AmbiguityResolver against it.
	// Nil or empty means no resolver is registered at all -- see
	// executeWorkflow's WithAmbiguityResolver wiring, which is conditional on
	// this being non-empty, so a deployment that configures nothing pays
	// nothing (no resolver call on an ambiguity, same as before cleat#1984).
	ambiguityLookup map[string]ambiguityLookupEntry

	// idempotencyKeyOps is the set of "service.operation" keys declared
	// --idempotency-key-ops, from cleat#2897. Passed to every dbServiceCaller
	// this worker builds, which implements engine.IdempotencyKeyReplayer
	// against it. Nil or empty means no replayer is registered at all -- see
	// executeWorkflow's WithIdempotencyKeyReplayer wiring, conditional on
	// this being non-empty, same shape as ambiguityLookup above.
	idempotencyKeyOps map[string]bool

	// idempotencyKeyRetention is --idempotency-key-retention, passed to
	// engine.WithIdempotencyKeyRetention. Zero means
	// engine.DefaultIdempotencyKeyRetention -- this field is never zero in
	// practice because the flag default already sets it, but the engine
	// option's own zero-means-default behaviour is what a test building a
	// Worker directly, without going through flag parsing, falls back to.
	idempotencyKeyRetention time.Duration

	// egressAllow answers "which hosts may this tenant's workflows reach".
	// Nil denies every guest-initiated fetch. cleat#1565.
	egressAllow *engine.TenantEgressStore

	// serviceGrants answers "may this tenant call this service?" for a service
	// declared grants: required. Nil fails CLOSED. cleat#4515 S4.
	serviceGrants serviceGrantChecker

	// operatorEgress answers "which hosts may this DEPLOYMENT reach at all".
	// Egress needs both this and the tenant's permission. cleat#1565.
	operatorEgress *engine.HostAllowlist

	// workflowFetch is --enable-workflow-fetch: whether cleat_fetch is served at
	// all. Off, the engine gets no Fetcher. workflowFetchMaxBody is its response
	// cap; both are read only through workflowFetcherFor. cleat#3377.
	workflowFetch        bool
	workflowFetchMaxBody int64

	// servedCapabilityRows is this process's served form as rows for the pool capability
	// record (cleat#4946), computed once at startup by servedCalls and carried on the SIGHUP
	// re-registration so it is never recomputed.
	servedCapabilityRows []engine.CapabilityRow
	// servedCallIDs is the set of call.* ids this worker claims to serve right now, built
	// from the SERVED rows only (servedCallIDsFrom). The claim-time backstop (slice 3c)
	// checks a run's required ids against it.
	servedCallIDs map[string]bool

	// secrets resolves ${secret:name} in a DurableCall's request, on the way
	// out to the service. Nil leaves references as literal text -- the same
	// pass-through a worker started without CLEAT_SECRET_MASTER_KEY has always
	// had for plugins.
	secrets *engine.SecretStore

	// deploymentSecrets, secretsRing and payloadRing are cleat#2298 PR 2's
	// SIGHUP reload fields. deploymentSecrets is the counterpart to secrets
	// above -- not resolved through the plugin call path at all, but needed
	// here so reloadKeyRingsOnSIGHUP can run M4's candidate-opens-everything
	// check against it too, the same way it does against secrets.
	// secretsRing is the SAME *engine.ReloadableKeyRing secrets and
	// deploymentSecrets are both built around (main.go); payloadRing is the
	// one payloadEncryption is built around, or nil if payload encryption is
	// not configured on this worker at all (see loadPayloadEncryption's doc
	// comment: nil exactly when payloadEncryption is nil).
	deploymentSecrets *engine.DeploymentSecretStore
	secretsRing       *engine.ReloadableKeyRing
	payloadRing       *engine.ReloadableKeyRing

	// payloadKeyFile and payloadKeyFilePrevious are COPIES of
	// --encryption-key-file and --encryption-key-file-previous, taken once
	// at construction rather than read from the flags directly inside
	// reloadKeyRingsOnSIGHUP -- the same reason w.concurrency and
	// w.clusterConnectionBudget below are copies rather than *concurrency/
	// *clusterConnectionBudgetFlag reads: a test can build a *Worker with
	// whatever paths it wants, with no global flag to mutate and restore.
	payloadKeyFile         string
	payloadKeyFilePrevious string

	// payloadKeyVersions is the same kind of boot-time copy as the two
	// fields above, bundling cleat#3203's four --encryption-key-file-version
	// flags so reloadKeyRingsOnSIGHUP can pass them to loadPayloadKeyRing
	// unchanged on every call. Its zero value resolves to today's
	// hardcoded 2/1 defaults (payloadKeyVersions' own doc comment), so a
	// Worker built without setting this field -- every existing test --
	// behaves exactly as before cleat#3203. It also carries the retired-key
	// manifest path (cleat#4843), so every SIGHUP re-reads that manifest too.
	payloadKeyVersions payloadKeyVersions

	// afterSecretsRingMovedForTest, when set, runs inside
	// reloadKeyRingsOnSIGHUP's RegisterUnderKeyGate callback immediately
	// after secretsRing.Reload succeeds, before the callback returns nil.
	// It exists so a test can land a failure in RegisterUnderKeyGate's own
	// post-callback work (its commit on postgres/mssql, its lock release on
	// mysql) in the one window that matters: after the in-memory swap has
	// already happened. Nil in production.
	afterSecretsRingMovedForTest func()

	// Worker membership, and this worker's slice of the cluster connection
	// budget. cleat#1487.
	//
	// The registry and the membership loop exist on EVERY worker, because the
	// registry is also how a writer learns which secret keys the live workers
	// can open (cleat#1991). The connection share, and the budget fields that
	// feed it, are nil or zero unless --cluster-connection-budget is set: a
	// worker that was upgraded must not start resizing its pools against a
	// budget nobody configured -- the same opt-in rule the per-worker budget
	// follows.
	workerRegistry *engine.WorkerRegistry

	// internalAuthSecret is CLEAT_INTERNAL_AUTH_KEY, read once at startup --
	// cleat#2196's reaper-to-worker veto channel. Read unconditionally,
	// independent of whether THIS worker also serves --internal-addr: this is
	// the CLIENT half (reapOnce asking another worker before reclaiming its
	// run), and asking does not require answering. Empty disables the channel
	// for THIS worker's reaper, which falls back to its pre-#2196 unconditional
	// ReapStaleInstances -- the same behaviour every worker had before the
	// channel existed, and the correct one for any deployment that has not
	// opted in at all.
	internalAuthSecret string

	// membershipLastBeat is when the last membership tick succeeded, or, until the
	// first one does, when this worker registered (main sets it; a zero value would
	// mean a slow boot is never a lapse -- cleat#2167). Read and written only by the
	// membership loop's goroutine once that starts.
	membershipLastBeat        time.Time
	connectionShare           *connectionShare
	connectionBudgetParts     connectionBudget
	clusterConnectionBudget   int
	perWorkerConnectionBudget int

	ctx    context.Context
	cancel context.CancelFunc
	// hardStopCtx is cancelled at grace expiry (cleat#2287), before cancel() --
	// it aborts in-flight durable calls and suspends their runs so another
	// worker reclaims them without overlap, while the heartbeat and flusher
	// stay alive on ctx long enough to write the suspend back.
	hardStopCtx    context.Context
	hardStopCancel context.CancelFunc
	draining       atomic.Bool

	// pluginHealth is what /healthz reports about plugins, refreshed off the request path by
	// pluginHealthLoop. pluginHealthRunning holds the names whose Health() call is still running.
	pluginHealth atomic.Pointer[map[string]string]

	// dbReach is whether the database answers, as seen by every bounded call this worker makes; dbDialect
	// labels the metrics. cleat#2007.
	dbReach             dbReachability
	dbDialect           string
	pluginHealthRunning sync.Map
	wg                  sync.WaitGroup

	inflight sync.Map // map[workflowID]*engine.WorkflowInstance
	// heldSlots counts the runs in inflight that are held or waiting for a slot (cleat#4684); inflight still holds every one of them.
	heldSlots   heldSlots
	execEngines sync.Map // map[workflowID]*engine.Engine
	wasmCache   *wasmLRUCache

	// execCancel cancels one execution's own context, independent of every
	// other execution and of w.ctx. Still done for whatever DOES respect a
	// cancelled context between host calls -- checksum verification and
	// other engine-side reads that take Replay's own ctx argument directly --
	// but it is NOT what stops the next durable call; see fencedRuns below
	// for why and what does.
	//
	// The value is a *execRegistration, which carries the GENERATION it
	// belongs to and is a pointer -- comparable, which sync.Map's
	// CompareAndDelete requires and a bare context.CancelFunc is not. Both the
	// fence and deregistration have to tell one generation's entry from a
	// successor's for the same id; see execRegistration's doc comment
	// (cleat#2942).
	execCancel sync.Map // map[workflowID]*execRegistration

	// fencedRuns is set for a workflow ID the moment its fenced heartbeat
	// reports the run lost, and is what freshCall actually refuses on via
	// WithCanStartNewWork.
	//
	// NOT execCtx cancellation, despite that being the first mechanism this
	// shipped with and despite a comment at this file's Replay call site
	// having claimed for a time that cancelling execCtx "is what actually
	// stops a fenced-out execution from making one more outbound call".
	// Measured 2026-09-22 with TestAFencedExecutionMakesNoFurtherCallsAndASecondWorkerFinishesTheWorkflow
	// (cmd/cleat-worker/fenced_execution_acceptance_test.go): a real guest's
	// SECOND DurableCall, issued after execCancel() had already fired for
	// its run, still reached the service. engine/wasmtime_hostfuncs.go's
	// registerCleatCall builds every host call's context from
	// context.Background() (`ctxWithMem(context.Background(), buf)`), not
	// from whatever ctx Replay was given -- wasmtime's Go bindings cannot
	// observe a live context's cancellation mid fn.Call (see this repo's
	// CLAUDE.md on wazero's identical limitation), so nothing durable_call's
	// dispatch reaches was ever going to see execCtx.Done() close. A unit
	// test that hands freshCall an already-cancelled context directly
	// (engine/can_start_new_work_test.go) cannot catch this, because it
	// skips exactly the layer that drops the context.
	//
	// canStartNewWork is a plain Go function call, not a context, so it has
	// no such gap -- decision 2 (worker-wide presumed loss) was never
	// affected by this. fencedRuns reuses that same proven call site for
	// decision 1, scoped to the one run rather than every run this worker
	// holds.
	//
	// cleat#2942: the value is the generation this marker belongs to, not an
	// empty struct, so a run's own teardown can CompareAndDelete exactly its
	// own marker. A predecessor deregistering must not clear a marker a
	// successor for the same id set.
	fencedRuns sync.Map // map[workflowID]int64

	// lastHeartbeatOK is the UnixNano of the last heartbeatAndFenceInFlight
	// call that could actually ask the store -- a successful
	// HeartbeatBatchFenced, including the trivial case of zero in-flight
	// runs. cleat#2008 decision 2: an ERROR from that call does not advance
	// it, so heartbeatPresumedLost() below turns from false to true only
	// after heartbeats have been failing continuously for reclaimAfter(),
	// not on the first blip -- the same threshold ReapStaleInstances uses to
	// decide another worker may take this run.
	//
	// An atomic.Int64 rather than a mutex-guarded time.Time: it is written by
	// the single heartbeat loop goroutine and read by every execution
	// goroutine on every fresh durable call, so a lock-free read matters more
	// here than it does for execCancel above (Store/Load, rarely on the hot
	// path).
	//
	// Initialized in newWorker (or by the test constructors) to the worker's
	// start time -- never the zero Time -- so a worker whose heartbeat loop
	// has not ticked even once yet is not immediately presumed lost before
	// it has had any chance to prove otherwise.
	lastHeartbeatOK atomic.Int64

	// groupHeartbeatOK is lastHeartbeatOK for every tenant other than the
	// worker's own (cleat#3566): the UnixNano of the last beat that the
	// tenant's own store answered, keyed by tenant id. A tenant's runs are
	// presumed lost on THEIR group's silence (heartbeatPresumedLostFor), not on
	// another tenant's, so one tenant's pool being down does not make the
	// worker refuse new durable calls for every run it holds. A group never
	// answered starts from the earliest claim among its runs (claimedAfter),
	// and the entry is dropped when a tick sees none of its runs.
	groupHeartbeatOK sync.Map // map[tenantID]int64

	// heartbeatTickMu serialises heartbeatAndFenceInFlight. The heartbeat loop was its only caller and never overlapped itself; a held run's claim check (claimStillMine) is
	// a second, so two ticks can now be asked for at once. They must not run together: a check has to be answered by a tick that STARTED after the check was asked (a tick
	// that began before the wake cannot have seen a terminate that landed before it), and two ticks storing lastHeartbeatOK out of order would move it backwards.
	heartbeatTickMu sync.Mutex

	// claimedAfter is, per (workflow id, generation) in flight, an instant at or
	// BEFORE the claim that produced it: the start of the dispatch iteration that
	// made the claim call. A group's clock is seeded from the earliest of its
	// runs' values, because the reaper reclaims at claim + reclaimAfter and a
	// clock seeded any later (the first heartbeat tick, which is up to a
	// heartbeat interval after the claim) would presume the run lost after the
	// reaper may already have taken it -- the "longer window" that
	// heartbeatPresumedLost's doc rules out. Keyed by generation so a same-worker
	// re-claim's registration is never torn down by its predecessor's.
	claimedAfter sync.Map // map[engine.GenerationKey]int64

	// lastDBTrouble is the UnixNano of this worker's most recent database
	// round trip -- on the heartbeat OR the reaper path -- that failed or
	// did not return before dbCallDeadline. The reaper's own counterpart to
	// lastHeartbeatOK above, guarding a different decision with the OPPOSITE
	// default. heartbeatPresumedLost defaults optimistic (false, from
	// lastHeartbeatOK seeded to now): a delayed refusal to accept new work
	// is recoverable, and presuming loss too early costs nothing but idle
	// capacity. This defaults pessimistic instead: reclaiming a run out from
	// under a worker that is actually still alive is not recoverable by
	// trying again later, so a worker that has not yet PROVEN a full
	// reclaimAfter() window of clean database contact must not act on
	// anyone else's staleness. Seeded to the worker's own start time (see
	// newWorker and the test constructors), not the zero value, for exactly
	// that reason: a freshly started worker has demonstrated nothing about
	// its own database contact yet, and must earn the same window any other
	// worker's heartbeat would have to lapse before being called dead.
	// cleat#2005.
	lastDBTrouble atomic.Int64

	// dbTroubleSeen is set the first time recordDBTrouble runs, and never
	// cleared. lastDBTrouble is SEEDED to the start time (see its doc), so a
	// reaper tick inside the first reclaimAfter() window is closed by the gate
	// whether or not anything has gone wrong; this is what tells a start-up
	// tick from one that follows a real failure. cleat#3792.
	dbTroubleSeen atomic.Bool

	// startedAt is when this worker was constructed; the zero value (test
	// constructors) means "no start-up window", so the gate behaves as it always
	// did. See startingUp.
	startedAt time.Time

	// lastDBContactOK is the UnixNano of this worker's most recent CONFIRMED
	// successful, bounded database round trip -- heartbeat (busy, via
	// HeartbeatBatchFenced, or idle, via a DBPinger probe) or a successful
	// ReapStaleInstances. reapingIsSafe requires this to be recent, not just
	// lastDBTrouble to be old: those are different questions.
	// lastDBTrouble absent means "nothing has been recorded as having gone
	// wrong," which an idle worker with no DBPinger-capable store, or one
	// whose ticker simply has not fired yet, satisfies trivially without
	// ever having checked anything. lastDBContactOK absent means "nothing
	// has been recorded as having gone RIGHT," which cannot be satisfied by
	// silence -- only by an actual round trip returning success. cleat#2005's
	// follow-up review: a worker with zero in-flight runs made no database
	// call at all in heartbeatAndFenceInFlight's old early-return path, so
	// its lastDBTrouble stayed clean throughout a stall it never observed,
	// and its reaper reclaimed a run whose true holder was alive the whole
	// time. See reapingIsSafe.
	//
	// Left at its atomic.Int64 zero value (1970) rather than seeded in
	// newWorker: that is already the pessimistic starting point this needs
	// -- "no confirmed contact yet" -- so seeding it would only be able to
	// make it LESS pessimistic, which is the wrong direction for the same
	// reason lastDBTrouble is seeded to now rather than to the zero value.
	lastDBContactOK atomic.Int64

	// consecutiveReapSkips counts reaper ticks in a row that failed to
	// reclaim for a database reason -- either reapingIsSafe() was false, or
	// the stall probe or the reclaim call itself errored out -- reset to 0
	// only by a tick that completes with no error. See recordReapSkip,
	// which is the sole place this is mutated. Purely for observability:
	// reapOnce warns once this crosses reapSkipWarnThreshold, so a link
	// that is chronically slow or unreliable -- which keeps the grace
	// period from ever clearing, see reapingIsSafe's doc -- is visible as
	// "the reaper is not running," not silent. cleat#2005 follow-up review,
	// GAP3; widened to cover the error path in cleat#2193, which found the
	// two call sites disagreeing about what counted (see recordReapSkip's
	// doc for the mechanism).
	consecutiveReapSkips atomic.Int64

	// stallEpisodes tracks cleat#2006's suspected-database-stall suppression
	// state, one *stallSuppressionEpisode per reap unit -- keyed by shard
	// name for a MultiShard store, or by "" for a plain one. A sync.Map
	// rather than a plain map because reapOnce runs on its own loop
	// goroutine but shard names are not known until the store exists, so
	// there is no single point to pre-size a guarded map at construction.
	stallEpisodes sync.Map

	scheduleMu       sync.Mutex
	scheduleInterval time.Duration

	// Backpressure / circuit breaker state.
	consecutiveDBErrors int
	backoffUntil        time.Time
	circuitOpen         atomic.Bool

	// internalDefsRefreshed records, per tenant, when this worker last resolved
	// that tenant's internal definition names for the /metrics filter
	// (cleat#3001). Keyed on cacheTenantFor, so it tracks storeForTenant's own
	// first condition. See noteInternalDefs.
	internalDefsRefreshed sync.Map

	// Compaction settings.
	Metrics             *prometheus.Metrics
	compactionThreshold int
	// compactionSkips is the per-worker memory of runs whose sealed compaction
	// state this worker could not open (cleat#3853). It is built on first use
	// by compactionSkipSetFor, so every construction path has one.
	compactionSkips     *compactionSkipSet
	compactionSkipsOnce sync.Once
	// nowFunc is the clock compactionSkips uses. Nil means time.Now; tests set
	// it to advance the skip window without sleeping.
	nowFunc                 func() time.Time
	compactionInterval      time.Duration
	retentionInterval       time.Duration
	stallThreshold          time.Duration
	metricsSweepInterval    time.Duration
	keyExpiryWindow         time.Duration
	deadLetterRetentionDays int

	// schemaMigrator is the SAME *migration.Runner main() uses for the one-time
	// startup check (cleat#2117) -- reused rather than rebuilt, so a periodic
	// runtime recheck can never disagree with boot about what "current" means.
	// Nil in a Worker built without the full main() setup (most unit tests),
	// which schemaCheckLoop treats as "nothing to check" rather than a panic.
	schemaMigrator *migration.Runner
	// pluginSchemaDB is the pool the readiness recheck reads the plugin schema
	// through; nil means w.db. pluginDatabase is true when that is a separate
	// plugin database (cleat#4879), whose errors are built from SQLSTATE alone.
	pluginSchemaDB      *sql.DB
	pluginDatabase      bool
	schemaCheckInterval time.Duration
	// schemaBehind is read by healthReport() on every /readyz request without
	// touching the database -- set only by schemaCheckLoop, matching dbReach's
	// own "state already in memory" rule (see health.go's package doc).
	schemaBehind    atomic.Bool
	schemaStateMu   sync.Mutex
	schemaLastCheck migration.SchemaState
	schemaLastErr   error

	// Version GC. versionGCInterval is the switch: 0 means the sweep never
	// runs and GC is reachable only through cleatctl or the HTTP endpoint.
	// cleat#1315.
	versionGCInterval    time.Duration
	versionGCMinVersions int
	versionGCMaxAge      time.Duration

	memoryController *MemoryController
	// resident holds a run through a wait that is due soon instead of suspending it (cleat#4162). It is built for every worker and is a no-op unless
	// --resident-max-runs is above zero, so the drain and pressure paths below call it without asking whether it is on.
	resident                         *engine.ResidentSet
	maxRetries                       int
	memorySampleRetention            int
	retentionDays                    int
	completedWorkflowRetentionDays   int
	schemaName                       string
	disableChecksumVerification      *bool
	requireSignalAuth                *bool
	wasmMemoryMaxMB                  *int
	wasmInstructionLimit             *int
	wasmInstanceTimeout              time.Duration
	wasmDiskCache                    *engine.WasmDiskCache
	wasmCumulativeAllocationMaxBytes int64
	cumulativeAlloc                  atomic.Int64
	wasmtimeBackend                  engine.WasmBackend

	drainCh   chan struct{}
	drainOnce sync.Once

	// Encryption at rest for sensitive event payloads.
	encryption               *engine.PayloadEncryption
	encryptSensitivePayloads bool

	// Database connection for background operations.
	db *sql.DB

	// Batch flusher for higher throughput event persistence.
	flusherRegistry *engine.TenantFlusherRegistry

	// Per-workflow resource quotas.
	maxQuotaEvents          int
	maxQuotaChildren        int
	maxQuotaConcurrencyKeys int

	// Per-tenant quota: a schedule outlives the run that created it, so it
	// cannot be counted against one.
	maxQuotaSchedules int

	// Maximum wall-clock duration per workflow execution (0 = no limit).
	maxWorkflowDuration  time.Duration
	wasmWallClockCeiling time.Duration
	hostRetryBudget      time.Duration

	// childBindingOverride overrides the child binding policy for all tenants
	// on this worker. This is a worker-level, cross-tenant setting intended for
	// development/debugging only (e.g. "latest" forces all child workflows to
	// resolve to the latest version regardless of the compiled-in policy).
	childBindingOverride string

	// parentWakeCh is signaled when a workflow reaches a terminal status
	// (done/failed). The dispatch loop selects on this channel to skip its
	// idle sleep, waking immediately to claim the newly-ready parent.
	parentWakeCh chan struct{}

	// timerWakeCh is signaled (non-blocking, one token) when a run this worker suspended on a timer comes due, by timerNudge (cleat#4491), and when this worker's API accepted a
	// signal, by wakeIdleDispatch from handleSignal (cleat#4507), and when scheduleLoop created a run (cleat#4133). ONLY the idle backoff in dispatchLoop reads it, so that it polls then and not at the next rung of the ladder.
	// nil in a Worker built without it, which makes the send a no-op and the case never ready. The name predates the second producer and is kept: a rename touches main.go.
	timerWakeCh chan struct{}
	timerNudge  *dispatchNudger

	// reclaimWakeCh is signaled (non-blocking, one token) by reapOnce after a tick whose reclaim committed at least one run.
	// READ: the only receive is the idle `select` in dispatchLoop (grep -n 'reclaimWakeCh' cmd/cleat-worker/setup.go: this field, the send in reapOnce, that case).
	// READ (develop 2e073edf, the reaper section of reapOnce): before cleat#4719 reapOnce signaled none of parentWakeCh, notifyCh or timerWakeCh, so an idle worker claimed the run its own
	// reaper had just made ready up to one --idle-pass-period later; MEASURED 2026-12-02, CI job 143523639034 (run 46888713166, c6d91dca), TestAWorkerThatCannotDecryptAReplayReleasesTheRun at 1m0s.
	// READ: the send is in reapOnce, which runs on this worker's own reaper; no other worker's channel is touched, so another idle worker finds the run at its own next poll (UNMEASURED which claims first in a fleet).
	// READ: a nil channel in a select is never ready and a send to nil in a select with default takes the default, so a Worker built without it needs nothing.
	reclaimWakeCh chan struct{}

	// slotFreedCh is signaled (non-blocking, one token) when an execution
	// leaves w.inflight. A dispatch loop that found no free slot waits on it
	// instead of sleeping a whole --poll: a plain sleep cannot be woken by
	// anything, so a worker at its concurrency limit looked for work again only
	// at the next tick, however early the NOTIFY or the slot arrived
	// (cleat#4311: a resume took 355 to 412 ms at --concurrency 1 and 92 to 110 ms with the fix, --poll 500ms; the 69 to 99 ms of the diagnosis was a worker with a free slot). nil in
	// a Worker built without it, which makes the send below a no-op and the
	// wait a plain timer.
	slotFreedCh chan struct{}

	// notifyCh receives PostgreSQL NOTIFY events for dispatch wake-up.
	// nil when not using Postgres or when --notify-channel is empty —
	// a nil channel blocks forever in select, so the case is a no-op.
	notifyCh <-chan struct{}

	// Health check interval for watchdog.
	healthCheckInterval time.Duration

	// healthTracker records the last run time of each background loop for
	// watchdog monitoring and auto-restart.
	healthTracker healthTracker

	// loopFuncs maps loop names to restart functions for the watchdog.
	loopFuncs map[string]func()

	// loopCtxMap holds per-loop cancellation contexts for clean restart.
	loopCtxMap map[string]*loopContext

	loopMu sync.Mutex // protects loopFuncs and loopCtxMap from concurrent access
}

// DrainComplete returns a channel that is closed when the drain completes
// (all in-flight workflows have finished).
func (w *Worker) DrainComplete() <-chan struct{} {
	return w.drainCh
}

// inflightCount is how many runs this worker is executing right now.
func (w *Worker) inflightCount() int {
	n := 0
	w.inflight.Range(func(_, _ any) bool { n++; return true })
	return n
}

// completeDrain finishes a drain: closes DrainComplete and cancels the worker so the process exits. It runs
// once, from whoever first sees the drain complete (the dispatch loop, or gracefulShutdown), and never from
// a status request.
func (w *Worker) completeDrain() {
	w.drainOnce.Do(func() {
		if w.drainCh != nil {
			close(w.drainCh)
		}
		w.cancel()
	})
}

// shuttingDown reports whether the worker's lifetime has been cancelled. Anything that ends a run because
// this is true has not FAILED the run: see writeTerminalFailure.
func (w *Worker) shuttingDown() bool {
	return w.ctx.Err() != nil
}

// runWasStopped reports whether this execution was STOPPED rather than broken:
// the worker is shutting down, or the run was fenced out to a later generation.
//
// Both mean the segment's own outcome describes nothing about the workflow -- a
// fenced run's next durable call is refused (fencedRuns, via
// WithCanStartNewWork), and a shutting-down worker's guest was told to stop --
// so neither may be persisted as this run's result. The post-execute path has
// handled the shutdown half since cleat#2285: release, do not fail.
//
// cleat#2942 is the fence half of the same rule plus the PRE-EXECUTE reads,
// which had no guard at all. A fence cancels this execution's context
// (cleat#2008 fix 1), that cancellation lands on ordinary context-taking reads,
// and each of them turned it into a terminal failure -- which converts a
// hand-over into an application failure the caller cannot tell from a real one.
func (w *Worker) runWasStopped(wf *engine.WorkflowInstance) bool {
	return w.shuttingDown() || w.runIsFenced(wf.ID, wf.Generation)
}

// loadCompactionStateOrRelease reads a run's compaction state, and reports false
// when the run was released instead because the state could not be read.
//
// THE RUN MUST NOT BE REPLAYED WITHOUT IT, whatever the error. Compaction
// deletes the events it summarises from event_history in the transaction that
// writes the state (PostgresStore.CompactHistory), so after it the prefix of the
// history exists only in that column, and replaying the tail alone diverges from
// what the run already did. This used to log a warning and carry on with a nil
// state for every error (cleat#3774); it is the same rule the history load above
// follows, which is why the three branches mirror it:
//
//   - a connection error: the database is down, release and retry.
//   - ErrPayloadDecryption: this worker's key ring cannot open the state and one
//     that holds the right key can, so the run goes back to the queue for it.
//   - a stopped worker or a fenced-out run: released, not failed (cleat#2942).
//
// Anything else (a state that does not unmarshal, a query that failed) is logged
// at ERROR and the run is returned to the queue with a backoff. It is not failed
// terminally: nothing here says the run is wrong, only that this attempt could
// not read what it needs, and a retry is the only thing that can change that.
func (w *Worker) loadCompactionStateOrRelease(store interface {
	LoadCompactionState(ctx context.Context, workflowID string) (*engine.CompactionState, error)
}, wf *engine.WorkflowInstance) (*engine.CompactionState, bool) {
	cs, err := store.LoadCompactionState(w.ctx, wf.ID)
	if err == nil {
		return cs, true
	}
	if isConnectionError(err) {
		w.logger.WarnContext(context.Background(), "DB down loading compaction state", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		w.releaseWorkflow(wf)
		return nil, false
	}
	if errors.Is(err, engine.ErrPayloadDecryption) {
		w.releaseForAnotherWorker(wf, fmt.Sprintf("compaction state load: %v", err), "compaction_state_decrypt")
		return nil, false
	}
	if w.releaseIfStopped(wf, "compaction state load", err) {
		return nil, false
	}
	w.logger.ErrorContext(context.Background(), "failed to load compaction state; not replaying without it, returning the run to the queue",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	w.returnToQueueAfterBackoff(wf)
	return nil, false
}

// releaseIfStopped releases wf and reports whether it did, when this execution
// was stopped rather than broken. Callers invoke it from an error path, before
// recording any failure: a stopped execution's error describes the stopping,
// not the run.
//
// "what" names the point of failure for the log, so a hand-over is visible
// where it happened rather than only as an absence of failures.
func (w *Worker) releaseIfStopped(wf *engine.WorkflowInstance, what string, err error) bool {
	if !w.runWasStopped(wf) {
		return false
	}
	w.logger.InfoContext(context.Background(),
		"run was stopped rather than failing: releasing it for another worker instead of recording a failure",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "at", what,
		"shutting_down", w.shuttingDown(), "fenced", w.runIsFenced(wf.ID, wf.Generation), "error", err)
	w.releaseWorkflow(wf)
	return true
}

// shutdownTailDuration is how long gracefulShutdown waits after the hard-stop
// for the aborted runs to unwind and write their suspend back, before it
// releases whatever did not unwind and cancels (cleat#2287). It is short on
// purpose: the suspend write is one DB round-trip once the guest's error path
// has drained its defers, and the whole point is to hand the run to worker B
// promptly rather than to wait out a guest that is not coming back.
const shutdownTailDuration = 2 * time.Second

// gracefulShutdown is what SIGTERM and SIGINT run (cleat#2285). It stops claiming, then waits for the runs
// already in flight to finish, and only cancels the worker when that is done, when the grace has elapsed, or
// when force is closed (a second signal: the operator who presses ^C twice means it). It returns why.
//
// w.ctx stays alive during the wait. That is the whole difference from cancelling on the signal: heartbeats
// keep the runs' fences valid, the API keeps answering /readyz (503 draining), and a run that completes does
// so on a live worker and finalizes normally. The kubelet's own grace period is the backstop for a guest
// that never returns: SIGKILL at the end of it, the same as any crash.
//
// At grace expiry it hard-stops rather than cancelling outright (cleat#2287):
// it cancels hardStopCtx, which aborts the in-flight durable calls and makes
// their runs suspend instead of failing or completing, then waits a short tail
// for the suspend writes to land while the heartbeat and flusher are still
// alive, releases whatever did not unwind, and only then cancels. That is what
// keeps worker B's reclaim of an aborted run from overlapping A's still-running
// call.
func (w *Worker) gracefulShutdown(grace time.Duration, force <-chan struct{}) string {
	w.draining.Store(true)
	// A held run is in flight, so a drain that waited for it would wait for its wake. Send every one back and refuse any that follows (cleat#4162).
	w.resident.Drain()
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	hardStopped := false
	for {
		if w.inflightCount() == 0 {
			w.completeDrain()
			return "every in-flight run finished"
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			if w.hardStopCancel == nil {
				// No hard-stop wired (a test worker, or a caller that never
				// set one): the pre-cleat#2287 cancel-immediately behaviour.
				w.cancel()
				return fmt.Sprintf("the %v grace period ended with runs still in flight", grace)
			}
			if !hardStopped {
				// Grace elapsed: hard-stop the in-flight calls (abort + suspend),
				// then give the aborted runs a short tail to write their suspend
				// back before the fences are torn down.
				w.hardStopCancel()
				hardStopped = true
				deadline.Reset(shutdownTailDuration)
				continue
			}
			// Tail elapsed: cancel. The runs the hard-stop aborted have by now
			// suspended and requeued themselves; a run that did not unwind stays
			// fenced, and a finalize still in flight comes back context-cancelled
			// and is released by the writeTerminalFailure path -- so there is
			// nothing here to release, and a bespoke release would race those
			// writes (cleat#2287, measured as scenario d ending "done").
			w.cancel()
			return fmt.Sprintf("the %v grace period ended with runs still in flight", grace)
		case <-force:
			w.cancel()
			return "a second signal"
		case <-w.ctx.Done():
			return "the worker was already stopping"
		}
	}
}

// getLoopCtx returns the per-loop context for the named background loop.
// If no per-loop context has been set up yet (initial startup), it falls
// back to the worker-level context so that shutdown still works.
func (w *Worker) getLoopCtx(name string) context.Context {
	w.loopMu.Lock()
	lc, ok := w.loopCtxMap[name]
	w.loopMu.Unlock()
	if ok {
		return lc.ctx
	}
	return w.ctx
}

// initLoopCtx creates a cancellable per-loop context and registers the loop
// for watchdog monitoring. The done channel is closed by launchLoop when the
// goroutine exits.
//
// The map write is under loopMu, which it was not when this was a closure
// inside Run. That was not academic: Run initialises nine loops, launches them,
// and *then* calls this again for the watchdog -- so an unlocked write ran
// while nine goroutines were already up, and getLoopCtx reads the same map
// under the lock. A worker died of it in the cluster job:
//
//	fatal error: concurrent map read and map write
//	main.(*Worker).getLoopCtx        setup.go:1070
//	main.(*Worker).reaperLoop        setup.go:1868
//
// "concurrent map read and map write" is a runtime fatal, not a panic, so
// withPanicRecovery cannot catch it and the process dies -- which is what
// crash-looped cleat-worker-3.
//
// A method rather than a closure so it can be called from a test that runs it
// against a live reader under -race.
func (w *Worker) initLoopCtx(name string) {
	w.initLoopCtxUnmonitored(name)
	w.healthTracker.registerLoop(name)
}

// initLoopCtxUnmonitored is initLoopCtx without the health-tracker
// registration -- for a loop that launchLoop always starts (so it still
// needs a loopCtxMap entry, or launchLoop's map lookup panics on a nil
// *loopContext), but that may permanently no-op depending on configuration.
//
// cleat#2004: versionGCLoop is launched unconditionally, and returns at once
// when --version-gc-interval is 0, the default -- before ever calling
// setInterval or recordRun. initLoopCtx's unconditional registerLoop still
// ran, so healthTracker.staleLoops() flagged a loop that was never going to
// run again, and /healthz turned 503 about two minutes after every default
// worker started (maxAge with no interval set is 120s). versionGCLoop calls
// w.healthTracker.registerLoop itself, at the same point it already calls
// setInterval -- once it has confirmed it is actually going to keep running,
// not before. A loop that is registered without ever running is exactly the
// state a health tracker exists to complain about; the bug was registering
// one that had already decided not to.
func (w *Worker) initLoopCtxUnmonitored(name string) {
	ctx, cancel := context.WithCancel(w.ctx)
	lc := &loopContext{
		ctx:    ctx,
		cancel: cancel,
		done:   make(chan struct{}),
	}
	w.loopMu.Lock()
	w.loopCtxMap[name] = lc
	w.loopMu.Unlock()
}

// registerLoopFunc records a loop's restart function under loopMu.
//
// Same reasoning as initLoopCtx: these assignments interleave with launchLoop
// calls, so by the time the later ones run several goroutines exist. restartLoop
// reads loopFuncs under the lock, and it is only reached from the watchdog --
// which starts last -- so this half was not yet reachable in practice. It is
// the same latent shape and costs one helper to close.
func (w *Worker) registerLoopFunc(name string, fn func()) {
	w.loopMu.Lock()
	w.loopFuncs[name] = fn
	w.loopMu.Unlock()
}

// launchLoop starts a background loop goroutine and ensures the per-loop
// done channel is closed when the goroutine exits. This makes the initial
// launch consistent with the restart path (restartLoop), eliminating the
// 5-second timeout on the first watchdog restart.
// The done channel is captured at call time so that if restartLoop swaps
// the loopCtxMap entry before this goroutine exits, we still close the
// correct (original) channel.
func (w *Worker) launchLoop(name string, fn func()) {
	w.wg.Add(1)
	w.loopMu.Lock()
	done := w.loopCtxMap[name].done
	w.loopMu.Unlock()
	go func() {
		defer close(done)
		w.withPanicRecovery(name, fn)()
	}()
}

func (w *Worker) Run() {
	// Initialize the global time seed so the first workflow execution
	// (before the dispatch loop updates it) sees a real wall clock.
	engine.UpdateNowMs()

	// Initialize health tracker and loop registry for watchdog.
	w.healthTracker = newHealthTracker()
	w.loopFuncs = make(map[string]func())
	w.loopCtxMap = make(map[string]*loopContext)

	// Here rather than at the end of Run, and rather than in main() where it
	// used to be. It has to be after the health tracker exists, and it should
	// be as early after that as possible: the loops previously started ~124
	// lines earlier in main(), so they had a head start over the dispatch loop.
	// Starting them before the worker loops launch keeps that ordering as close
	// to what it was as the health tracker allows. cleat#1347.
	w.startPluginBackground()

	// One database probe before any loop, so /readyz has an answer as soon as the first probe returns
	// instead of waiting a whole heartbeat interval, and a database that is down at boot is reported
	// (`database unreachable`) rather than silent. A store with no DBPinger (test doubles only) has no
	// probe, and /readyz reports it as "starting": nothing here can prove it reachable. cleat#2007.
	if pinger, ok := w.store.(engine.DBPinger); ok {
		_ = w.probeBoundedCall(pinger.PingDB)
	}

	initLoopCtx := w.initLoopCtx
	initLoopCtx("heartbeat")
	initLoopCtx("reaper")
	initLoopCtx("concurrency_key_reaper")
	// tenant_pool_reaper's initLoopCtx moved below, next to the same
	// w.hasReapablePools() guard that decides whether it is registered and
	// launched at all -- see that guard's comment, and cleat#2004.
	initLoopCtx("dispatch")
	initLoopCtx("schedule")
	initLoopCtx("memory_reload")
	initLoopCtx("internal_defs_sweep")
	initLoopCtx("plugin_health")
	initLoopCtx("memory_cleanup")
	initLoopCtx("retention")
	// version_gc is launched unconditionally below but no-ops when
	// --version-gc-interval is 0, the default -- initLoopCtxUnmonitored
	// still gives launchLoop the context entry it needs without telling the
	// health tracker to expect a run. versionGCLoop registers itself once it
	// knows it is actually going to keep running. cleat#2004.
	w.initLoopCtxUnmonitored("version_gc")
	// schema_check (cleat#2264) is the same shape: launched unconditionally,
	// no-ops when w.schemaMigrator is nil (a Worker built without the full
	// main() setup, which most unit tests are).
	w.initLoopCtxUnmonitored("schema_check")
	initLoopCtx("compaction")
	if *metricsSweepInterval > 0 {
		initLoopCtx("metrics_sweep")
	}
	// Conditional on the same thing that launches it below. A loop launched
	// without its context has no entry in getLoopCtx, so it can never be
	// cancelled or restarted by the watchdog -- which is what
	// TestEveryPreparedLoopIsLaunched caught here.
	if w.workerRegistry != nil {
		initLoopCtx("worker_membership")
	}

	// Background heartbeat goroutine.
	w.registerLoopFunc("heartbeat", w.heartbeatLoop)
	w.launchLoop("heartbeat", w.heartbeatLoop)

	// Worker membership and the cluster connection share. cleat#1487.
	//
	// Launched on every worker, since the registry carries the secret keys it
	// can open (cleat#1991). Only the connection share is opt-in, and the loop
	// leaves it alone when --cluster-connection-budget is not set.
	if w.workerRegistry != nil {
		w.registerLoopFunc("worker_membership", w.workerMembershipLoop)
		w.launchLoop("worker_membership", w.workerMembershipLoop)
	}

	// Background zombie reaper goroutine.
	w.registerLoopFunc("reaper", w.reaperLoop)
	w.launchLoop("reaper", w.reaperLoop)

	// Background concurrency key reaper goroutine (Feature 5).
	w.registerLoopFunc("concurrency_key_reaper", w.concurrencyKeyReaperLoop)
	w.launchLoop("concurrency_key_reaper", w.concurrencyKeyReaperLoop)

	// Background tenant-pool reaper. cleat#1470.
	//
	// LAUNCHED only when there is something to reap. There are two independent
	// sources of per-tenant pools and a worker can have either, both or
	// neither:
	//
	//   - plugin.TenantPools, built solely under --tenant-isolation=role,
	//     which is PostgreSQL-only.
	//   - the store factory itself, on MySQL and SQL Server, where a tenant's
	//     RLS or database makes a shared pool impossible. cleat#1928.
	//
	// The second used to have no reaper at all, so a MySQL or SQL Server worker
	// held a pool for every tenant it had ever served until the process ended
	// -- the asymmetry was invisible from either side, because each of the two
	// looked complete on its own.
	//
	// A loop that ticks forever over neither is a health-tracked goroutine
	// reporting success for doing nothing, which is why this is still a guard
	// rather than an unconditional launch.
	//
	// initLoopCtx is INSIDE the guard, with registerLoopFunc and launchLoop --
	// all three, or none. TestEveryPreparedLoopIsLaunched caught the version of
	// this with the launch inside the guard and no initLoopCtx at all: the
	// loop ran with no entry in the loop-context map, so the watchdog could
	// neither cancel nor restart it. "Preparing a context for a loop that is
	// not launched is harmless" used to be this comment's conclusion, and
	// cleat#2004 found the half that isn't: initLoopCtx also registers the
	// loop with the health tracker, so a worker with no reapable pools
	// registered a loop that would never run and never recordRun, and
	// staleLoops() flagged it forever once maxAge (120s, no interval ever
	// set) passed -- /healthz turned 503 about two minutes after every such
	// worker started. Moving initLoopCtx inside the same guard as the launch
	// it was already conditioned on keeps the watchdog's invariant
	// (never launch without a context) and drops the health tracker's false
	// positive: unregistered is the correct state for a loop that is not
	// running, same as metrics_sweep and worker_membership above, which
	// already gate their initLoopCtx this way.
	if w.hasReapablePools() {
		initLoopCtx("tenant_pool_reaper")
		w.registerLoopFunc("tenant_pool_reaper", w.tenantPoolReaperLoop)
		w.launchLoop("tenant_pool_reaper", w.tenantPoolReaperLoop)
	}

	// Dispatch loop.
	w.registerLoopFunc("dispatch", w.dispatchLoop)
	// Before either loop runs, so the answer is in the log above the first
	// tick rather than inside it.
	w.reportCrossTenantCapability()

	w.launchLoop("dispatch", w.dispatchLoop)

	// Cron schedule loop.
	w.registerLoopFunc("schedule", w.scheduleLoop)
	w.launchLoop("schedule", w.scheduleLoop)

	// Plugin health cache for /healthz (cleat#2168): Health() runs here, never on a request.
	w.registerLoopFunc("plugin_health", w.pluginHealthLoop)
	w.launchLoop("plugin_health", w.pluginHealthLoop)

	// Memory estimate reload loop.
	w.registerLoopFunc("memory_reload", w.memoryReloadLoop)
	w.launchLoop("memory_reload", w.memoryReloadLoop)

	// Internal-definition sweep loop (cleat#3001). Re-resolves each tenant's
	// internal definition names for the /metrics filter, so a definition
	// TIGHTENED to internal after its last execution is still hidden rather than
	// named until the process restarts. See sweepInternalDefs.
	w.registerLoopFunc("internal_defs_sweep", w.internalDefsSweepLoop)
	w.launchLoop("internal_defs_sweep", w.internalDefsSweepLoop)

	// Memory sample cleanup loop.
	w.registerLoopFunc("memory_cleanup", func() { w.memoryCleanupLoop(w.memorySampleRetention) })
	w.launchLoop("memory_cleanup", func() { w.memoryCleanupLoop(w.memorySampleRetention) })

	// Retention loop.
	w.registerLoopFunc("retention", func() { w.retentionLoop(w.retentionDays, w.completedWorkflowRetentionDays, w.deadLetterRetentionDays) })
	w.launchLoop("retention", func() { w.retentionLoop(w.retentionDays, w.completedWorkflowRetentionDays, w.deadLetterRetentionDays) })

	// Runtime schema-version recheck (cleat#2264).
	w.registerLoopFunc("schema_check", w.schemaCheckLoop)
	w.launchLoop("schema_check", w.schemaCheckLoop)

	// Version GC. Separate loop rather than a fourth arm of retentionLoop:
	// its interval is its own flag, it is off by default while --retention-days
	// is on, and the health tracker reports per-loop -- folding it in would
	// make "retention is running" mean two different things.
	w.registerLoopFunc("version_gc", w.versionGCLoop)
	w.launchLoop("version_gc", w.versionGCLoop)

	// Metrics sweep loop.
	//
	// Same shape as cleat#877 below, one layer out: the four queries this
	// publishes were written, an interface to reach them was declared in
	// metrics_store.go -- and nothing ever called it. Everything existed
	// except the caller, so cleat_workflows_stuck, the event-history gauges
	// and the concurrency-key gauge emitted no series at all. An OTel gauge
	// never Set is absent rather than zero, so an alert on any of them could
	// never fire. cleat#1317.
	if w.metricsSweepInterval > 0 {
		w.registerLoopFunc("metrics_sweep", w.metricsSweepLoop)
		w.launchLoop("metrics_sweep", w.metricsSweepLoop)
	}

	// Compaction loop.
	//
	// This line did not exist until cleat#877, and its absence was the whole
	// defect: compactionLoop has been defined and never started since it was
	// written -- at 0d006730^ it was likewise defined and never called, so
	// history compaction had NEVER run in any deployment.
	//
	// Everything around it was already here, which is what made it invisible:
	// the --compaction-threshold and --compaction-interval flags, both plumbed
	// through main.go; GetCompactionCandidates on all three dialects;
	// CompactWorkflowHistory; extractCompactionState's fuzz test;
	// compactionLoop's own unit tests; the health tracker's "compaction"
	// interval; and initLoopCtx("compaction") three lines up, preparing a
	// context for a goroutine nothing spawned.
	w.registerLoopFunc("compaction", w.compactionLoop)
	w.launchLoop("compaction", w.compactionLoop)

	// Watchdog loop for background loop health monitoring.
	if w.healthCheckInterval > 0 {
		initLoopCtx("watchdog")
		w.registerLoopFunc("watchdog", w.watchdogLoop)
		w.launchLoop("watchdog", w.watchdogLoop)
	}

	w.logger.InfoContext(w.ctx, "running", "worker_id", w.id)

	<-w.ctx.Done()

	// Graceful shutdown: wait for in-flight workflows.
	w.logger.InfoContext(w.ctx, "waiting for in-flight workflows to complete", "worker_id", w.id)
	w.wg.Wait()
}

// startPluginBackground starts each plugin's background loop, here rather than
// in main(), so that a panic in one reaches the health tracker and the
// background-loop metric. cleat#1347.
//
// They were started 124 lines before the *Worker existed, which put them
// outside all three of withPanicRecovery, healthTracker.recordPanic and
// Metrics.RecordBackgroundLoop -- so a panicking plugin loop stopped that
// plugin's background work, logged, and was invisible to /healthz and to
// monitoring. An operator found out by reading logs.
//
// DELIBERATELY NOT REGISTERED WITH initLoopCtx OR THE WATCHDOG, and this is
// the part that needs stating rather than looking like an omission.
//
// Staleness is a heartbeat model: isStale falls back to registeredAt when a
// loop has no lastRun entry and calls it stale after 120s, and recordRun is
// what clears it. plugin.HasBackground.Run(ctx) has no access to the health
// tracker, so it can never call recordRun -- a registered plugin loop would be
// permanently stale from 120 seconds after startup however healthy it is.
// With --health-check-interval defaulting to 30s the watchdog would then
// cancel its context and restart it twice a minute, forever. A plugin that
// sleeps between iterations -- scheduledbackup, scheduler -- would be
// interrupted mid-sleep and re-entered, which is a worse failure than the
// blindness this fixes, arriving as the fix.
//
// So a stopped plugin loop is still not restarted. Making that work needs
// plugins to be able to heartbeat, which is an addition to plugin.Environment
// and an obligation on plugin authors: a design decision, not a follow-through.
//
// The metric name is prefixed rather than bare, so a plugin cannot collide
// with a worker loop -- "dispatch" is taken.
func (w *Worker) startPluginBackground() {
	for _, bg := range w.bgPlugins {
		bg := bg
		name := "plugin:" + bg.Info().Name
		if w.bgWg != nil {
			w.bgWg.Add(1)
		}
		go func() {
			if w.bgWg != nil {
				defer w.bgWg.Done()
			}
			defer func() {
				if r := recover(); r != nil {
					w.healthTracker.recordPanic(name)
					if w.Metrics != nil {
						w.Metrics.RecordBackgroundLoop(context.Background(), name, "panic")
					}
					w.logger.ErrorContext(context.Background(),
						"PANIC in plugin background worker — this plugin's background work has stopped; the worker continues",
						"worker_id", w.id, "plugin", bg.Info().Name,
						"error", r, "stack", string(debug.Stack()))
				}
			}()
			if err := bg.Run(w.ctx); err != nil {
				if w.Metrics != nil {
					w.Metrics.RecordBackgroundLoop(context.Background(), name, "error")
				}
				w.logger.ErrorContext(context.Background(), "plugin background worker exited",
					"worker_id", w.id, "plugin", bg.Info().Name, "error", err)
			}
		}()
	}
}

// maxIdleTicks caps the dispatch loop's progressive idle backoff at
// maxIdleTicks * pollInterval. In by-pass mode (idleByPass) it is the number of rungs: from the
// maxIdleTicks-th completed empty pass on, the sleep is --idle-pass-period instead (or --idle-pass-period-per-tenant x the tenant count, when that is longer; cleat#4712).
//
// Package-scoped rather than function-local so a test can bind to the real
// value instead of a copy: TestTheRunnableCountIsAskedOnlyAtFullBackoff asserts
// the runnable count is asked exactly once per idle streak, which is only
// meaningful against the same number the loop uses.
const maxIdleTicks = 6

// idleSleep is the idle branch's sleep for rung idleTicks (already incremented). Without by-pass it is
// exactly the pre-cleat#3552 expression, cap included. With by-pass and a positive period, rungs
// 1..maxIdleTicks-1 are unchanged and every rung from maxIdleTicks on is the period. A zero period
// never yields a zero sleep.
func idleSleep(idleTicks int, poll, period time.Duration, byPass bool) time.Duration {
	if byPass && period > 0 && idleTicks >= maxIdleTicks {
		return period
	}
	if idleTicks > maxIdleTicks {
		idleTicks = maxIdleTicks
	}
	return time.Duration(idleTicks) * poll
}

// idlePassPeriodFor is the by-pass sleep from rung maxIdleTicks on: the flat period, or perTenant x tenants
// when that is longer (cleat#4712). perTenant <= 0, an unknown tenant count (<= 0) and a zero period leave
// the period as it is, so every default is today's behaviour. The product saturates at MaxInt64/2 so that
// the health tracker's 6x interval (healthTracker.isStale) cannot overflow.
func idlePassPeriodFor(period, perTenant time.Duration, tenants int) time.Duration {
	if perTenant <= 0 || tenants <= 0 || period <= 0 {
		return period
	}
	const ceiling = time.Duration(math.MaxInt64 / 2)
	scaled := ceiling
	if perTenant <= ceiling/time.Duration(tenants) {
		scaled = perTenant * time.Duration(tenants)
	}
	return max(period, scaled)
}

// effectiveIdlePassPeriod is the by-pass period now: --idle-pass-period, raised to
// --idle-pass-period-per-tenant x the tenant count the last rotating tick saw.
func (w *Worker) effectiveIdlePassPeriod() time.Duration {
	return idlePassPeriodFor(w.idlePassPeriod, w.idlePassPeriodPerTenant, w.tenantRotation.count())
}

// after is time.After through the idleAfter seam.
func (w *Worker) after(d time.Duration) <-chan time.Time {
	if w.idleAfter != nil {
		return w.idleAfter(d)
	}
	return time.After(d)
}

// idleWait is the dispatch loop's one idle wait: d, cut short by shutdown (stop) or by any of the four
// wakes (woke), after which the caller resets its ladder and polls now.
func (w *Worker) idleWait(d time.Duration) (stop, woke bool) {
	select {
	case <-w.ctx.Done():
		return true, false
	case <-w.parentWakeCh:
		return false, true // reset backoff, poll immediately
	case <-w.notifyCh:
		return false, true // PostgreSQL NOTIFY: reset backoff, poll immediately
	case <-w.timerWakeCh:
		return false, true // a timer this worker suspended came due (cleat#4491), or this worker accepted a signal (cleat#4507), or its schedule loop created a run (cleat#4133): poll now, not at the next rung of the ladder
	case <-w.reclaimWakeCh:
		return false, true // READ: reclaimWakeCh field doc above (cleat#4719): this worker's reaper reclaimed a run; the loop polls now
	case <-w.after(d):
		return false, false
	}
}

// idleByPass reports whether the idle backoff counts passes. It needs a positive period,
// claim-across-tenants on, and a rotating claim that has actually run (not the fallback: MySQL,
// sharded workers, no store factory).
func (w *Worker) idleByPass() bool {
	return w.idlePassPeriod > 0 && w.claimAcrossTenants && w.tenantRotation.active()
}

// dispatchHealthInterval is the interval dispatchLoop registers with the health tracker, which calls a
// loop stale after 6x it (healthTracker.isStale). Without by-pass it is --poll, as before. With
// by-pass the longest idle gap between two ticks is the period plus the tick's own work, so this
// returns period/maxIdleTicks + poll: six of those are the period plus 6x --poll of margin.
func dispatchHealthInterval(poll, period time.Duration, byPass bool) time.Duration {
	if !byPass || period <= 0 {
		return poll
	}
	return period/maxIdleTicks + poll
}

// wakeIdleDispatch puts one token on timerWakeCh without blocking, so the idle backoff in dispatchLoop polls now instead of at the next rung of its ladder. A token already waiting
// absorbs this one (the loop polls once for both). A nil channel is a no-op (a send to a nil channel in a select with a default takes the default). So is a nil Worker: handleSignal
// cannot pass one (it reads s.worker before it reaches the call), so that check is for a future call site and not for a reachable case.
//
// cleat#4507: handleSignal calls it after the store accepted a signal, so a SUSPENDED signal wait on this worker is claimed then, on every dialect. Before it, on MySQL and SQL Server
// (no NOTIFY, so notifyCh is nil) the wait was claimed at the loop's next empty-claim tick. It reaches only this worker's idle loop: another worker behind the same load balancer keeps its
// ladder, and a run this worker holds in memory (residency) is not woken by it either: a held wait rechecks the store on its own --poll (config.go, --resident-max-runs).
func (w *Worker) wakeIdleDispatch() {
	if w == nil {
		return
	}
	select {
	case w.timerWakeCh <- struct{}{}:
	default: // a token is already waiting, or there is no channel: the loop polls once for both, or at its next rung as it always did
	}
}

func (w *Worker) dispatchLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("dispatch", w.pollInterval)

	// Keep the global time seed fresh for workflow sessions.
	engine.UpdateNowMs()

	const maxBatchSize = 20 // cap claims per query to avoid oversized batches
	idleTicks := 0
	// healthPeriod is the by-pass period the health interval was last set for; 0 = not widened yet.
	var healthPeriod time.Duration

	for {
		// A backstop for every `continue` below that leaves a claim pass early: a reservation never outlives the pass that made it (cleat#4684).
		w.heldSlots.endClaim()
		// When the worker is shutting down (context cancelled) or
		// draining, stop claiming new work and wait for in-flight
		// workflows to finish so events can be flushed cleanly.
		if w.ctx.Err() != nil || w.draining.Load() {
			if !w.draining.Load() {
				w.draining.Store(true)
				w.logger.InfoContext(w.ctx, "shutdown signal received; draining in-flight workflows", "worker_id", w.id)
			}
			// Idempotent, and here as well as in gracefulShutdown because a cordon (POST /api/admin/drain) drains without it (cleat#2285).
			w.resident.Drain()
			// A run waiting at the wake gate is not in the set; it sees draining and refuses.
			w.heldSlots.signal()
			inflight := 0
			w.inflight.Range(func(_, _ any) bool { inflight++; return true })
			// After the count, not before: the only w.inflight.Store is in this goroutine's claim path (below), so nothing adds a run while this branch runs, and
			// the value read here is at most the count, and 0 on the pass that returns. A cordon does not exit the process (cleat#2285), so a value recorded
			// before the count could outlive the last run for the rest of the process's life (cleat#4665).
			w.Metrics.SetConcurrencySlotsInUse(w.ctx, int64(w.slotsInUse()))
			if inflight == 0 {
				w.logger.InfoContext(w.ctx, "drain complete", "worker_id", w.id)
				// A cordon stops here and does NOT exit the process (cleat#2285): POST /api/admin/drain means
				// "take me out of rotation", and in Kubernetes an exiting POST is a container restart that
				// resumes claiming. What ends a process is SIGTERM (gracefulShutdown), or an operator acting on
				// GET /api/admin/drain reporting complete.
				return
			}
			time.Sleep(w.pollInterval)
			continue
		}

		w.healthTracker.recordRun("dispatch")

		// cleat#3773. HERE, at the top of the tick, and not in a claim path:
		// the claim loop is only reached when there is free capacity (so a
		// worker saturated with long runs would never look), and
		// --claim-across-tenants=false never enters claimRotating at all while
		// still reading across tenants on a bypassing connection. The guard
		// returns on its first line unless the startup check recorded a bypass
		// reason, so a worker subject to the policies pays nothing.
		if w.checkRuntimeTenantIsolation() {
			return
		}

		// Memory-aware tick: read system memory, compute pressure, adjust concurrency.
		w.memoryController.Tick(w.ctx)
		state := w.memoryController.State()
		w.Metrics.RecordMemoryRSS(w.ctx, int64(state.UsedBytes))
		w.Metrics.RecordMemoryAvailable(w.ctx, int64(state.AvailableBytes))
		w.Metrics.RecordMemoryTotal(w.ctx, int64(state.TotalBytes))
		w.Metrics.RecordConcurrencyLimit(w.ctx, int64(state.DynamicConcurrency))
		w.Metrics.SetConcurrencySlotsInUse(w.ctx, int64(w.slotsInUse()))
		w.Metrics.SetMemoryPressure(w.ctx, state.Pressure)
		w.Metrics.SetScalingPressure(w.ctx, state.ScalingPressure)
		// At the memory HARD limit a held run is the cheapest thing to give back: sending it back returns the stop the host would have returned anyway.
		// Between the soft and hard limit nothing new is held (the set asks the controller) but what is held stays. A no-op when residency is off.
		if state.Pressure >= 1.0 {
			w.resident.EvictAll(engine.ResidentEvictedPressure)
			// A run waiting at the wake gate is not in the set, so EvictAll cannot reach it: it re-evaluates, sees a cap of 0 and refuses.
			w.heldSlots.signal()
		}
		for key, bytes := range w.memoryController.DefEstimates() {
			w.Metrics.RecordWorkflowMemoryEstimate(w.ctx, key.tenantID, key.defName, bytes)
		}
		w.Metrics.SetQueueDepth(w.ctx, state.QueueDepth)

		// BYTE-cache occupancy, on the same tick as the other gauges. It is
		// the observable for --wasm-cache-max-entries and --wasm-cache-max-mb,
		// which an operator otherwise tunes blind.
		//
		// NOT THE COMPILED-MODULE CACHE, though this comment said "compiled-
		// module cache" until cleat#1563 named the confusion. w.wasmCache is a
		// *wasmLRUCache holding WASM BYTES with LRU eviction; the compiled
		// wasmtime Modules live in a separate process-wide sync.Map
		// (engine/backend_wasmtime.go:70) which has no eviction, no bound and
		// no metric at all. The gauge names do not distinguish them --
		// cleat_wasm_cache_entries is described as "the WASM module cache" --
		// so an operator watching this gauge is not watching the cache that
		// grows without limit. cleat#1563 tracks that gap; this comment only
		// stops claiming to cover it.
		if w.wasmCache != nil {
			ents, cbytes := w.wasmCache.stats()
			w.Metrics.SetWasmCacheEntries(w.ctx, int64(ents))
			w.Metrics.SetWasmCacheBytes(w.ctx, cbytes)
		}

		// And the cache the comment above says these gauges do NOT cover.
		// cleat#1563 bounded it; this is what makes the bound observable, so an
		// operator tuning --wasm-module-cache-max-entries is not doing it blind.
		if c, ok := w.wasmtimeBackend.(interface{ CompiledModuleCacheEntries() int }); ok {
			w.Metrics.SetWasmCompiledModuleCacheEntries(w.ctx, int64(c.CompiledModuleCacheEntries()))
		}
		if c, ok := w.wasmtimeBackend.(interface{ CompiledModuleCacheBytes() int64 }); ok {
			w.Metrics.SetWasmCompiledModuleCacheBytes(w.ctx, c.CompiledModuleCacheBytes())
		}
		updateThroughputGauges()

		if !w.memoryController.CanClaim() {
			time.Sleep(w.pollInterval)
			continue
		}

		// Count the EXECUTING in-flight workflows (cleat#4684): a held run is in w.inflight but is not executing, so it does not take a slot, and a woken run waiting for
		// one does. reserveClaim also reserves what it returns against the wake gate until the claimed runs are in w.inflight.
		batchSize := w.reserveClaim(maxBatchSize)
		if batchSize <= 0 {
			// A cancelled context ends the wait and falls to the top of the loop, whose drain branch has always been what handles it.
			w.waitForSlot()
			continue
		}

		// If draining, stop claiming new work.
		if w.draining.Load() {
			w.heldSlots.endClaim()
			time.Sleep(w.pollInterval)
			continue
		}

		// Improvement 2: Try sticky fast-path first (low contention).
		pollStart := time.Now()
		stickyWfs, err := w.store.ClaimStickyWorkflows(w.ctx, w.id, batchSize)
		if err != nil {
			w.heldSlots.endClaim()
			if isConnectionError(err) {
				w.consecutiveDBErrors++
				backoff := time.Duration(w.consecutiveDBErrors) * time.Second
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
				w.logger.WarnContext(w.ctx, "DB unreachable during sticky claim", "worker_id", w.id, "backoff", backoff)
				select {
				case <-w.ctx.Done():
					return
				case <-w.parentWakeCh:
				case <-time.After(backoff):
				}
				continue
			}
			w.heldSlots.endClaim()
			w.logger.ErrorContext(w.ctx, "sticky claim error", "worker_id", w.id, "error", err)
			time.Sleep(time.Second)
			continue
		}

		// Improvement 1: Fill remaining capacity with general batch claim.
		remaining := batchSize - len(stickyWfs)
		var generalWfs []*engine.WorkflowInstance
		if remaining > 0 {
			var err error
			generalWfs, err = w.claimGeneral(remaining)
			w.Metrics.RecordPollWaitDuration(w.ctx, time.Since(pollStart))
			if err != nil {
				w.heldSlots.endClaim()
				if isConnectionError(err) {
					w.consecutiveDBErrors++
					backoff := time.Duration(w.consecutiveDBErrors) * time.Second
					if backoff > 30*time.Second {
						backoff = 30 * time.Second
					}
					w.logger.WarnContext(w.ctx, "DB unreachable during claim", "worker_id", w.id, "backoff", backoff)
					select {
					case <-w.ctx.Done():
						return
					case <-w.parentWakeCh:
					case <-time.After(backoff):
					}
					continue
				}
				w.logger.ErrorContext(w.ctx, "claim error", "worker_id", w.id, "error", err)
				time.Sleep(time.Second)
				continue
			}
		}

		// Combine results.
		wfs := append(stickyWfs, generalWfs...)
		// Lower the reservation to what was actually claimed (0 for an empty claim).
		w.heldSlots.setClaiming(len(wfs))

		if len(wfs) == 0 {
			// No work found — progressive backoff.
			byPass := w.idleByPass()
			// The by-pass period: flat unless --idle-pass-period-per-tenant raises it (cleat#4712).
			period := w.idlePassPeriod
			if byPass {
				period = w.effectiveIdlePassPeriod()
				if period != healthPeriod {
					// Before any sleep this branch takes in by-pass mode, so the tracker never judges a
					// period-long sleep against 6x --poll (cleat#3552; READ: healthTracker.isStale). Set again
					// when the period changes with the tenant count.
					w.healthTracker.setInterval("dispatch", dispatchHealthInterval(w.pollInterval, period, true))
					healthPeriod = period
				}
			}
			if byPass && w.tenantRotation.passIncomplete() {
				// The pass over the tenant list is not finished: the next chunk now, idleTicks unchanged
				// (cleat#3552). --idle-pass-chunk-gap, when set, is the least wait first (cleat#4712); a
				// wake cuts that one gap short and resets the ladder. It names no tenant, so the pass carries on
				// from the rotation cursor and takes its remaining gaps: a run in a later tenant is still up to
				// (chunks - 1) x gap late.
				if w.idlePassChunkGap > 0 {
					stop, woke := w.idleWait(w.idlePassChunkGap)
					if stop {
						return
					}
					if woke {
						idleTicks = 0
					}
				}
				continue
			}
			idleTicks++
			sleep := idleSleep(idleTicks, w.pollInterval, period, byPass)

			// A zero claim has two meanings and this loop cannot tell them
			// apart: ClaimWorkflows uses FOR UPDATE SKIP LOCKED (READPAST on
			// SQL Server), so a locked row is REMOVED from the result set
			// rather than blocking. "Nothing to run" and "every candidate was
			// locked" arrive here identically, and the second backs off to 6x
			// while the work sits there. IMPROVEMENT-PLAN 3.249 and 3.250.
			//
			// Asking costs a query, so it is asked ONLY once fully backed off.
			// That is the only state where the answer changes what anyone would
			// do -- a briefly-idle worker does not need to know, one that has
			// been at 6x for minutes with runnable rows does -- and at that
			// point it is one query per six poll intervals rather than one per
			// poll, on the loop's most common path.
			//
			// Deliberately NOT a behavioural change. Measured 2026-09-07,
			// claim-vs-claim contention never produces this at any ratio: SKIP
			// LOCKED skips, so with more candidates than lockers it takes the
			// next free row. It needs a long-held lock, and nothing in the
			// engine holds one today. Resetting the backoff here would add a
			// mechanism against a condition nothing currently produces; saying
			// so out loud costs a log line and catches the day that changes.
			if idleTicks == maxIdleTicks {
				if runnable, cErr := w.store.CountRunnableWorkflows(w.ctx); cErr != nil {
					w.logger.DebugContext(w.ctx, "could not count runnable workflows while backed off",
						"worker_id", w.id, "error", cErr)
				} else if runnable > 0 {
					w.logger.WarnContext(w.ctx,
						"backed off to the maximum poll interval while runnable work exists; "+
							"the claim is losing every race for these rows, which means something is "+
							"holding a lock on them across poll intervals",
						"worker_id", w.id,
						"runnable", runnable,
						"backoff", sleep,
						"poll_interval", w.pollInterval)
				}
			}
			stop, woke := w.idleWait(sleep)
			if stop {
				return
			}
			if woke {
				idleTicks = 0
			}
			continue
		}

		// Improvement 3: Found work — reset idle counter (coalesced polling).
		// When the claim returned a full batch there is likely more work;
		// add a brief pause to avoid a tight polling loop against the DB.
		idleTicks = 0
		if len(wfs) == batchSize {
			time.Sleep(10 * time.Millisecond)
		}
		w.consecutiveDBErrors = 0 // reset circuit breaker on success

		// Per definition, not per batch. A claim returns whatever is queued --
		// sticky and general work for any mix of definitions -- so a single
		// Add(len(wfs)) cannot carry a definition label, and cleat_workflows_claimed_total's
		// dashboard panel drew one undifferentiated line (cleat#1444). Grouping
		// here is what gives the panel something to group BY.
		claimedByDef := make(map[string]int64, len(wfs))
		for _, wf := range wfs {
			claimedByDef[wf.DefName]++
		}
		for defName, n := range claimedByDef {
			w.Metrics.RecordWorkflowsClaimed(w.ctx, n, defName)
		}

		// Re-check draining after claim to close the TOCTOU window between
		// the drain check above and the DB claim calls.
		if w.draining.Load() {
			for _, wf := range wfs {
				w.releaseWorkflow(wf)
			}
			w.heldSlots.endClaim()
			continue
		}

		for _, wf := range wfs {
			w.logger.InfoContext(w.ctx, "claimed workflow", "worker_id", w.id, "workflow_id", wf.ID, "def_name", wf.DefName, "def_version", wf.DefVersion)
			w.Metrics.RecordDispatchLatency(w.ctx, time.Since(wf.CreatedAt), "")

			w.claimedAfter.Store(engine.GenerationKey{WorkflowID: wf.ID, Generation: wf.Generation}, pollStart.UnixNano())
			w.inflight.Store(wf.ID, wf)
			w.wg.Add(1)
			go w.executeWorkflow(wf)
		}
		// The claimed runs are in w.inflight now, so they are counted there and no longer by the reservation.
		w.heldSlots.endClaim()
	}
}

// newSlotFreedChannel is the channel a Worker carries as slotFreedCh: ONE token. Unbuffered, a slot freed between the loop's count and its wait
// would be lost (the send is non-blocking), and a larger buffer would queue wakes into passes the first one already made.
func newSlotFreedChannel() chan struct{} { return make(chan struct{}, 1) }

// waitForSlot is what the dispatch loop does when it has no free slot: wait for
// one to be freed, for the worker to stop, or for one --poll to pass, whichever
// is first. It returns nothing: a worker whose context is done ends the wait
// and the loop's next pass, not the caller, handles that.
//
// It was time.Sleep(w.pollInterval), which nothing can interrupt, so at its
// concurrency limit a worker did not look for work again until the tick even
// when the slot was freed (or the NOTIFY for a signal that would resume a run
// arrived) a moment after the sleep began. The timer is kept as the ceiling, so
// a missed signal costs what it always did. A NOTIFY is deliberately NOT a wake
// here: with no free slot it would find nothing to claim, and it would turn a
// busy channel into a spin.
func (w *Worker) waitForSlot() {
	t := time.NewTimer(w.pollInterval)
	defer t.Stop()
	select {
	case <-w.ctx.Done():
	case <-w.slotFreedCh:
	case <-t.C:
	}
}

// execRegistration is what execCancel maps a workflow id to: the cancel func
// for the execution registered under that id, tagged with the generation it
// belongs to.
//
// The tag exists because the maps the heartbeat fence reads are keyed by
// wf.ID alone while the fence asks a (id, generation) question. A suspend
// makes a worker re-claim its OWN run milliseconds after releasing it, and
// claiming Stores by wf.ID, so a successor's registration silently replaces
// the judged one in place; the fence then cancels the execution that just
// claimed, which dies in its pre-replay reads and is reported as a failed run
// rather than handed over (cleat#2942). The generation lets the fence see that
// the entry it loaded is not the one it judged, and lets a run's teardown
// CompareAndDelete its own entry rather than a successor's.
//
// A pointer rather than the struct by value because sync.Map.CompareAndDelete
// requires a comparable value, and the struct holds a context.CancelFunc (a
// func type, which is not comparable).
type execRegistration struct {
	generation int64
	cancel     context.CancelFunc
}

// deregisterExecution drops this execution's own entries from the maps the
// fence reads.
//
// Every one is a CompareAndDelete by ENTRY, never a Delete by id: a same-worker
// re-claim Stores a successor's registration under the same wf.ID, so an
// id-only Delete here would tear down a run that is still executing. This is
// the deferred half of the same root cause as the fence cancelling the wrong
// generation (cleat#2942).
func (w *Worker) deregisterExecution(wf *engine.WorkflowInstance, reg *execRegistration) {
	w.inflight.CompareAndDelete(wf.ID, wf)
	// Tell a dispatch loop that is waiting for capacity that there is some now.
	// After the delete, so the loop's recount sees the slot; one buffered token,
	// so a signal sent while the loop is between its count and its wait is kept
	// rather than lost.
	select {
	case w.slotFreedCh <- struct{}{}:
	default:
	}
	// A finished or suspended run frees a slot for a woken run waiting at the gate too (cleat#4684).
	w.heldSlots.signal()
	w.claimedAfter.Delete(engine.GenerationKey{WorkflowID: wf.ID, Generation: wf.Generation})
	w.fencedRuns.CompareAndDelete(wf.ID, wf.Generation)
	w.execCancel.CompareAndDelete(wf.ID, reg)
}

func (w *Worker) executeWorkflow(wf *engine.WorkflowInstance) {
	defer w.wg.Done()
	// execEngines stays id-keyed on purpose: unlike the three maps below it
	// carries no fence decision, and this execution uses its own local `eng`
	// for the rest of the function -- a successor losing this lookup entry
	// costs a debug handle, not a wrong cancellation (cleat#2942).
	defer w.execEngines.Delete(wf.ID)

	// cleat#2008: this execution's OWN context, cancelled independently of
	// every other execution and of w.ctx, the moment its fenced heartbeat
	// reports the fence lost. Kept for whatever engine-side code between host
	// calls DOES take this ctx directly (checksum verification and similar --
	// see executeWithBackend). It does NOT stop the guest from making another
	// durable call; fencedRuns above does that, via WithCanStartNewWork below,
	// because wasmtime's host-call dispatch never sees this context at all
	// (see fencedRuns' doc comment for the measurement). Registered before
	// anything else so there is no window where a freshly-claimed run is in
	// w.inflight (and so eligible to be heartbeat) but has no cancel func for
	// the heartbeat loop to call.
	execCtx, execCancel := context.WithCancel(w.ctx)
	// The entry carries its generation and is a pointer so that both the fence
	// and deregistration identify THIS registration rather than whatever a
	// successor has since Stored under the same id (cleat#2942).
	reg := &execRegistration{generation: wf.Generation, cancel: execCancel}
	w.execCancel.Store(wf.ID, reg)
	defer w.deregisterExecution(wf, reg)
	defer execCancel()

	defer func() {
		if r := recover(); r != nil {
			w.logger.ErrorContext(context.Background(), "PANIC in workflow", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", r)
			w.releaseOrFail(wf, fmt.Sprintf("panic: %v", r))
		}
	}()
	// cleat#3001: teach the /metrics filter this tenant's internal definition
	// names before any name-carrying series for this run is recorded.
	w.noteInternalDefs(context.Background(), wf)
	w.Metrics.RecordWorkflowStarted(context.Background(), wf.DefName)
	w.Metrics.AddWorkflowActive(context.Background(), 1, wf.DefName)
	defer w.Metrics.AddWorkflowActive(context.Background(), -1, wf.DefName)
	workflowStartTime := time.Now()

	// Measure memory usage before and after to estimate per-workflow footprint.
	beforeMem := w.memoryController.monitor.SampleUsage()
	defer func() {
		afterMem := w.memoryController.monitor.SampleUsage()
		if afterMem > beforeMem {
			delta := afterMem - beforeMem
			if delta > 0 {
				// Persist through the workflow's OWN tenant store, not the
				// controller's. The controller holds the worker's single
				// store; this worker runs workflows for any tenant it can
				// claim. Resolved here rather than captured from execStore
				// below because this defer is registered before that
				// assignment and must also record for a workflow whose
				// execution failed. The repeat lookup is a map read plus a
				// struct; the pool it leases is already open, because the
				// execution's own lease has not dropped yet. See cleat#1040.
				memStore, memRelease, memStoreErr := w.storeForTenant(wf.TenantID)
				defer memRelease()
				if memStoreErr != nil {
					// Recording a sample is not worth failing anything over,
					// and the execution path above has already reported this
					// tenant's store as unavailable with more context.
					memStore = nil
				}
				w.memoryController.RecordWorkflowMemory(context.Background(), memStore, wf.TenantID, wf.DefName, delta)
			}
		}
	}()

	// ---- Tenant-scoped store ----
	//
	// EVERY store call below this line goes through execStore, not w.store.
	// Not "the writes" and not a list of them -- every call, reads included.
	// This comment used to enumerate: "event history, state, child workflows,
	// schedules". The enumeration was the defect. loadWASM is a READ, so it
	// was not on the list, it was not routed, and because LoadWASM's statement
	// carries no tenant predicate of its own it came back empty for every
	// tenant but the worker's -- failing those runs terminally while their
	// history was being written correctly one line away (cleat#1931).
	//
	// Routing on wf.TenantID is what lets a worker run a tenant other than the
	// one its dispatch loop is scoped to -- and because the store comes from
	// OpenStore(wf.TenantID), it is correct by construction rather than by a
	// check downstream. Anything cached in front of such a call has to carry
	// the tenant in its key for the same reason; a cache is consulted before
	// the store and will answer ahead of it.
	execStore, execRelease, storeErr := w.storeForTenant(wf.TenantID)
	// THE LEASE SPANS THE WHOLE EXECUTION, and this is the call site the lease
	// exists for. Every other holder of a tenant store is bounded -- a claim
	// tick, a schedule fire, an HTTP request -- but a workflow can sit inside
	// one activity for an hour without touching the database, so "nothing has
	// opened a store for this tenant recently" says nothing about whether one
	// is in use. Releasing here and re-resolving per statement would reopen
	// that window; holding it for the run closes it.
	defer execRelease()
	if storeErr != nil {
		errMsg := fmt.Sprintf("workflow %s: no store for tenant %s: %v", wf.ID, wf.TenantID, storeErr)
		w.logger.ErrorContext(context.Background(), "tenant store unavailable",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", storeErr)
		w.recordTerminalFailure(wf, workflowStartTime, errMsg, engine.ErrUnknown.String(), "tenant_store")
		return
	}

	// ---- Tenant scope check ----
	//
	// This worker holds ONE store, opened as storeTenantID, and every write
	// below goes through it: the trace ID, the event history, state, child
	// workflows, schedules. The engine is separately told
	// WithTenantID(wf.TenantID), so there are two notions of tenant here and
	// nothing else compares them.
	//
	// Today they cannot disagree, because the claim only ever returns rows for
	// the store's own tenant -- which means this check never fires, and that is
	// the point of adding it now rather than later. The same restriction that
	// makes a non-default tenant's workflows never run (see
	// engine.TestScheduleLoop_OnlySeesItsOwnTenantsSchedules) is also the only
	// thing preventing a much worse failure: widen the claim without this, and
	// another tenant's history, state and schedules get written under
	// storeTenantID's ID, with RLS satisfied at every step because the store
	// genuinely is that tenant. Silent cross-tenant corruption, invisible to
	// every isolation test we have.
	//
	// Failing the run is the right answer rather than releasing it: no
	// correctly-scoped worker exists to pick it up, so releasing would spin.
	//
	// Only when there is no factory to route with. With one, execStore IS
	// wf.TenantID's store and there is nothing to refuse. Without one the old
	// hazard is unchanged: every write would go through w.store, under
	// storeTenantID's ID, with RLS satisfied because the store genuinely is
	// that tenant.
	if w.storeFactory == nil && wf.TenantID != "" && w.storeTenantID != "" && wf.TenantID != w.storeTenantID {
		errMsg := fmt.Sprintf("workflow %s belongs to tenant %s but this worker executes tenant %s "+
			"and has no store factory to route with; refusing rather than writing its history "+
			"under the wrong tenant", wf.ID, wf.TenantID, w.storeTenantID)
		w.logger.ErrorContext(context.Background(), "tenant scope violation",
			"worker_id", w.id, "workflow_id", wf.ID,
			"workflow_tenant_id", wf.TenantID, "worker_tenant_id", w.storeTenantID)
		w.recordTerminalFailure(wf, workflowStartTime, errMsg, engine.ErrPermanent.String(), "tenant_scope")
		return
	}

	// The exact definition's request can change on a same-byte redeploy.
	// Resolve it once per fresh dispatch, independently of the WASM caches.
	maxMemoryMB := 0
	if reader, ok := execStore.(engine.WorkflowMemoryLimitReader); ok {
		requested, err := reader.LoadWorkflowMaxMemoryMB(execCtx, wf.DefName, wf.DefVersion)
		if err != nil {
			if w.releaseIfStopped(wf, "memory limit read", err) {
				return
			}
			w.releaseForLimitsUnavailable(wf, err)
			return
		}
		maxMemoryMB = requested
	}

	// ---- Assign trace ID ----
	traceID := wf.TraceID
	if traceID == "" {
		traceID = generateTraceID()
	}
	if err := execStore.TraceWorkflow(context.Background(), wf.ID, traceID); err != nil {
		w.logger.WarnContext(context.Background(), "failed to set trace_id", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}

	// ---- Load WASM ----
	//
	// THIS MEASURES A LOAD AND USED TO FEED THE COMPILE METRIC. loadWASM checks
	// the in-memory cache, then the disk cache, then the database, and returns
	// []byte -- it compiles nothing. So cleat_wasm_compile_duration_seconds
	// ("WASM compile duration by def_name") has been carrying storage latency,
	// and cleat_wasm_load_latency_seconds ("Time to load a WASM module from
	// storage"), which is exactly this quantity, was never fed at all
	// (cleat#1317).
	//
	// An operator alerting on compile duration was therefore watching the
	// database and the disk cache. Not a missing metric -- a confident wrong
	// one, which is the worse of the two because it invites action.
	//
	// Real compilation is Runtime.CompileModule (engine/runtime.go:209), which
	// lives in a package with no Metrics handle. Feeding the compile metric
	// from here as well would publish one measurement under two names, which is
	// the defect cleat#1317 already found in SetMemoryPressureRatio.
	wasmStart := time.Now()
	wasmBytes, err := w.loadWASM(execStore, w.cacheTenantFor(wf.TenantID), wf.DefName, wf.DefVersion)
	w.Metrics.RecordWasmLoadLatency(context.Background(), time.Since(wasmStart), wf.DefName)
	if err != nil {
		w.logger.ErrorContext(context.Background(), "failed to load WASM", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		var ce *engine.CleatError
		errorCode := engine.ErrUnknown.String()
		errorOp := ""
		if errors.As(err, &ce) {
			errorCode = ce.Code.String()
			errorOp = ce.Op
		}
		errMsg := err.Error()
		w.recordTerminalFailure(wf, workflowStartTime, errMsg, errorCode, errorOp)
		return
	}

	// ---- Memory cap check ----
	if w.wasmMemoryMaxMB != nil && *w.wasmMemoryMaxMB > 0 {
		requiredPages := wasm.ReadMemoryInitialPages(wasmBytes)
		allowedPages := uint32(*w.wasmMemoryMaxMB * 1024 * 1024 / 65536)
		if allowedPages > 65536 {
			allowedPages = 65536
		}
		if requiredPages > allowedPages {
			requiredMB := float64(requiredPages) * 65536 / 1024 / 1024
			errMsg := fmt.Sprintf("module requires %d pages (%.0f MB) but max is %d pages (%d MB); increase --wasm-memory-max-mb or reduce module memory usage",
				requiredPages, requiredMB, allowedPages, *w.wasmMemoryMaxMB)
			w.logger.ErrorContext(context.Background(), "execution error", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", errMsg)
			w.recordTerminalFailure(wf, workflowStartTime, errMsg, engine.ErrUnknown.String(), "")
			return
		}
	}

	// ---- Cumulative WASM allocation check ----
	if w.wasmCumulativeAllocationMaxBytes > 0 {
		requiredPages := wasm.ReadMemoryInitialPages(wasmBytes)
		byteEstimate := int64(requiredPages) * 65536
		if !tryClaimCumulativeAllocation(&w.cumulativeAlloc, byteEstimate, w.wasmCumulativeAllocationMaxBytes) {
			cur := w.cumulativeAlloc.Load()
			errMsg := fmt.Sprintf("cumulative WASM allocation limit reached: current %d bytes (%.0f MB) + required %d bytes (%.0f MB) exceeds max %d bytes (%.0f MB)",
				cur, float64(cur)/1024/1024, byteEstimate, float64(byteEstimate)/1024/1024, w.wasmCumulativeAllocationMaxBytes, float64(w.wasmCumulativeAllocationMaxBytes)/1024/1024)
			w.logger.ErrorContext(context.Background(), "execution error", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", errMsg)
			w.recordTerminalFailure(wf, workflowStartTime, errMsg, engine.ErrUnknown.String(), "")
			return
		}
		defer w.cumulativeAlloc.Add(-byteEstimate)
	}

	// ---- Load event history ----
	history, histElapsed, err := loadEventHistoryTimed(w.ctx, execStore, wf.ID, engine.DebugTiming)
	if err != nil {
		if isConnectionError(err) {
			w.logger.WarnContext(context.Background(), "DB down loading history", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
			w.releaseWorkflow(wf)
			return
		}
		// WORKER-LOCAL, not run-intrinsic: this worker's key ring cannot open
		// the history, and one that holds the right key can. Failing the run
		// here destroyed it (checksums on) and, with the store swallowing the
		// error, completing it on "[DECRYPTION_FAILED]" corrupted it
		// (--disable-checksum-verification). See releaseForAnotherWorker for
		// the backoff and why an unserved run is a quiescent state rather
		// than a livelock. cleat#2311.
		if errors.Is(err, engine.ErrPayloadDecryption) {
			w.releaseForAnotherWorker(wf, fmt.Sprintf("history load: %v", err), "history_decrypt")
			return
		}
		// A stopped worker or a fenced-out run must not have this read's
		// failure written down as the run's own (cleat#2942). This read takes
		// w.ctx, so the shutdown half is the reachable one here; the predicate
		// covers both so a later context change cannot silently reintroduce it.
		if w.releaseIfStopped(wf, "history load", err) {
			return
		}
		w.recordTerminalFailure(wf, workflowStartTime, fmt.Sprintf("workflow %s: history load: %v", wf.ID, err), engine.ErrUnknown.String(), "")
		return
	}

	if engine.DebugTiming {
		logHistoryLoaded(w.logger, w.id, wf, len(history), histElapsed)
	}

	// ---- Determine entry point ----
	entryPoint, entryPointErr := determineEntryPoint(wf.Input, wasmBytes)
	if entryPointErr != nil {
		w.recordTerminalFailure(wf, workflowStartTime, entryPointErr.Error(), engine.ErrPermanent.String(), "")
		return
	}

	// ---- Load compaction state if present ----
	compactionState, ok := w.loadCompactionStateOrRelease(execStore, wf)
	if !ok {
		return
	}

	// wasmtime is the only WASM backend cleat has (w.wasmtimeBackend is
	// guaranteed non-nil -- main.go exits fatally if NewWasmtimeBackend
	// fails), and it is registered for every language in
	// engine.WasmtimeLanguages, so the engine needs no Runtime for any
	// supported guest.
	//
	// A module declaring an unsupported language in its own cleat.metadata used
	// to reach Replay's legacy path and dereference that nil Runtime, panicking
	// the workflow. Engine.resolveBackend now rejects it with an error naming
	// the language.

	// Extract child version pins from WASM metadata (compile-time resolution).
	var childVersions map[string]int
	var wfMeta *wasm.Metadata
	if m, err := wasm.ReadMetadata(wasmBytes); err == nil {
		childVersions = m.ChildVersions
		wfMeta = m
	}

	// ---- Pre-flight correctness checks ----

	// (a) Verify the WASM binary version matches the workflow
	// definition version stored in workflow_defs.  A mismatch means
	// the wrong binary was deployed or the DB row is stale.
	// wfMeta comes from the binary THIS worker loaded, so a mismatch says this
	// worker's binary disagrees with the def row -- not that the run is bad.
	// During a rolling deploy that is the expected transient state, and a
	// freshly-deployed sibling resolves it. cleat#1710.
	if wfMeta != nil && wfMeta.WorkflowVersion != wf.DefVersion {
		err := fmt.Errorf(
			"version mismatch: workflow instance %s expects def_version %d but the WASM binary THIS worker loaded reports version %d (def=%s). This worker's binary and the workflow_defs row are out of sync; another worker may have the right one.",
			wf.ID, wf.DefVersion, wfMeta.WorkflowVersion, wf.DefName)
		w.releaseForAnotherWorker(wf, err.Error(), "version_check")
		return
	}

	// (b) Verify plugin dependencies in the WASM binary match the
	// plugins loaded in this worker.  A missing or mismatched plugin
	// version will cause runtime failures in host function calls.
	if wfMeta != nil && len(wfMeta.PluginDeps) > 0 {
		// Build a map of loaded plugin versions.
		workerPlugins := make(map[string]string)
		for _, lp := range w.plugList {
			info := lp.Plugin.Info()
			workerPlugins[info.Name] = info.Version
		}
		// workerPlugins is what THIS process linked in. A pool mid-rollout is
		// heterogeneous by definition, so an unsatisfied dep means this worker
		// is the wrong one, not that the run is unrunnable. cleat#1710.
		if problems := pluginDepProblems(workerPlugins, wfMeta.PluginDeps); len(problems) > 0 {
			if pluginCheckExhausted(wf.PluginCheckReleases) {
				// cleat#4857: one of the two bounded exceptions to cleat#1710 (the other is capability_check, cleat#4946). See plugin_check_bound.go.
				w.failRunForPluginCheckExhausted(wf, workflowStartTime, *wf.PluginCheckReleases, problems)
				return
			}
			w.releaseForAnotherWorker(wf, strings.Join(problems, "; "), "plugin_check")
			return
		}
	}
	// THE RESET (cleat#4857): this claim passed the plugin check, or the run declares no dependencies (a redeploy that dropped them). It
	// sits outside the block above on purpose, and is skipped only when the claim read a 0, so a healthy run costs no write. "Consecutive"
	// is judged here: a release for any other reason neither adds to the count nor resets it.
	if n := wf.PluginCheckReleases; n == nil || *n != 0 {
		w.clearPluginCheckReleases(wf, execStore)
	}

	// (c) The claim-time capability backstop (cleat#4946 slice 3c; design §9.9 item 3). Placed AFTER the plugin-counter reset so that
	// reset stays unconditional with respect to this check: a claim that served the run resets both counters, whichever check decides.
	if w.preflightCapabilityCheck(wf, workflowStartTime, wasmBytes, execStore) {
		return
	}

	// Extract child binding policy from WASM metadata for the engine.
	var childBindingPolicy string
	if wfMeta != nil {
		childBindingPolicy = wfMeta.ChildBindingPolicy
	}

	// egressAllow is what makes http.fetch usable at all: without it the guard
	// has no allowlist and refuses every destination. cleat#1565.
	caller := &dbServiceCaller{
		fetchDial:          w.fetchDial,
		store:              execStore,
		workerID:           w.id,
		benchSvcURL:        *benchSvcURL,
		serviceEndpoints:   w.serviceEndpoints,
		ambiguityLookup:    w.ambiguityLookup,
		idempotencyKeyOps:  w.idempotencyKeyOps,
		egressAllow:        w.egressAllow,
		serviceGrants:      w.serviceGrants,
		operatorEgress:     w.operatorEgress,
		privateHosts:       w.privateHosts,
		egress:             w.egress,
		traceID:            traceID,
		tenantID:           wf.TenantID,
		runID:              wf.ID,
		workflowName:       wf.DefName,
		secrets:            w.secrets,
		serviceCallTimeout: durableCallClientTimeout(w.heartbeatInterval),
		metrics:            w.Metrics,
	}
	engineOpts := []engine.EngineOption{
		engine.WithSignalStore(execStore.(engine.SignalStore)),
		// The promise store, which the worker never wired.
		//
		// Everything else existed: the workflow_promises table, its
		// migrations, and PostgresStore's full PromiseStore implementation.
		// Only this line was missing, and every promise path checks
		// `s.engine.promiseStore != nil` and quietly does nothing when it is.
		// So CreatePromise recorded its event, skipped the insert and returned
		// SUCCESS; AwaitPromise then found no row, fell past both the resolved
		// and rejected branches, and suspended forever. Zero rows had ever been
		// written to workflow_promises.
		//
		// IMPROVEMENT-PLAN 3.218 already fixed this hang for the case where the
		// store returns an error -- "the failure was not unreportable, it was
		// unreported". The nil-store path produces the identical hang and was
		// left reporting success, which is the half of that fix that could not
		// be seen: WithPromiseStore was called from cleat/wasmtest and from a
		// unit test, and from nothing that ships, so every test had a promise
		// store and the worker never did.
		engine.WithPromiseStore(execStore.(engine.PromiseStore)),
		// The update store. Without this DurablePollUpdate finds nothing and a
		// workflow never sees an update -- which is what every environment did
		// until updates were implemented end to end.
		//
		// Type-asserted rather than guarded, deliberately, and for the reason
		// the promise store above records: a nil store here is indistinguishable
		// from "no updates pending", so a missing wire-up would be silent. Every
		// WorkflowStore satisfies UpdateStore -- all four of its methods are on
		// WorkflowStore already -- so this cannot fail at runtime without the
		// store itself having changed shape, and then it should be loud.
		engine.WithUpdateStore(execStore.(engine.UpdateStore)),
		engine.WithWorkflowState(&dbWorkflowState{version: wf.DefVersion, minVersion: wf.MinVersion, priority: wf.Priority, childVersions: childVersions}),
		engine.WithWorkflowID(wf.ID),
		// Anchors the session clock when the workflow has no history yet.
		// Without it a workflow whose first durable operation is a sleep has
		// nothing to measure its deadline from, so the deadline is re-seeded
		// from the wall clock every segment and never arrives -- it wakes,
		// re-executes, and re-suspends forever. IMPROVEMENT-PLAN 3.67.
		engine.WithWorkflowStartTime(wf.CreatedAt.UnixMilli()),
		// B4: the same claim identity (w.id, wf.Generation) every terminal
		// write below (ContinueAsNew, FinalizeWorkflowSegment) already
		// fences on. Without these two, Engine.fencingEnabled() is false and
		// the per-step flush / write-ahead-intent paths stay unfenced, which
		// was the whole finding -- so this is not optional wiring.
		engine.WithWorkerID(w.id),
		engine.WithGeneration(wf.Generation),
		// cleat#2008: refuse fresh durable calls once this worker can no
		// longer vouch for them -- decision 1, this run's own fenced
		// heartbeat already reporting it lost (runIsFenced), or decision 2,
		// this worker's heartbeats failing longer than the reclaim window
		// worker-wide (heartbeatPresumedLost). See fencedRuns' doc comment
		// for why decision 1 has to be checked here rather than left to
		// execCtx cancellation.
		engine.WithCanStartNewWork(func() bool {
			return !w.heartbeatPresumedLostFor(wf.TenantID) && !w.runIsFenced(wf.ID, wf.Generation)
		}),
		// cleat#2020: w.ctx is cancelled on SIGINT/SIGTERM (main.go's signal
		// handler) and on the watchdog's poison-pill exit (w.cancel() in
		// watchdogLoop) -- a real, already-firing shutdown signal that never
		// reached durablecalls.go before, because every wasmtime host call's
		// own ctx is context.Background()-derived rather than descended from
		// this one. WithCanStartNewWork above gates the START of a fresh
		// call; this lets a call already WAITING (a backoff, a scheduled
		// send's delay) abort instead of riding out its own timeout.
		engine.WithShutdownSignal(w.ctx.Done()),
		engine.WithHardStopSignal(w.hardStopCtx),
		engine.WithTraceID(traceID),
		engine.WithTenantID(wf.TenantID),
		engine.WithBackends(wasmtimeLanguages, w.wasmtimeBackend),
		engine.WithWorkflowStore(execStore),
		engine.WithChildWorkflowStore(execStore),
		engine.WithPluginRegistry(w.pluginRegistry),
		engine.WithPluginStreamRegistry(w.pluginStreamRegistry),
		engine.WithStreamHub(w.streamHub),
		engine.WithMaxRetryAttempts(w.maxRetries),
		engine.WithSchema(w.schemaName),
		engine.WithEncryption(w.encryption, w.encryptSensitivePayloads),
		engine.WithMaxQuotaEvents(w.maxQuotaEvents),
		engine.WithMaxQuotaChildren(w.maxQuotaChildren),
		engine.WithMaxQuotaConcurrencyKeys(w.maxQuotaConcurrencyKeys),
		engine.WithMaxQuotaSchedules(w.maxQuotaSchedules),
		engine.WithDefaultWorkflowTimeout(w.maxWorkflowDuration),
		engine.WithWASMInstanceTimeout(w.wasmInstanceTimeout),
		engine.WithWasmWallClockCeiling(w.wasmWallClockCeiling),
		engine.WithHostRetryBudget(w.hostRetryBudget),
		engine.WithChildBindingPolicy(childBindingPolicy),
		engine.WithChildBindingOverride(w.childBindingOverride),
	}
	// If the store supports concurrency keys (PostgresStore, ShardedStore),
	// enable virtual object scope enforcement.
	if cks, ok := execStore.(engine.ConcurrencyKeyStore); ok {
		engineOpts = append(engineOpts, engine.WithConcurrencyKeyStore(cks))
	}
	// Enable event history checksum verification on replay by default.
	// Can be disabled with --disable-checksum-verification.
	if w.disableChecksumVerification != nil && !*w.disableChecksumVerification {
		engineOpts = append(engineOpts, engine.WithWorkflowEventVerifier(execStore.VerifyWorkflowEvents, false))
	}
	// Enable signal authorization if --require-signal-auth is set.
	if w.requireSignalAuth != nil && *w.requireSignalAuth {
		engineOpts = append(engineOpts,
			engine.WithRequireSignalAuth(true),
			engine.WithSignalAuthCheck(signalAuthCheckFor(execStore)),
		)
	}
	// Enable event history checksum verification on replay by default.
	// Can be disabled with --disable-checksum-verification.
	if w.disableChecksumVerification != nil && !*w.disableChecksumVerification {
		engineOpts = append(engineOpts, engine.WithWorkflowEventVerifier(execStore.VerifyWorkflowEvents, true))
	}
	// Always provide DB so per-step flush and adaptive flusher work.
	engineOpts = append(engineOpts, engine.WithDB(w.db))
	// Scope the ENGINE's statements to this tenant. cleat#1278.
	//
	// The comment here used to read "use tenant-scoped database connection for
	// plugin host functions", and that is worth correcting loudly rather than
	// quietly: two sessions independently built an architecture argument on it
	// and both were wrong for hours. It described a wire that existed and was
	// dead.
	//
	// WHAT THIS ACTUALLY SCOPES. WithDB sets engine.db. That is the handle the
	// per-step flush, the adaptive flusher and the engine's own statements use,
	// covering the core tenant-scoped tables. Under --tenant-isolation=role it
	// becomes a pool authenticated AS the tenant's login role, so those
	// statements are isolated by the connection itself.
	//
	// WHAT IT DOES NOT SCOPE: plugin statements. A plugin holds the handle in
	// plugin.Environment.DB, built ONCE at worker startup from the owner or
	// the dedicated plugin pool -- cmd/cleat-worker/main.go's getPluginDB --
	// and nothing here reaches it. Every statement in a plugin's HTTP handlers
	// and background loops runs on that owner-privileged handle regardless of
	// this block.
	//
	// THE DEAD WIRE, which was real until cleat#4879 S1 (#4989) and is gone.
	// "It cannot reach plugins" was the tempting summary and was not true
	// either: execSession.pluginCallContext copied engine.db into
	// plugin.CallContext.DB, so a plugin invoked over a HOST CALL was handed
	// this tenant pool. No plugin read that field, so the path was built and
	// unused rather than absent, which made the original comment aspirational
	// rather than simply false. #4989 removed the field and the copy.
	// pluginCallContext (engine/plugin_call_context.go) now sets TenantID,
	// WorkflowID, RunID, Step and TraceID and carries no database handle, so
	// nothing a plugin is handed here can change which pool its statements
	// run on.
	//
	// WHAT ISOLATES PLUGIN TABLES INSTEAD is row-level security plus
	// cleat.tenant_id set per transaction by engine/plugindb_tenant.go's
	// beginTenantTx, from the tenant in the context -- supplied by the HTTP
	// middleware or, for host calls, by pluginCallContext. That mechanism is
	// independent of this flag and works with --tenant-isolation=rls, which is
	// the default.
	if w.tenantPools != nil && wf.TenantID != "" {
		tenantDB, err := w.tenantPools.For(w.ctx, wf.TenantID)
		if err != nil {
			// Same rule as the history load above: a stopped execution did not
			// fail, so its read failures are not this run's outcome
			// (cleat#2942).
			if w.releaseIfStopped(wf, "tenant pool", err) {
				return
			}
			w.logger.ErrorContext(context.Background(), "cannot get tenant pool", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
			w.recordTerminalFailure(wf, workflowStartTime, fmt.Sprintf("tenant pool: %v", err), engine.ErrUnknown.String(), "")
			return
		}
		engineOpts = append(engineOpts, engine.WithDB(tenantDB))
	}
	if compactionState != nil {
		engineOpts = append(engineOpts, engine.WithCompactionState(compactionState))
		// A state compacted before cleat#3837 has no PrevChecksum, so the chain
		// can only be restarted from the first retained row's own stored
		// checksum. Newer states carry the anchor and need no read.
		if compactionState.PrevChecksum == "" && len(history) > 0 {
			if r, ok := execStore.(engine.EventChecksumReader); ok {
				sum, err := r.StoredEventChecksum(w.ctx, wf.ID, history[0].Step)
				if err != nil {
					if w.releaseIfStopped(wf, "compaction tail checksum", err) {
						return
					}
					w.logger.ErrorContext(context.Background(), "failed to read the first retained event's checksum; returning the run to the queue",
						"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
					w.returnToQueueAfterBackoff(wf)
					return
				}
				engineOpts = append(engineOpts, engine.WithCompactionTailChecksum(sum))
			}
		}
		w.logger.InfoContext(context.Background(), "loaded compaction state", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "compacted_step", compactionState.CompactedStep)
	}
	// When replaying, validate version compatibility between the old
	// workflow definition (from the instance) and the new definition
	// (from the WASM binary) so incompatible transitions fail fast.
	if len(history) > 0 {
		oldDef, err := execStore.GetWorkflowDef(w.ctx, wf.DefName, wf.DefVersion)
		if err == nil && oldDef != nil && wfMeta != nil {
			newDef := &engine.WorkflowDef{
				Name:       wfMeta.WorkflowName,
				Version:    wfMeta.WorkflowVersion,
				ABIVersion: wfMeta.ABIVersion,
				MinVersion: wfMeta.MinCompatibleVersion,
				PluginDeps: wfMeta.PluginDeps,
			}
			engineOpts = append(engineOpts, engine.WithVersionValidation(func() error {
				return engine.ValidateVersionCompatibility(oldDef, newDef)
			}))
		}
	}
	// Load the persisted event count. UNCONDITIONALLY, which it was not:
	// this was gated on `w.maxQuotaEvents > 0` because the only consumer was
	// the event cap, and a cap of 0 meant nobody needed the number.
	//
	// The replay tail check (engine/replayer.go, cleat#1507) is a second
	// consumer with a different reachability requirement. Left behind the
	// gate it would be green in every test that configures a quota and absent
	// from every deployment that does not -- a detector that reports only
	// where nobody is looking. Seeding it when no cap is set costs one query
	// per claim and changes no cap behaviour: durablecalls.go's check is
	// guarded by `maxEventsPerWorkflow > 0`, which WithMaxQuotaEvents is the
	// only thing that sets.
	//
	// An error is deliberately swallowed: the count stays 0, and
	// reportShortReplayHistory declines to speak on 0 precisely because it
	// cannot tell "no events" from "I did not manage to ask".
	if count, err := execStore.GetEventCount(w.ctx, wf.ID); err == nil {
		engineOpts = append(engineOpts, engine.WithInitialEventCount(count))
	}
	if noPerStepFlush != nil && *noPerStepFlush {
		engineOpts = append(engineOpts, engine.WithNoPerStepFlush(true))
	}
	// IMPROVEMENT-PLAN 1.4 phase D. Without this the engine-side mechanism is
	// reachable only by an embedder, and the worker -- the artifact a
	// deployment actually runs -- could not turn it on. That is the shape 1.4
	// is about: durability code that is tested, believed and unreachable.
	if ops := parseWriteAheadIntentOps(writeAheadIntentOps); len(ops) > 0 {
		engineOpts = append(engineOpts, engine.WithWriteAheadIntentOps(ops...))
	}
	// cleat#1984: the shipped worker can settle most ambiguities itself,
	// through a declared lookup, instead of leaving every one for an
	// operator. Wired here, beside WithWriteAheadIntentOps, because the two
	// are the same shape of "engine mechanism the worker turns on by flag"
	// and the lookup is meaningless without write-ahead intent already
	// recording the pending row it resolves. Conditional on len > 0 so a
	// deployment that configures nothing registers no resolver at all and
	// pays no extra lookup call on an ambiguity -- same cost as before this
	// existed.
	if len(w.ambiguityLookup) > 0 {
		engineOpts = append(engineOpts, engine.WithAmbiguityResolver(caller))
	}
	// Same conditional-registration shape, for cleat#2897's same-key replay.
	// The two are mutually exclusive per operation (validateIdempotencyKeyOps
	// at boot), so this and the resolver above never compete over one
	// operation -- but both options can be set on one Engine at once, for two
	// DIFFERENT operations each handled by its own mechanism.
	if len(w.idempotencyKeyOps) > 0 {
		engineOpts = append(engineOpts,
			engine.WithIdempotencyKeyReplayer(caller),
			engine.WithIdempotencyKeyOps(w.idempotencyKeyOps),
			engine.WithIdempotencyKeyRetention(w.idempotencyKeyRetention),
		)
	}
	// Set unconditionally, and note it is NOT enough on its own: this governs
	// the direct flush path only. The batch path takes the same value from the
	// flusher registry, which is built in main.go from the same flag, because
	// one flusher serves every workflow of a tenant and cannot read a
	// per-execution engine. Both or neither -- a value set here alone would
	// leave the high-rate path on the default and look configured.
	engineOpts = append(engineOpts, engine.WithFlushRetryWindow(w.flushRetryWindow))
	if w.flusherRegistry != nil {
		engineOpts = append(engineOpts, engine.WithFlusherRegistry(w.flusherRegistry))
	} else {
		w.logger.InfoContext(context.Background(), "flusher registry not set on worker — using direct flush", "workflow_id", wf.ID)
	}
	// Throttle cancellation polls to at most once per 100ms wall-clock
	// to avoid a full DB transaction on every durable step.
	engineOpts = append(engineOpts, engine.WithCancellationCheckInterval(100*time.Millisecond))

	// A claim that carries a pending terminal outcome is not ordinary work:
	// it is the second phase of a terminal transition whose first phase
	// already decided how this workflow ends (IMPROVEMENT-PLAN 3.75 step 2).
	// The segment replays the history to rebuild a live instance, refuses the
	// body any NEW work, and runs the outstanding defers in it.
	//
	// One option on a per-execution engine, which is all this needs: the
	// worker builds an engine per workflow a few lines above, not one shared
	// engine reused across dispatches. WS2-STATUS.md (retired 2026-09-04;
	// see git history) recorded the opposite as a
	// constraint to decide before implementing ("the worker needs a second
	// engine", 2026-09-03) -- it named setup.go:1705, which is this
	// NewEngine call, and read it as construction-time state shared between
	// executions. It is not, so there was nothing to decide.
	deferPhase := wf.PendingTerminalStatus != ""
	if deferPhase {
		engineOpts = append(engineOpts, engine.WithDeferPhase())
		// A segment whose recorded outcome is a FAILURE is, for a component guest, the second phase of a run that was killed
		// with its defers owed (markKilledRunForItsDefers), or of a child failed by a terminating parent. Both stop at the
		// last stoppable event, which is what lets a body killed in a loop reach its defers (cleat#4079). The engine arms it
		// for a component guest only; a core module's segment is unchanged. A terminate's or cancel's segment is not a
		// failure and keeps stopping at its frontier.
		if wf.PendingTerminalStatus == "failed" || wf.PendingTerminalStatus == "dead_lettered" {
			engineOpts = append(engineOpts, engine.WithStopAtLastStoppable())
		}
	}
	if f := w.workflowFetcherFor(caller); f != nil {
		engineOpts = append(engineOpts, engine.WithFetcher(f))
		// The only runtime-visible trace that this execution got a Fetcher, and
		// the reason it exists: TestExecuteWorkflowInstallsTheFetcherOnlyWhenTheFlagIsSet
		// reads it, because a static reachability test passes with this block
		// present and never run (cleat-review, cleat#3404).
		w.logger.Debug("cleat_fetch is enabled for this execution", "workflow_id", wf.ID)
	}
	// cleat#4546: the query state an update's handler published is written before the update's promise settles, so a caller that sees the promise resolve reads that state. The
	// engine settles an update in the middle of a segment, and the state is otherwise stored when the segment ends. Always installed, not only with residency: it is the same
	// fenced write a held run uses (PublishQueryState), and it writes nothing when the state has not changed since this execution last wrote it.
	engineOpts = append(engineOpts, engine.WithQueryStatePublisher(func(ctx context.Context, state map[string]string) error {
		return execStore.PublishQueryState(ctx, wf.ID, w.id, wf.Generation, state)
	}))
	// Residency: only when it is on, so a worker that has not enabled it does not even read the guest's metadata for it. The handle carries what a wait
	// is not told (which run, which language, how long its history is), and nil, which is what an off set hands out, changes nothing.
	if w.resident.Enabled() {
		engineOpts = append(engineOpts, engine.WithResidency(w.resident.ForRun(engine.ResidentRunInfo{
			WorkflowID: wf.ID,
			Language:   wasm.DetectLanguage(wasmBytes),
			CodeKey:    engine.CodeID(wasmBytes),
			EventCount: len(history),
			// Without this nothing is held (engine.WithResidency): a held run has to be able to prove it still owns its claim before it goes back to the guest.
			ClaimCheck: func(ctx context.Context) error { return w.claimStillMine(ctx, wf) },
			// A held run never returns to the worker, and query state is written only when an execution returns, so what the guest set before its wait would be invisible to a
			// client for the whole hold. This writes it at hold admission, fenced like the finalize it stands in for; a failure refuses the hold and the suspension writes it
			// (cleat#4162, the AI agent platform scenario).
			PublishState: func(ctx context.Context, state map[string]string) error {
				return execStore.PublishQueryState(ctx, wf.ID, w.id, wf.Generation, state)
			},
			// cleat#4275: say in the store that the run is held, so another worker's reaper reclaims it at --held-reclaim-after if this one dies, and clear it when the hold ends,
			// before the claim check. Both or neither: a store that cannot mark, or a worker with the fast path off, holds the run unmarked (reclaimed at the ordinary window).
			MarkHeld:  heldMarkerFor(w, execStore, wf, true),
			ClearHeld: heldMarkerFor(w, execStore, wf, false),
			// cleat#4684: a held run stops counting against --concurrency, and a woken one waits for a slot. NOT tied to MarkHeld/ClearHeld: heldMarkerFor returns nil with the
			// fast path off, and the slot must be released then too.
			HoldAdmitted: w.holdAdmittedFor(wf),
			HoldEnded:    w.holdEndedFor(wf),
		})))
	}
	eng := engine.NewEngine(nil, caller, engineOpts...)
	eng.Metrics = w.Metrics

	w.execEngines.Store(wf.ID, eng)

	// ---- Execute/Resume ----
	inputJSON := wf.Input
	setupElapsed := time.Since(workflowStartTime)
	engineStart := time.Now()
	// execCtx, not w.ctx: cleat#2008, so a fenced-out run does not also stop
	// every OTHER execution this worker holds. What actually refuses this
	// run's next durable call is fencedRuns via WithCanStartNewWork above,
	// not this context -- see fencedRuns' doc comment for the measurement
	// showing wasmtime's host-call dispatch never observes it.
	if metrics := w.Metrics; metrics != nil {
		execCtx = engine.WithGuestLinearMemoryObserver(execCtx, wf.DefName, func(ctx context.Context, workflowName, language string, bytes uint64) {
			metrics.RecordWorkflowGuestLinearMemory(ctx, workflowName, language, bytes)
		})
	}
	execCtx = engine.WithWorkflowMaxMemoryMB(execCtx, maxMemoryMB)
	result, resultHistory, suspended, _, queryState, err := eng.Replay(execCtx, wasmBytes, entryPoint, inputJSON, history)
	engineElapsed := time.Since(engineStart)
	if len(history) > 0 {
		w.Metrics.RecordReplayDuration(context.Background(), engineElapsed)
	} else {
		w.Metrics.RecordFreshDuration(context.Background(), engineElapsed, wf.DefName)
	}
	// Update throughput gauges (events/sec).
	if engineElapsed.Seconds() > 0 {
		eventsPerSec := float64(len(resultHistory)) / engineElapsed.Seconds()
		if len(history) > 0 {
			w.Metrics.SetReplayThroughput(context.Background(), eventsPerSec)
		} else {
			w.Metrics.SetFreshThroughput(context.Background(), eventsPerSec)
		}
	}
	// SHUTDOWN OBSERVED: release, whatever came back (cleat#2285). Once the worker's lifetime is cancelled the
	// guest has been told to stop (or was refused new work), so nothing it returned describes what the
	// workflow did: an error may be the shutdown, a "done" may be a compensation that ran on a fault that never
	// happened. w.ctx is cancelled before the guest can observe anything (the engine's shutdown channel IS
	// w.ctx.Done()), so a false reading here means the guest saw nothing. The run goes back to the queue and
	// another worker replays it from its durable history: at-least-once, as after a crash.
	if w.shuttingDown() {
		w.logger.InfoContext(context.Background(), "worker shutting down: releasing the run for another worker instead of persisting its outcome",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "errored", err != nil, "suspended", suspended != nil)
		w.releaseWorkflow(wf)
		return
	}
	// FENCED OUT: the same reasoning one generation later (cleat#2942). The
	// fence cancelled this execution's context (cleat#2008 fix 1), so what came
	// back describes a segment that was cut off rather than a workflow that
	// failed -- an error may be the cancellation landing on a read the engine
	// makes before the guest runs, and a "done" cannot be trusted either,
	// because the guest's next durable call was refused. The release below is
	// itself fenced on (id, worker, generation), so for a run another worker
	// legitimately reclaimed this is a no-op that logs at debug -- which is
	// exactly the "a lost fence is not an error" rule recordTerminalFailure's
	// own doc states.
	if w.releaseIfStopped(wf, "post-replay", err) {
		return
	}
	if err != nil {
		// The engine could not read the limits this run must run under, so the
		// guest never ran (cleat#3565). Nothing happened to the workflow: it is
		// released with a backoff, not failed, and not finalized as a defer
		// segment would be. Before the deferPhase branch for that reason -- an
		// unrun cleanup is not a lost one.
		if errors.Is(err, engine.ErrLimitsUnavailable) {
			w.releaseForLimitsUnavailable(wf, err)
			return
		}
		// A component the precompile child could not compile for want of memory: the guest never ran, so this is not the workflow's failure either. Released with the
		// refusal's own retry-after, so it is not claimed again every few seconds and does not respawn a child that was just killed.
		if errors.Is(err, engine.ErrComponentCompileRefused) {
			w.releaseForComponentCompileRefused(wf, err)
			return
		}
		if deferPhase {
			// A defer segment that could not run is still a terminate that
			// has to complete. The outcome was decided and recorded before
			// this segment was ever claimed, and there is no failure this
			// replay can report that changes it -- so the workflow is
			// finalized with the recorded outcome and the cleanup is
			// reported as lost, rather than left in 'terminating' for the
			// deadline to pick up five minutes later.
			//
			// Not left to writeTerminalFailure's guard, which covers the
			// failure paths that run before the segment: this one has the
			// segment's own events, and they still belong in the history
			// even when the execution that produced them ended badly.
			w.logger.ErrorContext(context.Background(), "defer phase failed; terminating without its cleanup",
				"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
			w.finishDeferPhase(wf, execStore, history, resultHistory, workflowStartTime)
			return
		}
		w.logger.ErrorContext(context.Background(), "execution error", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		var ce *engine.CleatError
		errorCode := engine.ErrUnknown.String()
		errorOp := ""
		if errors.As(err, &ce) {
			errorCode = ce.Code.String()
			errorOp = ce.Op
		}
		errMsg := err.Error()
		// A COMPONENT guest that was killed with defers still owed cannot run them in this process, so the run goes through
		// a defer segment on a fresh instance instead of being failed here (cleat#4079). Nothing else changes for a run
		// that owes no defers, a core module, or a guest that failed through its own entry point.
		if w.markKilledRunForItsDefers(wf, eng, errMsg, errorCode, errorOp, history, resultHistory, queryState) {
			return
		}
		// resultHistory, not history: the exhaustion that ended this workflow
		// was recorded by the segment that just ran, so it is only in the
		// post-execution history. Passing the pre-execution `history` here
		// would look correct and dead-letter nothing on a first failure.
		w.recordTerminalFailureWithHistory(wf, workflowStartTime, errMsg, errorCode, errorOp, resultHistory, queryState)
		return
	}

	// ---- Handle result ----
	// Determine the final status before any DB writes so we can use the
	// appropriate atomic method for each path.

	// Collect new events (if any) so the same slice is available to all branches.
	var newEvents []engine.EventRecord
	if len(resultHistory) > len(history) {
		// Persisted as the engine produced them. Redaction is applied where data
		// leaves the system, not here (cleat#3581); the loop that used to redact
		// Request and Response at this point was also not the protection it read
		// as, because events are flushed before the segment ends (cleat#3584).
		newEvents = resultHistory[len(history):]
	}

	// A defer segment ends by applying the outcome its first phase recorded,
	// whatever shape it came back in. It normally comes back SUSPENDED -- the
	// body replays, asks for its first piece of new work, and is refused -- so
	// the ordinary reading of that suspension (reschedule and run again later)
	// is exactly the wrong one here, and this branch has to come before it.
	if deferPhase {
		w.finishDeferPhase(wf, execStore, history, resultHistory, workflowStartTime)
		return
	}

	if suspended != nil && suspended.Reason == "continue_as_new" {
		// ContinueAsNew: atomically append events, create a new run, and
		// complete the current one — all in a single database transaction.
		nextVersion, refusal, vErr := continuationVersion(w.ctx, execStore, wf, suspended.NewVersion)
		if vErr != nil {
			// A failed READ says nothing about the version. Release the run so a claim replays the segment and
			// asks again, rather than failing a workflow over a transient store error.
			w.logger.ErrorContext(context.Background(), "continue_as_new: could not check the requested version; releasing the run", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "requested_version", suspended.NewVersion, "error", vErr)
			w.returnToQueueAfterBackoff(wf)
			return
		}
		if refusal != "" {
			w.logger.ErrorContext(context.Background(), "continue_as_new refused: requested version unavailable", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "requested_version", suspended.NewVersion, "current_version", wf.DefVersion)
			w.recordTerminalFailure(wf, workflowStartTime, refusal, engine.ErrPermanent.String(), "")
			return
		}
		w.logger.InfoContext(context.Background(), "continue_as_new: starting new run", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "next_version", nextVersion)
		newRunID, err := execStore.ContinueAsNew(engine.WithContinuationRecordFrom(w.ctx, history), wf.ID, w.id, wf.Generation, wf.DefName, nextVersion, json.RawMessage(suspended.NewInput), newEvents, result, queryState, wf.Priority)
		if errors.Is(err, engine.ErrFenceLost) {
			// Normal and expected under reaping: another worker now owns
			// this workflow (this one was reaped as stale and reclaimed).
			// Not an error -- return cleanly without retrying or failing
			// the workflow out from under its new owner.
			w.logger.DebugContext(context.Background(), "continue_as_new: fence lost, workflow reassigned to another worker", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
			return
		}
		if err != nil {
			w.logger.ErrorContext(context.Background(), "continue_as_new failed", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
			w.recordTerminalFailure(wf, workflowStartTime, fmt.Sprintf("continue_as_new: %v", err), engine.ErrUnknown.String(), "")
			return
		}
		w.logger.InfoContext(context.Background(), "continued as new run", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "new_run_id", newRunID)
		w.Metrics.RecordWorkflowCompleted(context.Background(), wf.DefName, "")
		w.Metrics.RecordWorkflowDuration(context.Background(), time.Since(workflowStartTime), wf.DefName, "done", "")
		return
	}

	// Non-ContinueAsNew: atomically append events and finalize the workflow status
	// in a single database transaction.
	finalStatus := "done"
	var nextWakeAt time.Time
	if suspended != nil {
		finalStatus = "ready"
		nextWakeAt = suspended.SuspendUntil
		if suspended.EventWriteFailure != "" {
			// A recorded event could not be written (cleat#4160): count it across the suspend, back off, and fail the run at the bound
			// (cleat#4167). stop means the run was released, failed or handed over, and there is nothing left to finalize.
			wake, stop := w.countEventWriteFailure(wf, execStore, suspended, newEvents, workflowStartTime, queryState)
			if stop {
				return
			}
			nextWakeAt = wake
		} else if wf.WriteFailureSuspends == nil || *wf.WriteFailureSuspends != 0 {
			// A clean segment ending 'ready'. Never on 'done': a finished run is never read again. nil means the claim did not read the
			// count, and then it is cleared anyway: a missed reset would fail a healthy run.
			w.clearEventWriteFailures(wf, execStore)
		}
	}

	queryStart := time.Now()
	// cleat#3782: a child await's suspension names the children, and the store checks them inside this finalize's transaction (engine/child_wake.go).
	fctx := engine.WithChildWakeOf(w.ctx, suspended)
	err = execStore.FinalizeWorkflowSegment(fctx, wf.ID, w.id, wf.Generation, newEvents, finalStatus, result, "", "", queryState, nextWakeAt)
	finalizeElapsed := time.Since(queryStart)
	if errors.Is(err, engine.ErrFenceLost) {
		// Normal and expected under reaping: another worker now owns this
		// workflow (this one was reaped as stale and reclaimed). Not an
		// error -- return cleanly without retrying or failing the
		// workflow out from under its new owner.
		w.Metrics.RecordDBQueryLatency(context.Background(), time.Since(queryStart), "finalize")
		w.logger.DebugContext(context.Background(), "finalize: fence lost, workflow reassigned to another worker", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return
	}
	if err != nil {
		if engine.DebugTiming {
			w.logger.InfoContext(context.Background(), "TIMING: finalize error", "worker_id", w.id, "workflow_id", wf.ID, "elapsed_ms", finalizeElapsed.Milliseconds())
		}
		w.Metrics.RecordDBQueryLatency(context.Background(), time.Since(queryStart), "finalize")
		if isConnectionError(err) {
			w.logger.WarnContext(context.Background(), "DB down finalizing", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
			w.releaseWorkflow(wf)
			return
		}
		w.logger.ErrorContext(context.Background(), "finalize error", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		var ce *engine.CleatError
		errorCode := engine.ErrUnknown.String()
		errorOp := ""
		if errors.As(err, &ce) {
			errorCode = ce.Code.String()
			errorOp = ce.Op
		}
		errMsg := err.Error()
		w.recordTerminalFailure(wf, workflowStartTime, errMsg, errorCode, errorOp)
		return
	}
	w.Metrics.RecordDBQueryLatency(context.Background(), time.Since(queryStart), "finalize")
	// Read outside the `ready` block below on purpose: the hold guard records every outermost call inside a suspension-conditioned block.
	childWoke := engine.ChildWakeFired(fctx)

	// A run suspended on a timer comes due at nextWakeAt, and nothing else wakes an idle worker for it (cleat#4491): schedule the poll for that moment. After the finalize SUCCEEDED, and
	// not before it: a fence-lost or failed finalize returned above, and a nudge for a run this worker no longer owns would be a wasted claim.
	if finalStatus == "ready" {
		w.timerNudge.at(nextWakeAt)
		if childWoke {
			// cleat#3782: the store moved this run's wake to now because an awaited child had already finished; poll for it now, not at +30 s.
			w.timerNudge.at(time.Now())
		}
	}

	// finalStatus here is only ever "done" or "ready" (set a few lines up),
	// never "failed" -- a segment that fails does not reach FinalizeWorkflowSegment
	// at all, it goes through recordTerminalFailureWithHistory instead. "ready"
	// is a suspend, not a terminal outcome, so it owes none of the three
	// post-settle side effects. See notifyTerminal for what those are and why
	// this used to gate on "done" || "failed" here, which made half of every
	// gate below dead. cleat#1976.
	if finalStatus == "done" {
		w.notifyTerminal(wf, finalStatus)
	}

	// Post-finalization: logging and non-DB side effects.
	if finalStatus == "done" {
		// No defer pass here.
		//
		// finalStatus "done" means the guest reached cleat_complete with a
		// result, so it came out through its entry point wrapper -- and that
		// wrapper runs the registered defer bodies before reporting
		// (wasm/exports.go, IMPROVEMENT-PLAN 3.70). This used to call
		// w.runDefers, which looked for an export named "cleat_defer_<id>"
		// that no guest in any language has ever had, and logged the miss as
		// "defer execution failed" for cleanup that had just run.
		//
		// The abnormal paths are unaffected: a guest that trapped, was fenced
		// or timed out never reached its wrapper, and Engine.Execute still
		// runs its defers.

		duration := time.Since(workflowStartTime)
		w.Metrics.RecordWorkflowDuration(context.Background(), duration, wf.DefName, "done", "")
		w.Metrics.RecordWorkflowCompleted(context.Background(), wf.DefName, "")
		w.logger.InfoContext(context.Background(), "workflow completed", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "duration", duration, "replay_ms", engineElapsed.Milliseconds(), "finalize_ms", finalizeElapsed.Milliseconds())
		if engine.DebugTiming {
			w.logger.InfoContext(context.Background(), "TIMING: breakdown", "worker_id", w.id, "workflow_id", wf.ID, "total_ms", duration.Milliseconds(), "setup_ms", setupElapsed.Milliseconds(), "replay_ms", engineElapsed.Milliseconds(), "finalize_ms", finalizeElapsed.Milliseconds())
		}
	} else {
		w.logger.InfoContext(context.Background(), "workflow suspended", "worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "reason", suspended.Reason, "wake_at", nextWakeAt)
	}
}

func (w *Worker) heartbeatLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("heartbeat", w.heartbeatInterval)

	// A Timer, not a Ticker, re-armed by hand each iteration: on a failed or
	// troubled call this reschedules soon rather than waiting out the full
	// interval -- "heartbeat immediately on reconnect" (cleat#2005). The
	// sooner this worker's own heartbeat lands again after a stall, the
	// sooner reapingIsSafe() -- on this worker's own reaper, and via
	// heartbeat_at on every OTHER worker's -- trusts it again. See
	// heartbeatRetryInterval's doc for the bound.
	timer := time.NewTimer(w.heartbeatInterval)
	defer timer.Stop()

	for {
		select {
		case <-w.getLoopCtx("heartbeat").Done():
			return
		case <-timer.C:
			w.healthTracker.recordRun("heartbeat")
			hbStart := time.Now()
			ok := w.heartbeatAndFenceInFlight()
			w.Metrics.SetBackgroundLoopDuration(w.ctx, "heartbeat", time.Since(hbStart).Seconds())
			if ok {
				timer.Reset(w.heartbeatInterval)
			} else {
				timer.Reset(w.heartbeatRetryInterval())
			}
		}
	}
}

// heartbeatRetryInterval is how soon heartbeatLoop retries after a failed or
// troubled call, rather than waiting out the full --heartbeat interval.
// Capped at one second: short enough that a worker recovering from a stall
// re-proves itself quickly, and never longer than heartbeatInterval itself
// (an operator running with --heartbeat below one second gets no slower a
// retry than their own normal cadence). cleat#2005.
func (w *Worker) heartbeatRetryInterval() time.Duration {
	return heartbeatRetryIntervalFor(w.heartbeatInterval)
}

// heartbeatRetryIntervalFor is heartbeatRetryInterval's arithmetic as a pure
// function of heartbeat, split out (cleat-review's fourth round on
// cleat#2005) so minimumReclaimAfter can fold this delay into the stated
// invariant instead of restating `min(heartbeat, time.Second)` as a second,
// separately-maintained literal.
func heartbeatRetryIntervalFor(heartbeat time.Duration) time.Duration {
	return min(heartbeat, time.Second)
}

// heartbeatBatchStore is the store HeartbeatBatchFenced actually calls
// through: heartbeatStore when one was built (--heartbeat-max-connections >
// 0), else `store` -- see heartbeatStore's own doc comment for why this
// exists. Not used for the idle-ping path in heartbeatAndFenceInFlight below,
// which has no in-flight work of this worker's own competing for `store`'s
// pool at the moment it runs.
func (w *Worker) heartbeatBatchStore() engine.WorkflowStore {
	if w.heartbeatStore != nil {
		return w.heartbeatStore
	}
	return w.store
}

// heartbeatStoreForTenant is the store a run of another tenant is beaten
// through (cleat#3571). With an isolated heartbeat pool it is that pool,
// re-scoped to the tenant with WithTenant: a copy that shares the pool and
// carries a different tenant id, so it costs no connection and
// --heartbeat-max-connections still bounds everything the heartbeat holds. Before
// this the other tenant's beat went through storeForTenant, which is the
// EXECUTION pool, so the isolation covered the worker's own tenant's runs and
// not the others'.
//
// Only the two stores that supply the tenant on every transaction are re-scoped.
// PostgreSQL sets cleat.tenant_id per transaction (beginTxWithRLS) and SQL Server
// asserts SESSION_CONTEXT per transaction (beginTxWithContext), so one pooled
// connection can carry a different tenant's beat each call. MySQL's tenant is the
// database the pool was opened on and a sharded store routes by tenant, so
// neither can be re-scoped here, and neither is helped: they fall through to
// storeForTenant, as does a worker with no isolated pool.
//
// What a re-scoped beat leaves behind on SQL Server was measured on the shipped
// driver (2026-11-12): the session context it set is gone when the pooled
// connection is next used, and is visible on that connection until then. Nothing
// here depends on that, because HeartbeatBatchFenced asserts its tenant at the
// start of every transaction, but a plain statement run on this pool would depend
// on it, so heartbeatBatchStore is held to being the only reader of heartbeatStore
// (TestTheHeartbeatPoolIsUsedOnlyThroughHeartbeatBatchStore).
func (w *Worker) heartbeatStoreForTenant(tenantID string) (engine.WorkflowStore, func(), error) {
	switch s := w.heartbeatStore.(type) {
	case *engine.PostgresStore:
		return s.WithTenant(tenantID), func() {}, nil
	case *engine.MSSQLStore:
		return s.WithTenant(tenantID), func() {}, nil
	}
	return w.storeForTenant(tenantID)
}

// heartbeatAndFenceInFlight heartbeats every run this worker's OWN goroutines
// are currently executing, fenced individually per (run, generation) rather
// than in the single unfenced statement BatchHeartbeat used to issue.
// cleat#2008 replaced BatchHeartbeat with this at the worker's one
// heartbeat-loop call site -- BatchHeartbeat itself is gone, not left
// standing for other callers, because it had none (see
// engine/store_interface.go's HeartbeatBatchFenced doc) -- because this does
// everything BatchHeartbeat did here PLUS the fence check, in the same
// number of round trips.
//
// w.inflight is exactly the population this needs, and exactly the
// population BatchHeartbeat's own WHERE clause matched: a run leaves
// w.inflight (executeWorkflow's own deferred Delete) in the same moment it
// leaves status='running' (FinalizeWorkflowSegment always changes one when it
// changes the other), so the two have never had a gap to close.
// heartbeatAndFenceInFlight's bool return is "did this call land" -- used
// only by heartbeatLoop to decide whether to retry immediately rather than
// wait out the full interval. cleat#2005: see the loop's own comment on why
// that matters for how soon this worker's own reaper (and every other
// worker's) trusts it again after a stall.
func (w *Worker) heartbeatAndFenceInFlight() bool {
	w.heartbeatTickMu.Lock()
	defer w.heartbeatTickMu.Unlock()
	tickStart := time.Now()
	var runs []engine.GenerationKey
	byTenant := map[string][]engine.GenerationKey{}
	// groupSince is the earliest claimedAfter among a group's runs, or tickStart
	// for a run registered without one: the instant a group's clock starts from
	// if it has never been answered.
	groupSince := map[string]int64{}
	w.inflight.Range(func(key, value any) bool {
		wf, ok := value.(*engine.WorkflowInstance)
		if !ok {
			return true
		}
		gk := engine.GenerationKey{WorkflowID: wf.ID, Generation: wf.Generation}
		runs = append(runs, gk)
		group := w.heartbeatGroupFor(wf.TenantID)
		byTenant[group] = append(byTenant[group], gk)
		since := tickStart.UnixNano()
		if v, ok := w.claimedAfter.Load(gk); ok && v.(int64) < since {
			since = v.(int64)
		}
		if cur, ok := groupSince[group]; !ok || since < cur {
			groupSince[group] = since
		}
		return true
	})
	if len(runs) == 0 {
		// cleat#2005 follow-up review: this used to return success here
		// without ever touching the database, so an idle worker's
		// lastDBTrouble stayed clean through a stall it never observed --
		// "no trouble recorded" meant "never checked," and its reaper
		// trusted a staleness reading it had no basis to trust. A DBPinger
		// probe is what an idle worker's heartbeat tick calls instead, so
		// the two read the same. See DBPinger and lastDBContactOK.
		//
		// A store that doesn't implement DBPinger (every test double today)
		// is deliberately NOT treated as clean here: recordDBContactOK is
		// called only after a REAL successful probe, never merely because
		// none was available. A store with no way to prove liveness while
		// idle must not let its reaper act on staleness while idle either --
		// failing closed, not open. It still reaps normally once it has
		// in-flight work of its own, via the busy path below.
		if !w.pingOwnStore() {
			w.Metrics.RecordBackgroundLoop(w.ctx, "heartbeat", "error")
			return false
		}
		w.lastHeartbeatOK.Store(time.Now().UnixNano())
		w.Metrics.RecordBackgroundLoop(w.ctx, "heartbeat", "ok")
		return true
	}

	// ONE CALL PER TENANT, each through that tenant's own store (cleat#3566).
	//
	// HeartbeatBatchFenced reads workflow_leases, which is FORCE ROW LEVEL
	// SECURITY on PostgreSQL and a security policy on SQL Server, and the tenant
	// it sees is a property of the store instance, not of the call. This used to
	// send every in-flight run, of every tenant, through the worker's own store,
	// so a run of any OTHER tenant was invisible to it: reported lost at its
	// first beat, its heartbeat_at never renewed, its next durable call refused
	// by the fence, and the run released and re-claimed instead of finishing. A
	// run of the worker's own tenant was unaffected, which is why a suite that
	// runs the default tenant, or a role that bypasses the policy, never saw it.
	//
	// The worker's own tenant uses heartbeatBatchStore(), cleat#2009's isolated
	// heartbeat pool. Every other tenant uses the same pool re-scoped to that
	// tenant (heartbeatStoreForTenant), so a burst of execution traffic cannot
	// queue ANY tenant's beat; where there is no such pool, or the dialect cannot
	// re-scope one, it falls back to storeForTenant, as executeWorkflow does for
	// the same run (cleat#3571).
	//
	// A group that cannot be asked says nothing about its own runs, exactly as a
	// failed call said nothing before: it is logged, recorded as trouble, and its
	// runs are not fenced. The other groups' verdicts are still real and are
	// applied, so one tenant's pool being down does not stop the fence for the
	// rest. The call counts as landed only if every group was answered.
	//
	// Bounded so a stalled connection is recorded as trouble instead of
	// silently outliving the stall -- see dbCallDeadline's doc. A database
	// that merely delays rather than refuses (cleat#2005's docker-pause
	// reproduction) never returns a connection error at all; only a
	// deadline catches that shape.
	var lost []string
	allAnswered := true
	// answeredAt is the instant each answered group's call BEGAN. A clock is
	// stamped with that and not with the time the loop finished: the store
	// vouched for the lease as of the call, and stamping later would credit it
	// with up to one dbCallDeadline per group still ahead of it in the loop.
	answeredAt := map[string]int64{}
	for _, group := range heartbeatGroupOrder(byTenant) {
		groupRuns := byTenant[group]
		callStart := time.Now().UnixNano()
		hbStore, release := w.heartbeatBatchStore(), func() {}
		if group != "" {
			var openErr error
			hbStore, release, openErr = w.heartbeatStoreForTenant(group)
			if openErr != nil {
				// Not recordDBTrouble: this is one tenant's pool, and what
				// lastDBTrouble guards is whether THIS worker can trust a
				// staleness reading from its own store. The worker's own group
				// (or the idle ping) says that.
				allAnswered = false
				w.logger.ErrorContext(w.ctx, "heartbeat: no store for a tenant's in-flight runs; they are not fenced this tick",
					"worker_id", w.id, "tenant_id", group, "runs", len(groupRuns), "error", openErr)
				continue
			}
		}
		var groupLost []string
		err := w.probeBoundedCall(func(hbCtx context.Context) error {
			var err error
			groupLost, err = hbStore.HeartbeatBatchFenced(hbCtx, w.id, groupRuns)
			return err
		})
		release()
		if err != nil {
			allAnswered = false
			if group == "" {
				w.recordDBTrouble()
			}
			if isConnectionError(err) {
				w.logger.WarnContext(w.ctx, "HeartbeatBatchFenced failed: DB appears down", "worker_id", w.id, "tenant_id", group)
			} else {
				w.logger.ErrorContext(w.ctx, "HeartbeatBatchFenced error", "worker_id", w.id, "tenant_id", group, "error", err)
			}
			// A failed heartbeat tells us nothing about which runs are lost --
			// only that we could not ask. Cancelling on an error here would
			// stop every in-flight execution on a single transient DB blip.
			// cleat#2008 decision 2 (stand down after sustained failure) is the
			// deliberately separate, slower response to this case.
			continue
		}
		lost = append(lost, groupLost...)
		answeredAt[group] = callStart
	}

	// What each answer is evidence of. The worker-wide readings
	// (lastHeartbeatOK, lastDBContactOK) say whether THIS worker's own store can
	// be reached, so they move on the own group's answer -- or, when none of the
	// in-flight runs is the worker's own, on the idle ping the loop makes with
	// nothing to beat. A tenant's answer moves only that tenant's reading.
	// Letting any group's failure hold the worker-wide reading back made one
	// tenant's unopenable store refuse new durable calls for every run, including
	// runs whose own beat had landed (cleat#3566 review).
	if _, hasOwn := byTenant[""]; hasOwn {
		if at, ok := answeredAt[""]; ok {
			w.recordDBContactOK()
			w.lastHeartbeatOK.Store(at)
		}
	} else {
		pingStart := time.Now().UnixNano()
		if w.pingOwnStore() {
			w.lastHeartbeatOK.Store(pingStart)
		}
	}
	for group := range byTenant {
		if group == "" {
			continue
		}
		if at, ok := answeredAt[group]; ok {
			w.groupHeartbeatOK.Store(group, at)
		} else {
			// A group never answered starts its clock at the earliest claim among
			// its runs, so a tenant whose very first beat fails is presumed lost
			// at claim + reclaimAfter, when the reaper may take it, and not at
			// first tick + reclaimAfter.
			w.groupHeartbeatOK.LoadOrStore(group, groupSince[group])
		}
	}
	w.groupHeartbeatOK.Range(func(k, _ any) bool {
		if _, present := byTenant[k.(string)]; !present {
			w.groupHeartbeatOK.Delete(k)
		}
		return true
	})
	if allAnswered {
		w.Metrics.RecordBackgroundLoop(w.ctx, "heartbeat", "ok")
	} else {
		w.Metrics.RecordBackgroundLoop(w.ctx, "heartbeat", "error")
	}

	// cleat#2942: the generations as SENT, kept so the fence's WARN below can
	// print the generation the store judged against beside the one it reads
	// live from w.inflight. The two differ exactly when a same-worker
	// re-claim landed while this call was in flight, and today's message
	// prints only the live one -- so it reads as a run superseded by itself.
	sentGeneration := make(map[string]int64, len(runs))
	for _, r := range runs {
		sentGeneration[r.WorkflowID] = r.Generation
	}

	for _, id := range lost {
		sentGen := sentGeneration[id]

		wfAny, ok := w.inflight.Load(id)
		if !ok {
			continue
		}
		wf, _ := wfAny.(*engine.WorkflowInstance)
		if wf == nil {
			continue
		}
		cancelAny, ok := w.execCancel.Load(id)
		if !ok {
			// Already gone -- the execution finished (and deregistered
			// itself) between the snapshot above and this heartbeat
			// returning. Nothing to cancel.
			continue
		}
		reg, ok := cancelAny.(*execRegistration)
		if !ok || reg == nil {
			continue
		}
		// cleat#2942: judge the fence against the generation SENT, not the one
		// live in these maps now. A suspend makes this worker re-claim its OWN
		// run milliseconds later, and claiming Stores by wf.ID, so a successor
		// overwrites both entries in place. If either has moved to a later
		// generation, the hand-over this fence exists to perform has ALREADY
		// happened locally: nothing of the judged generation is left to stop,
		// and cancelling here would kill the execution that just claimed --
		// which then dies in its pre-replay reads and (engine/executor.go:249)
		// is surfaced as a fatal "checksum verification failed", failing a run
		// that should simply have been handed over.
		if wf.Generation != sentGen || reg.generation != sentGen {
			w.logger.WarnContext(w.ctx, "heartbeat: run was re-claimed while the fence was deciding; not fencing",
				"worker_id", w.id, "workflow_id", id, "def_name", wf.DefName,
				"sent_generation", sentGen, "generation", wf.Generation)
			continue
		}
		w.logger.WarnContext(w.ctx, "execution fenced out: run superseded by a later generation",
			"worker_id", w.id, "workflow_id", id, "def_name", wf.DefName,
			"sent_generation", sentGen, "generation", wf.Generation)
		w.Metrics.RecordExecutionFencedOut(w.ctx, wf.DefName)
		// This, not cancel() below, is what stops the NEXT durable call --
		// see fencedRuns' doc comment. Set only here, alongside the execCancel
		// that proves the execution is still registered, so a run that has
		// already finished (and deregistered) by the time this loop reaches
		// it never gets an entry nothing would go on to delete. The value is
		// the generation judged, so the executing run's own CompareAndDelete
		// removes only its own marker (cleat#2942).
		w.fencedRuns.Store(id, sentGen)
		reg.cancel()
	}
	return allAnswered
}

// errClaimLost is what a held run's claim check returns when the store no longer has the run assigned to this execution.
var errClaimLost = errors.New("the run is no longer assigned to this execution")

// errClaimUnknown is what it returns when the question could not be answered: the heartbeat did not land for every group, or this worker has no way to ask.
var errClaimUnknown = errors.New("the store could not confirm that the run is still assigned to this execution")

// claimStillMine is the engine's ClaimCheck for a held run (cleat#4162, PR 2c): asked every time the hold ends and before control goes back to the guest, it answers whether the
// store still has THIS execution assigned to this worker.
//
// IT RUNS THE HEARTBEAT, and does not ask the store itself, for two reasons that are the same reason. "Lost" then means exactly what it means to the heartbeat and does exactly
// what the heartbeat does (the run is marked fenced, so its next durable call is refused, and its execution is cancelled), because it is the heartbeat. And the heartbeat pool
// is used from one place only (TestTheHeartbeatPoolIsUsedOnlyThroughHeartbeatBatchStore, cleat#3571): a second caller of its accessors is a second user of a pool whose
// connections carry another tenant's session context on SQL Server, which that guard exists to refuse.
//
// WHY IT IS NOT LEFT TO THE HEARTBEAT'S TICKER. A terminate, a cancel or a reclaim bumps the lease's generation and clears assigned_to, and the ticker reports the run lost at
// its next tick, up to --heartbeat later. A SUSPENDED run cannot act in that interval: there is no claim for it to win. A held one can, if its timer fires first, and measured on a
// real worker (a_terminated_held_run_does_not_act_test.go) it did, reaching the outbound call after the terminate had committed.
//
// WHAT IT RETURNS. nil: the tick landed for every group and did not fence this run. errClaimLost: the run is fenced (by this tick or an earlier one). errClaimUnknown: the tick did
// not land for every group, which includes a tenant's store this worker could not open and a different tenant's unreachable pool, so it can over-report unknown and never
// under-report it. Unknown suspends WITHOUT the run being marked fenced: the heartbeat does not cancel on an error, because one blip would stop every execution, and here the one
// thing at stake is a run that will be replayed if the suspension stands, so the safe reading and the cheap one agree. A run that was in fact fine costs one replay.
func (w *Worker) claimStillMine(ctx context.Context, wf *engine.WorkflowInstance) error {
	fenced := func() bool {
		v, ok := w.fencedRuns.Load(wf.ID)
		return ok && v.(int64) == wf.Generation
	}
	// THE CHECK ANSWERS FOR THIS EXECUTION, NOT FOR ITS RUN ID. The tick sends and fences whatever w.inflight holds for an ID, and claiming stores by ID alone, so a
	// successor this SAME worker claimed (a store hand-off it won back before its next tick) replaces the held execution there: the tick then heartbeats the
	// successor, never fences this one, and a check that read only the fence marker would call it still mine, so its outbound call could go out beside the
	// successor's. The store's generation fence hides that for writes, not for a call. Absent or another generation means it is no longer the registered
	// execution, which is lost. (cleat-review3 on #4276: held at generation 3, a successor registered at 4, the check answered nil.) Read again after the tick,
	// because a claim can land while the tick is in flight.
	superseded := func() bool {
		v, ok := w.inflight.Load(wf.ID)
		cur, isWf := v.(*engine.WorkflowInstance)
		return !ok || !isWf || cur.Generation != wf.Generation
	}
	lostBecause := func() string {
		switch {
		case fenced():
			return "terminated, cancelled or reclaimed while held"
		case superseded():
			return "replaced by a newer execution of the same run on this worker"
		}
		return ""
	}
	sendBack := func(why string) error {
		w.logger.WarnContext(ctx, "a held run no longer holds its claim at its wake ("+why+"); it is suspended instead of resumed",
			"worker_id", w.id, "workflow_id", wf.ID, "def_name", wf.DefName, "generation", wf.Generation)
		return errClaimLost
	}
	if why := lostBecause(); why != "" {
		return sendBack(why) // the ticker already learned of it, or a successor replaced this execution
	}
	landed := w.heartbeatAndFenceInFlight()
	if why := lostBecause(); why != "" {
		return sendBack(why)
	}
	if !landed {
		w.logger.WarnContext(ctx, "a held run could not revalidate its claim; it is suspended instead of resumed",
			"worker_id", w.id, "workflow_id", wf.ID, "def_name", wf.DefName)
		return errClaimUnknown
	}
	return nil
}

// heartbeatGroupFor names the group a run's heartbeat belongs to: "" for the
// worker's own tenant, which heartbeatBatchStore serves, and the tenant id for
// every other, which heartbeatStoreForTenant serves. It tracks storeForTenant's own first
// condition (a second copy of that rule is how the two come apart), because the
// group is only right if the store it selects is the store that run's lease row
// is visible through. cleat#3566.
func (w *Worker) heartbeatGroupFor(tenantID string) string {
	if w.storeFactory == nil || tenantID == "" || tenantID == w.storeTenantID {
		return ""
	}
	return tenantID
}

// heartbeatGroupOrder is the groups of byTenant in a fixed order, the worker's
// own first: the order is not load-bearing, but a map's is random and a log or a
// test that depends on which tenant was asked first should not be flaky.
func heartbeatGroupOrder(byTenant map[string][]engine.GenerationKey) []string {
	groups := make([]string, 0, len(byTenant))
	for g := range byTenant {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	return groups
}

// reclaimAfter is how long a run may go without a heartbeat before another
// worker may claim it.
//
// WHY THIS IS A SEPARATE KNOB FROM --heartbeat. It used to be
// max(heartbeatInterval*2, 10s) inline, which welded two unrelated questions
// together: how often a LIVE worker checks in, and how long a DEAD worker's
// work stays stranded. The rule that a run must miss two consecutive heartbeats
// before it is stale is a sound default -- a slow heartbeat should not cause
// false-positive reaping -- but it is only a default.
//
// A DATABASE OUTAGE STOPS THE HEARTBEAT WITHOUT THE WORKER BEING DEAD, and that
// is the case the coupling served badly. The heartbeat is written to the same
// database the workflow's events are, so a failover silences every worker at
// once; at the default 5s heartbeat every run in the fleet is reclaimable ten
// seconds in. Buying tolerance for that by raising --heartbeat also made
// heartbeats sparse, so a genuinely crashed worker's runs sat stranded for just
// as long -- paying for an occasional outage with every crash. cleat#1717.
//
// Zero means derive, so an operator who tuned --heartbeat keeps exactly the
// window they had.
//
// It deliberately does NOT govern the worker-membership lease in
// worker_membership.go, which answers a different question -- which workers
// exist, for shard distribution -- and still follows --heartbeat.
func (w *Worker) reclaimAfter() time.Duration {
	return reclaimWindow(w.reclaimTimeout, w.heartbeatInterval)
}

// heldReclaim is the staleness at which this worker's reaper reclaims a run another worker HOLDS (cleat#4275), or 0 when there is no fast path. See heldReclaimWindow.
func (w *Worker) heldReclaim() time.Duration {
	return heldReclaimWindow(w.heldReclaimFlag, w.reclaimTimeout, w.heartbeatInterval)
}

// withHeldReclaim arms the held arm of the reclaim statements for a call made with the returned context. reapingIsSafe has already been consulted by reapOnce, so this is only
// ever reached on a tick that waited out the full reclaim window after any database trouble of its own.
func (w *Worker) withHeldReclaim(ctx context.Context) context.Context {
	if d := w.heldReclaim(); d > 0 {
		return engine.WithHeldReclaimAfter(ctx, d)
	}
	return ctx
}

// heartbeatPresumedLost reports whether this worker's own heartbeats have
// been failing (or the DB has been unreachable) for at least as long as
// another worker is allowed to wait before reclaiming a run of ours.
// cleat#2008 decision 2.
//
// It is deliberately keyed on the SAME window ReapStaleInstances uses,
// rather than a separate knob: the question this answers -- "might another
// worker legitimately hold what I think is still mine?" -- is the mirror of
// the question the reaper answers, so the two must agree. A shorter window
// here would refuse new work before any reclaim could possibly have
// happened; a longer one would keep starting new durable calls after a
// reclaim already could have landed.
//
// Passed to every execution's Engine as WithCanStartNewWork -- see setup.go
// where execEngines are constructed.
func (w *Worker) heartbeatPresumedLost() bool {
	last := time.Unix(0, w.lastHeartbeatOK.Load())
	return time.Since(last) > w.reclaimAfter()
}

// heartbeatPresumedLostFor is heartbeatPresumedLost for one tenant's runs
// (cleat#3566). The worker's own tenant is the worker-wide reading. Any other
// tenant is its own group's: a tenant whose store has not answered a beat for
// reclaimAfter() is one whose runs another worker may now take, and nobody
// else's silence says anything about it. A tenant not yet seen by a tick has no
// reading of its own, so it takes the worker-wide one, whose seed is "now".
func (w *Worker) heartbeatPresumedLostFor(tenantID string) bool {
	group := w.heartbeatGroupFor(tenantID)
	if group == "" {
		return w.heartbeatPresumedLost()
	}
	if v, ok := w.groupHeartbeatOK.Load(group); ok {
		return time.Since(time.Unix(0, v.(int64))) > w.reclaimAfter()
	}
	return w.heartbeatPresumedLost()
}

// pingOwnStore asks the worker's own store whether it can be reached, as the
// heartbeat does when it has nothing of the worker's own tenant to beat. It
// records the outcome as DB trouble or confirmed contact. A store that does not
// implement DBPinger (every test double today) is deliberately NOT treated as
// clean, and reports true, as the idle path always has: recordDBContactOK is
// called only after a REAL successful probe.
func (w *Worker) pingOwnStore() bool {
	pinger, ok := w.store.(engine.DBPinger)
	if !ok {
		return true
	}
	if err := w.probeBoundedCall(pinger.PingDB); err != nil {
		w.recordDBTrouble()
		if isConnectionError(err) {
			w.logger.WarnContext(w.ctx, "idle heartbeat ping failed: DB appears down", "worker_id", w.id)
		} else {
			w.logger.ErrorContext(w.ctx, "idle heartbeat ping error", "worker_id", w.id, "error", err)
		}
		return false
	}
	w.recordDBContactOK()
	return true
}

// runIsFenced reports whether THIS generation of this run has had its own fenced
// heartbeat report it lost -- decision 1, scoped to one run rather than every run
// this worker holds. See fencedRuns' doc comment for why this, and not execCtx
// cancellation, is what freshCall actually refuses on.
//
// The generation is part of the question rather than a detail of it. fencedRuns is
// keyed by workflow id, and a marker outlives the claim that set it -- it is removed
// by the marking run's OWN teardown, which for a run that was fenced out may never
// come. An id-only read therefore answers "has ANY generation of this run been
// fenced", which is not what either caller asks, and both symptoms have one cause:
// a successor's GENUINE failure looks like a fence loss (runWasStopped releases it
// rather than recording it, so the run can cycle claim -> fail -> release -> claim),
// and a successor's guest has its durable calls refused by a fence that judged its
// predecessor (cleat#2956).
//
// Both callers can state the generation, and did not have to be changed to: the two
// release-path callers hold the instance, and the WithCanStartNewWork closure captures
// the same wf that WithGeneration is handed a few lines above it.
func (w *Worker) runIsFenced(workflowID string, generation int64) bool {
	v, ok := w.fencedRuns.Load(workflowID)
	return ok && v == generation
}

// recordDBTrouble marks this worker's own database contact as having just
// had trouble: a connection error, or a round trip that did not return
// before dbCallDeadline. Called from the heartbeat and reaper loops alike,
// because both are the same question asked from two directions -- can THIS
// worker currently reach the database at all? A worker that cannot has no
// basis for trusting a stale heartbeat_at as evidence that some OTHER
// worker died, rather than evidence that an outage silenced every worker's
// writes at once, itself included. See lastDBTrouble and reapingIsSafe.
// cleat#2005.
func (w *Worker) recordDBTrouble() {
	w.dbTroubleSeen.Store(true)
	w.lastDBTrouble.Store(time.Now().UnixNano())
}

// startingUp reports whether a closed reaper gate is only the start-up grace
// period: no database trouble has been recorded, and the worker is younger than
// twice its reclaim window. The bound is what keeps this from hiding a gate
// that never opens for a reason other than trouble (lastDBContactOK never
// confirmed, GAP3 in recordReapSkip's doc): past the window the tick is counted
// and warned about exactly as before. cleat#3792.
func (w *Worker) startingUp() bool {
	if w.startedAt.IsZero() || w.dbTroubleSeen.Load() {
		return false
	}
	return time.Since(w.startedAt) < 2*w.reclaimAfter()
}

// recordDBContactOK marks this worker's own database contact as having just
// been CONFIRMED clean: a heartbeat, idle ping, or reap that actually
// returned success within its deadline. The companion to recordDBTrouble,
// and reapingIsSafe requires both -- see lastDBContactOK's doc for why an
// absence of trouble is not the same claim as a confirmed success.
// cleat#2005 follow-up review.
func (w *Worker) recordDBContactOK() {
	w.lastDBContactOK.Store(time.Now().UnixNano())
}

// probeBoundedCall runs fn with a context bounded by dbCallDeadline, and
// promotes a nil error that still took longer than the deadline to return
// into an error of its own.
//
// WHY A "SUCCESSFUL" CALL CAN STILL BE TROUBLE. dbCallDeadline exists so a
// call in flight from before a stall began fails rather than silently
// outliving it -- but that guarantee depends on the underlying call actually
// aborting when its context is cancelled, and cleat-review measured that
// this does not universally hold: lib/pq's PingContext, in particular, can
// return a late success well past the context deadline under a real
// docker-pause stall, same as a driver returning success from an autocommit
// statement the server already finished (see MySQLStore.ReapStaleInstances'
// doc for that variant, which is why its fix is a transaction rather than
// this check alone -- this check is the generic backstop for calls where a
// transaction isn't the applicable fix, such as a plain ping). A call that
// took longer than its own deadline to return proves nothing about whether
// the round trip actually raced a stall, so it is treated the same as an
// explicit failure rather than trusted.
func (w *Worker) probeBoundedCall(fn func(ctx context.Context) error) error {
	deadline := w.dbCallDeadline()
	ctx, cancel := context.WithTimeout(w.ctx, deadline)
	start := w.dbReach.now()
	w.dbReach.beginCall()
	defer w.dbReach.endCall()

	// THE DEADLINE IS ENFORCED HERE, NOT ONLY OFFERED TO fn. lib/pq and go-mssqldb ignore a cancelled
	// context while the database is paused, so fn may not return for as long as the stall lasts, and a
	// worker that reports only when the call returns reports nothing until the outage is over. Measured
	// against a real `docker pause` (cleat#2007): cleat_db_reachable stayed 1 for the whole 25 seconds and
	// flipped only at unpause. The timer records the failure at the deadline; the call is left running
	// (it cannot be stopped) and its eventual return is not reported a second time.
	late := time.AfterFunc(deadline, func() {
		w.observeDBProbe(start, deadline, fmt.Errorf("call has not returned within its %v deadline: %w", deadline, context.DeadlineExceeded))
	})
	err := fn(ctx)
	cancel()
	elapsed := w.dbReach.now().Sub(start)
	if !late.Stop() {
		// The timer fired, so the deadline was already reported for this call.
		w.dbReach.touch()
		if err == nil {
			err = fmt.Errorf("call returned success after %v, past its %v deadline -- not trusted: %w", elapsed, deadline, context.DeadlineExceeded)
		}
		return err
	}
	if err == nil && elapsed > deadline {
		err = fmt.Errorf("call returned success after %v, past its %v deadline -- not trusted: %w", elapsed, deadline, context.DeadlineExceeded)
	}
	w.observeDBProbe(start, elapsed, err)
	return err
}

// reapingIsSafe reports whether this worker can currently trust a stale
// heartbeat_at as evidence that some OTHER worker died, rather than evidence
// that a stall silenced every worker's writes at once, itself included.
//
// TWO SEPARATE CONDITIONS, both required -- not one. cleat-review's follow-up
// on the first version of this gate (cleat#2005) found that "no trouble in
// reclaimAfter()" alone reopens the exact hole the gate exists to close: an
// IDLE worker with nothing to heartbeat made no database call at all in the
// old heartbeatAndFenceInFlight, so its lastDBTrouble stayed clean through a
// stall it never observed, and its reaper reclaimed a run whose true holder
// was alive throughout. "No trouble recorded" and "recently confirmed clean"
// are different claims, and only the second is evidence:
//
//  1. lastDBContactOK must be RECENT. This is the positive-evidence half --
//     a confirmed successful round trip, not merely an absence of a failed
//     one. The bound is 2*(heartbeatInterval + dbCallDeadline()), not a bare
//     2*heartbeatInterval: a probe attempt can legitimately take up to
//     dbCallDeadline() to return (success or failure) before the next one
//     starts, so a tighter bound flaps on ordinary probe latency, especially
//     at a low --heartbeat where the deadline is a larger fraction of the
//     interval. cleat-review measured this: at --heartbeat 1s, a merely
//     slow-but-healthy probe cycle can take longer than a bare 2x bound
//     allows.
//  2. lastDBTrouble must be OLD ENOUGH -- at least reclaimAfter() in the
//     past. This is the existing clean-window half: even with recent
//     confirmed contact, a failure inside the window means the window has
//     not genuinely elapsed yet.
//
// Condition 1 alone would accept a worker that just proved it can reach the
// database, even if it saw trouble a moment before -- which is exactly the
// window a real stall's recovery moves through, so both are required.
//
// THIS IS NOT heartbeatPresumedLost, DESPITE SHARING reclaimAfter() AS PART
// OF THE THRESHOLD. That one asks whether ANOTHER worker might legitimately
// have reclaimed one of THIS worker's own runs by now, so THIS worker should
// refuse to start new durable calls. This one asks the mirror question for
// the reaper: can THIS worker trust what it is about to read well enough to
// reclaim someone ELSE's run?
//
// See lastDBTrouble's and lastDBContactOK's docs for why both default
// pessimistic (false) rather than optimistic, the opposite of
// heartbeatPresumedLost's default.
func (w *Worker) reapingIsSafe() bool {
	lastOK := time.Unix(0, w.lastDBContactOK.Load())
	if recency := 2 * (w.heartbeatInterval + w.dbCallDeadline()); time.Since(lastOK) > recency {
		return false
	}
	lastTrouble := time.Unix(0, w.lastDBTrouble.Load())
	return time.Since(lastTrouble) >= w.reclaimAfter()
}

// dbCallDeadline bounds a single heartbeat, idle ping, or reaper database
// round trip. See dbCallDeadlineFor for the arithmetic and why it must not
// grow independently of heartbeatInterval.
func (w *Worker) dbCallDeadline() time.Duration {
	return dbCallDeadlineFor(w.heartbeatInterval)
}

// dbCallDeadlineFor is dbCallDeadline's arithmetic, as a function of its one
// input -- split out for the same reason reclaimWindow is: startup
// validation needs it before any Worker exists, and a second copy of
// `heartbeat / 2` somewhere else is a second source of truth nothing would
// notice diverging.
//
// WHY THIS HAS TO EXIST AT ALL, not just recordDBTrouble/reapingIsSafe. A
// call issued with no deadline can be in flight from BEFORE a stall began,
// and a stall that merely delays a connection (rather than severing it)
// lets that call return SUCCESS the moment the database responds -- which,
// per ReapStaleInstances' own predicate, is exactly when a heartbeat_at
// written before the stall looks old enough to reclaim. reapingIsSafe
// cannot protect against a call that was already past its own gate check
// before the stall was detectable. Bounding the call is what turns "hangs
// silently for the whole stall, then succeeds" into "fails partway through,
// repeatedly, keeping lastDBTrouble current until the stall genuinely
// clears" -- see cleat#2005's issue body for the reproduction this closes.
//
// dbCallDeadlineFloor is the minimum value dbCallDeadlineFor ever returns
// (cleat-review's GAP1, third round on cleat#2005). This used to have no
// independent floor at all, on the theory that any value keeps
// reclaimWindow's and validateReclaimTimeout's derivations consistent with
// each other because both key off this function -- true, but beside the
// point. Below --heartbeat 4s, plain hb/2 shrinks past what a real driver's
// own ordinary latency needs (lib/pq and go-mssqldb's own internal timeouts
// run several seconds under normal conditions -- see cleat#2005's issue
// body), so at --heartbeat 1s a perfectly healthy round trip could exceed a
// 500ms deadline and get recorded as DB trouble.
//
// A PACKAGE-LEVEL VAR, NOT A CONST, and this is the one place in this file
// that bends the "no test hooks in production code" instinct. Every
// timing-based test in reaper_recovery_grace_period_test.go runs at
// millisecond-scale heartbeat intervals specifically so it completes in
// milliseconds rather than tens of seconds -- a real 2s floor would make
// dbCallDeadlineFor(200ms) return 2s instead of 100ms, silently turning
// every one of those tests' timing assumptions to nonsense (and, in two
// cases, into a hung-call test that never actually gets cut off within its
// own 2s wait). Production code never assigns to this; tests that need the
// pre-floor arithmetic call withDBCallDeadlineFloor to substitute a smaller
// one for their own duration, restored via t.Cleanup. Never overridden by a
// test that is actually testing the floor itself.
var dbCallDeadlineFloor = 2 * time.Second

func dbCallDeadlineFor(heartbeat time.Duration) time.Duration {
	if d := heartbeat / 2; d > dbCallDeadlineFloor {
		return d
	}
	return dbCallDeadlineFloor
}

// minimumReclaimAfter is THE STATED INVARIANT, in one place, that both
// reclaimWindow's default and validateReclaimTimeout's refusal enforce.
// Third round on cleat#2005: the first version of this file used
// `heartbeat + 2*dbCallDeadlineFor(heartbeat)`, restated separately in each
// of those two call sites, and cleat-review found that undercounted a single
// failed-then-retried heartbeat. Fourth round: cleat-review found the
// THIRD round's own correction -- heartbeat + 3*deadline -- still
// undercounts, by the retry delay itself, and this file's own regression
// test for round 3 could not have caught it, because its mock modeled the
// wrong failure shape. Both are fixed here.
//
// THE INVARIANT: reclaimAfter must be at least
//
//	heartbeat + 3*dbCallDeadlineFor(heartbeat) + heartbeatRetryIntervalFor(heartbeat)
//
// which cleat-review also writes as `2*heartbeat + deadline + retryInterval`
// -- identical once dbCallDeadlineFor(heartbeat) is exactly heartbeat/2 (the
// 2-second floor not binding), but this file keeps the 3*deadline form
// because it is deadline's OWN floor-inclusive value, so a low --heartbeat
// that hits the floor raises this invariant automatically rather than
// silently falling short of it -- the same reason round 3 chose it.
//
// WHAT ROUND 4 FOUND, AND WHY ROUND 3's OWN TEST MISSED IT. Round 3's doc
// comment (and its regression test's mock) assumed a call that fails during
// a stall does so "using its full deadline" -- i.e. that dbCallDeadlineFor
// bounds how long a FAILING call can take to return. That is true for a
// slow-but-reachable server, where the context deadline can carry a real
// cancellation to a server that is still listening. It is FALSE for a
// genuine network-level stall -- exactly what a docker-pause reproduction,
// and a real outage, are -- because lib/pq's context cancellation for
// Exec/Query sends an actual PostgreSQL CancelRequest over a NEW
// connection, and that connection cannot complete either while the server
// is unreachable. Measured directly against a real Postgres container,
// `docker pause`d mid-call, on both ExecContext (matching
// HeartbeatBatchFenced's own call shape) and QueryRowContext: a call given
// a 2-second context deadline did not return until the pause was lifted --
// 11.7s later, not 2s -- with the context error delivered only once the
// connection could finally act on it. THE CALL'S OWN DURATION IS BOUNDED BY
// THE STALL, NOT BY dbCallDeadlineFor. A client-side deadline cannot cut off
// a call that has nothing left alive on the other end to cancel.
//
// So the holder-side race has three terms, not two:
//
//   - up to `heartbeat`, waiting for the next scheduled attempt after the
//     last successful write;
//   - up to `heartbeat` AGAIN for that attempt's own duration, once it is
//     caught by a stall shorter than one heartbeat interval -- not
//     `deadline`, because (see above) the call cannot return faster than
//     the stall itself clears;
//   - `heartbeatRetryIntervalFor(heartbeat)`, the wait before the retry is
//     even ISSUED once the failed call finally returns -- previously
//     missing from this invariant entirely;
//   - plus `deadline` once more, as the retry's own worst-case latency
//     (this one legitimately bounded, since the retry runs against a
//     healthy connection).
//
// That is `2*heartbeat + deadline + retryInterval`, i.e. this function's
// `heartbeat + 3*deadline + retryInterval` in its floor-safe form.
//
// MEASURED: reproduced with two real Workers running their real
// heartbeatLoop and a mock whose stall blocks the call until explicitly
// released -- IGNORING its context, matching the real-Postgres measurement
// above, not racing ctx.Done() the way round 3's own mock did -- at
// heartbeat=200ms (deadline=100ms unfloored, retryInterval=200ms): a 95ms
// round trip caught by a 190ms stall does not return until the stall
// clears, then retries after a further 200ms wait, landing around 635ms
// after the last successful write. That is safe under this round's 700ms
// (now 1700ms with reclaimSlack, see below) invariant and NOT safe under
// round 3's own 500ms one -- see
// TestASingleFailedHeartbeatRetryCanOutlastTheOldReclaimInvariantButNotTheNewOne
// in reaper_recovery_grace_period_test.go.
//
// ROUND 5: THE BOUND ABOVE HAS ZERO SLACK, AND THAT IS ITSELF THE DEFECT.
// heartbeat + 3*deadline + retryInterval is not a bound WITH margin on the
// modeled worst case -- it IS the modeled worst case, exactly, whenever
// dbCallDeadlineFor's floor does not bind (deadline == heartbeat/2, true
// for every heartbeat >= 4s, including the 5s default): substituting
// d = hb/2 into `hb + 3d + r` gives `2.5*hb + r`, which is exactly
// `2*heartbeat + deadline + retryInterval`, the derivation's own total.
// Algebra, not measurement -- reproduce with substitution.
//
// A model with no margin is only as good as its inputs, and one input was
// wrong: the retry's own latency was modeled as `deadline`, its worst-case
// QUERY execution time, but the retry can also need a NEW CONNECTION. On
// SQL Server this is not a corner case, it is documented driver behaviour --
// github.com/microsoft/go-mssqldb's token.go, on the same cancel-drain path
// this file's stall model already exercises: "If the drain fails for any
// reason (timeout, I/O error, or context cancellation), the connection is
// marked bad via checkBadConn" -- and checkBadConn's own doc says a bad
// connection is "dropped from the connection pool rather than reused."
// A genuine stall is exactly a case where the drain fails (nothing is
// answering), so the failed call's connection is discarded and the RETRY
// dials, TLS-handshakes and logs in fresh -- none of which `deadline`
// represents, because `deadline` bounds a query's execution, not a
// connection's setup. Confirmed by reading that source directly, not
// assumed from the symptom.
//
// So the invariant needs a term for what it does not model at all, not a
// bigger version of a term that already accounts for something else.
// reclaimSlack is that term: fixed, independent of heartbeat, and named for
// what it absorbs (a reconnect, the retry's own initial round trip, and
// ordinary Timer/scheduler lateness) rather than folded silently into
// dbCallDeadline or retryInterval where a future reader would have to
// re-derive why it is there.
//
// Changed the default --reclaim-timeout from ~13.5s (round 4) to ~14.5s at
// the default --heartbeat (5s: 5 + 3*2.5 + min(5, 1) + 1) -- was a wider
// window before a genuinely dead worker's run is reclaimed, not a behaviour
// change anyone had to opt into. ROUND 6 below changes this again,
// substantially.
//
// ROUND 6 (cleat#3258): EVERYTHING ABOVE MODELS A STALL D NO LONGER THAN
// heartbeat, AND SAYS SO NOWHERE. Round 5's own "zero slack" finding was
// about margin AT that implicit D=heartbeat boundary; it did not ask
// whether a real stall can exceed it. cleat#3254's multi-attempt sweep
// (reaper_recovery_gate_multi_attempt_sweep_test.go) found it can: for
// postgres, where lib/pq ignores ctx cancellation under a genuine stall so
// a caught call always blocks for exactly the stall's own length D,
// recovery(D) = heartbeat + D + retryInterval + deadline is EXACTLY the
// model above plus (D - heartbeat) -- strictly increasing, no ceiling, safe
// only up to D <= heartbeat + reclaimSlack and unsafe for every larger D
// with no return to safety. Two real docker-pause reproductions already in
// this file's own history exceed that boundary at the default heartbeat:
// 25s (probeBoundedCall's doc, cleat#2007) and 11.7s (this function's own
// round-4 doc above). Owner decision on cleat#3258, verbatim "3a": treat
// this as live and fix the formula, not just document the limitation.
//
// WHAT "FIX" CAN MEAN, AND WHAT IT CANNOT. No finite reclaimAfter can be
// safe for an unboundedly long D -- a worker stalled for an hour is, at
// some point, indistinguishable from a dead one, and something has to
// reclaim it eventually. "Fix the formula" means widen the stall length
// this invariant is DELIBERATELY SIZED to tolerate, from the old implicit
// (and un-stated) D<=heartbeat to an explicit, named, chosen target --
// not make it infinite, which is impossible by construction.
//
// maxTolerableStall (below) is that target: 30s, chosen with margin over
// the larger of the two real measured stalls (25s) -- a real network
// partition or DB failover has its own duration, set by infrastructure,
// not by --heartbeat (cleat#3258's own framing), so this is a fixed
// constant, not scaled with heartbeat the way the old D<=heartbeat
// assumption implicitly was.
//
// THE GENERALISED DERIVATION, covering all three driver shapes at once, not
// just postgres's closed form. simulateRecovery's own loop (the sweep
// test) tracks two running totals in the SAME clock: `offset` (wall-clock
// elapsed since the stall began) and `remaining := D - offset` (how much of
// the stall is still left). The loop exits the first tick `remaining` drops
// to zero or below, i.e. the first tick `offset` reaches D. Each round's
// `offset` increment is bounded above by one round's own worst-case
// wall-clock cost -- for mssql, the worst of the three driver shapes,
// that's `deadline + mssqlDrainSlack` (the capped, cancel-drain-bound call
// duration) + `reconnect` (every failed attempt after the first pays a
// fresh dial, not just the first retry) + `retryInterval` -- so `offset`
// can OVERSHOOT D by at most that one round's cost, regardless of how many
// rounds the stall spans. (This is also why the bound does not get worse
// as D grows: the overshoot is capped by a single round's cost, not
// multiplied by the round count, because `remaining` and `offset` are
// measured on the SAME clock throughout.) Bounding that worst single-round
// overshoot by reclaimSlack (its existing, documented role: the budget for
// "a reconnect, the retry's own initial round trip, and ordinary
// Timer/scheduler lateness" -- round 5's own words, unchanged here) gives,
// for recovery(D) across all three modes:
//
//	recovery(D) <= heartbeat + D + 2*dbCallDeadlineFor(heartbeat) + mssqlDrainSlack + heartbeatRetryIntervalFor(heartbeat) + reclaimSlack
//
// (`2*deadline` is two SEPARATE terms folded into one coefficient: one
// `deadline` from the overshoot round's own capped call duration, the
// other from the final, ordinary, post-stall call's worst-case latency --
// round 4's T4 term, unchanged in role, now summed with the first rather
// than written as its own line). Substituting D = maxTolerableStall
// gives this function's new return value -- safe for EVERY D in
// [0, maxTolerableStall], not merely a swept grid, because the overshoot
// argument above holds for any D, not just discrete sample points.
//
// WHERE THIS STOPS COVERING, AND WHY THAT IS A DELIBERATE, STATED LIMIT
// RATHER THAN A SILENT ONE: maxTolerableStall is fixed at 30s regardless of
// heartbeat, so at a heartbeat large enough that 2*heartbeat alone exceeds
// 30s (30s and above, i.e. the sweep test's own "large" scale), a stall
// longer than maxTolerableStall but still within [heartbeat, 2*heartbeat]
// remains unsafe under this fix -- expected, and the reason
// reaper_recovery_gate_multi_attempt_sweep_test.go's pinned unsafe counts
// drop substantially rather than to zero. Re-derive both pinned counts with
// that file's own command before trusting either literal.
//
// Changes the default --reclaim-timeout from ~14.5s to ~47s at the default
// --heartbeat (5s: 5 + 30 + 2*2.5 + 5 + min(5,1) + 1). Every doc comment
// elsewhere in this file, worker_membership.go and config.go that cites the
// old ~14.5s figure or a value derived from it was re-derived and updated
// in the same change that introduced this comment (cleat#3258) -- if you
// find one that still says 14.5s, it was missed, not deliberately left.
func minimumReclaimAfter(heartbeat time.Duration) time.Duration {
	deadline := dbCallDeadlineFor(heartbeat)
	return heartbeat + maxTolerableStall + 2*deadline + mssqlDrainSlack + heartbeatRetryIntervalFor(heartbeat) + reclaimSlack
}

// durableCallClientTimeout is the floor every HTTP client on the durable-call
// path must use (cleat#3279). Four call sites in this file build a per-call
// client for a request a workflow step is blocked on -- forwardToService,
// ResolveCall, ReplayUnderOriginalKey, handleHTTPFetch -- and each one used to
// hardcode `Timeout: 30 * time.Second`, independently of minimumReclaimAfter.
// ROUND 6 (cleat#3258) widened minimumReclaimAfter well past 30s (47s at the
// default heartbeat, and every heartbeat above 1s today, since
// maxTolerableStall alone is 30s), so a legitimately slow call now fails at
// the CLIENT, before the system's own reclaim logic -- the thing that
// actually governs this window -- is ever consulted. The failure is silent
// about which layer killed it: a transient-error, not a clean "reclaimed."
//
// EQUAL TO minimumReclaimAfter, NOT LARGER. minimumReclaimAfter already IS
// this system's own definition of "how long a stall of this shape is
// tolerated before the holder is considered dead" -- padding the client
// beyond it would not make a call more likely to legitimately succeed, only
// delay the point at which a resource (a goroutine, a connection) is finally
// released on a workflow that is going to fail or be reclaimed either way.
// A client bound below this value silently reopens the exact gap ROUND 6
// widened past; TestDurableCallClientsDeriveTheirTimeoutFromTheReclaimWindow
// (service_caller_errors_test.go) is the guard against that regression.
//
// NOT EVERY 30s SITE IN THIS FILE NEEDS THIS. askHolder (the reaper's own
// veto call, cleat#2196) is part of the reclaim window's MECHANISM, not a
// client that must survive it -- see its own doc comment for why a longer
// timeout there would be the wrong direction entirely.
func durableCallClientTimeout(heartbeat time.Duration) time.Duration {
	return minimumReclaimAfter(heartbeat)
}

// maxTolerableStall is the longest single database/network stall
// minimumReclaimAfter is deliberately sized to let a worker recover from
// before being reclaimed as dead -- see that function's ROUND 6 doc for the
// full derivation and why this number, not a formula, is what cleat#3258's
// "fix the formula" meant. Fixed, not scaled with heartbeat: a real
// infrastructure stall's length does not depend on an operator's
// --heartbeat choice.
//
// A PACKAGE-LEVEL VAR, NOT A CONST, for the same reason dbCallDeadlineFloor
// (above) is: ROUND 6 added this and mssqlDrainSlack below as FIXED
// additions to minimumReclaimAfter, so every millisecond-scale timing test
// in reaper_recovery_grace_period_test.go that used to discriminate between
// small invariant values (700ms vs 1700ms, checked at a 600-800ms
// real-wall-clock checkpoint) now computes a live reclaimTimeout around
// 36.6s instead -- the checkpoint is never reached, so `age >= reclaimTimeout`
// can never go true and the test passes unconditionally regardless of
// whether the formula is correct. cleat-review caught this on cleat#3258
// (gaps #2 and, independently re-derived here, a third uncaught instance:
// TestAReconnectBeforeTheRetryBreaksTheZeroSlackInvariantButNotWithReclaimSlack
// stays green even with reclaimSlack removed from minimumReclaimAfter
// entirely -- confirmed by falsifying it directly). Tests that need the
// pre-ROUND-6 magnitude call withMaxTolerableStallAndMssqlDrainSlack to
// substitute smaller values for their own duration, restored via
// t.Cleanup -- never overridden by a test that is actually testing
// maxTolerableStall or mssqlDrainSlack themselves (that is what
// reaper_recovery_gate_multi_attempt_sweep_test.go's pinned constants are
// for).
var maxTolerableStall = 30 * time.Second

// mssqlDrainSlack mirrors reaper_recovery_gate_multi_attempt_sweep_test.go's
// own local constant of the same name and value -- go-mssqldb's
// cancel-drain path (see minimumReclaimAfter's doc, round 5, for the
// citation), promoted from test-only to production here because ROUND 6
// needs it in the live formula, not only in the simulation that
// characterizes it. A package-level var, not a const -- see
// maxTolerableStall's doc immediately above for why.
var mssqlDrainSlack = 5 * time.Second

// reclaimSlack is fixed headroom on top of minimumReclaimAfter's modeled
// worst case, added in round 5 on cleat#2005 because that model has ZERO
// margin at heartbeat >= 4s (see minimumReclaimAfter's doc) and does not
// account for a reconnect before the retry -- real on SQL Server, where a
// cancelled call whose drain also fails (a genuine stall) marks the
// connection bad, so the retry pays a fresh dial, TLS handshake and login
// that dbCallDeadlineFor was never meant to cover. Deliberately a constant,
// not a function of heartbeat: it is not modeling a heartbeat-scaled
// quantity, it is covering everything the model leaves out. ROUND 6
// (cleat#3258) reuses this exact constant, unchanged, as the same budget
// for the overshoot round's reconnect cost in the generalised D-bound --
// see minimumReclaimAfter's doc.
//
// A package-level var, not a const, for the same reason maxTolerableStall
// and mssqlDrainSlack are (see that doc). Round 5 (cleat#2005) landed this
// as a FIXED 1s addition, which already dwarfs
// TestASingleFailedHeartbeatRetryCanOutlastTheOldReclaimInvariantButNotTheNewOne's
// own 600ms real-wall-clock checkpoint -- independently re-derived while
// fixing cleat#3258's round-6 vacuity: that test has been silently
// vacuous since ROUND 5 added this constant, a full round before ROUND 6's
// own (separate) vacuity. Zeroed only by that one test, which predates
// this constant and is not testing it; left real everywhere else,
// including TestAReconnectBeforeTheRetryBreaksTheZeroSlackInvariantButNotWithReclaimSlack,
// which exists specifically to test that this constant is present.
var reclaimSlack = 1 * time.Second

// ---------------------------------------------------------------------------
// Suspected database stall detection (cleat#2006)
// ---------------------------------------------------------------------------
//
// #2166 (minimumReclaimAfter, reapingIsSafe) covers a worker that itself
// observed database trouble. This covers the complementary gap: the reaper
// had contact (its own reads succeed), but heartbeat WRITES were silenced
// fleet-wide -- a paused volume that reads survive but writes stall on, or a
// failover only some workers saw. Every running row ages past reclaimAfter()
// at once, and whichever worker's reaper reaches the database first after
// recovery reclaims runs that are still alive, including its own.
//
// THE RAMP HOLE, AND WHY DETECTION USES A SHORTER THRESHOLD THAN RECLAIM
// ELIGIBILITY. A first version of this gated the "is this a stall" ratio on
// the SAME threshold ReapStaleInstances reclaims at (reclaimAfter, R). That
// is wrong: each worker's own last-good heartbeat, right before a stall
// begins, lands anywhere in its own current cycle -- up to
// missedBeatThreshold's own width -- so individual rows cross R STAGGERED
// over that same window, not all at once. For a whole-fleet stall lasting
// somewhat less than R, only a minority of rows are already R-stale at any
// single tick; the ratio never reads as "nearly everyone", and each row gets
// reclaimed the instant it individually crosses R -- precisely the harm this
// file exists to prevent, arriving through the detector's own blind spot.
//
// So DETECTION uses a much shorter threshold -- "has this row missed at
// least one expected heartbeat" -- and RECLAIM ELIGIBILITY stays exactly
// where it already was (R, via reclaimAfter()). The two are deliberately
// different questions answered by different thresholds.
const missedBeatSlack = 1 * time.Second

// missedBeatThreshold is the DETECTION threshold: how stale a row has to be
// before it counts as "missed at least one heartbeat", not "eligible to
// reclaim". heartbeat + dbCallDeadlineFor(heartbeat) is the width a single
// worker's own write cycle can legitimately span (a call caught right at
// its own deadline), plus missedBeatSlack for the same reason reclaimSlack
// exists on minimumReclaimAfter -- ordinary scheduling and round-trip
// latency the model does not itemize. 8.5s at the 5s default.
func missedBeatThreshold(heartbeat time.Duration) time.Duration {
	return heartbeat + dbCallDeadlineFor(heartbeat) + missedBeatSlack
}

// suspectedDBStall implements #2006's proposal, on the criterion
// cleat-review substituted for the original fraction+spread one
// (2026-09-24): a stall is suspected when NOT EVEN ONE running row in
// scope has a heartbeat newer than missedBeatThreshold -- shape.
// NoRecentHeartbeat, computed server-side -- across more than one worker.
//
// WHAT THIS REPLACED, AND WHY. The original test was
// `fraction > 0.80 && distinctAssignedTo > 1 && spread <= missedBeatThreshold`,
// against the MissedBeat population. It had a residual false-negative at
// its own boundary: 5 workers, the 4 oldest rows already past
// missedBeatThreshold and the 5th (freshest) not quite there yet, is
// 4/5 = 80% -- and 80% is not > 80%, so a genuine whole-fleet stall one
// worker's phase away from full staleness went undetected. It also
// degraded as the running set aged: one long-dead, never-reclaimed row
// widens MissedBeatOldest..MissedBeatNewest without bound, eventually
// exceeding the spread gate on its own regardless of what every other row
// is doing.
//
// NoRecentHeartbeat has neither problem: it doesn't average or compare
// against a spread window, it asks the single sharpest form of the
// question this heuristic exists to answer -- has ANYTHING happened,
// anywhere, recently. A single fresh survivor anywhere in scope answers
// "yes" and the whole gate reports false, with no fraction arithmetic
// to sit exactly on a boundary.
//
// A single-worker fleet can never trip this: every running row shares one
// assigned_to, so DistinctAssignedTo > 1 never holds. That is correct, not
// a gap -- if that one worker's own writes are what's failing, its own
// probeBoundedCall failure already calls recordDBTrouble on itself, and
// reapingIsSafe (#2166) already refuses its own reaper on that signal. This
// heuristic exists for the case #2166 cannot see: worker B reclaiming
// worker A's row with no trouble of its own recorded anywhere.
func suspectedDBStall(shape engine.StaleSetShape) bool {
	if shape.Running == 0 {
		return false
	}
	return shape.NoRecentHeartbeat && shape.DistinctAssignedTo > 1
}

// stallSuppressionEpisode tracks one independent instance of the
// suspected-stall suppression decision -- one per shard for a MultiShard
// store, or one for a plain store. Zero value is ready to use.
type stallSuppressionEpisode struct {
	// since is the UnixNano of the tick suspicion FIRST fired for the
	// current episode. Zero means no active episode. Deliberately does not
	// reset merely because one tick briefly sees a fresh heartbeat -- see
	// evaluate's doc -- so a mass-death event with one flickering survivor
	// cannot win a fresh grace period on the strength of a single blip.
	since atomic.Int64
	// alerted marks that the bound-hit warning has already fired for the
	// current episode, so it logs once at the transition rather than on
	// every tick past the bound.
	alerted atomic.Bool
}

// stallSuppressionDecision is what one reaper tick does for one episode.
type stallSuppressionDecision struct {
	// Suppress: true means skip reclaiming entirely this tick for this unit.
	Suppress bool
	// BoundHit: true the tick the suppression bound is first crossed --
	// exactly when an operator alert should fire. False on every other
	// tick, including subsequent ticks where the bound is still exceeded
	// (BoundHit only marks the TRANSITION, Suppress==false covers the rest).
	BoundHit bool
}

// stallProtectionLower and stallProtectionUpper bound how long a
// whole-fleet stall can last and still be fully protected from a wrongful
// reclaim -- cleat-review asked this be documented explicitly with a
// number, on cleat#2006 (2026-09-24), rather than left implicit in the
// arithmetic below.
//
// Lower bound: missedBeatThreshold (detection latency -- how long a stall
// has to run before NoRecentHeartbeat can even become true) plus
// reclaimAfter (the suppression window itself, evaluate's `reclaimAfter`
// argument). At the 5s heartbeat default, 8.5s + 47s = 55.5s (cleat#3258
// ROUND 6 raised reclaimAfter's own default from 14.5s; re-derive with
// `missedBeatThreshold(5*time.Second) + minimumReclaimAfter(5*time.Second)`
// before trusting this number again).
//
// Upper bound: the lower bound plus one full reaper tick interval
// (max(heartbeat, 10s)) -- reapOnce only samples StaleSetShape once per
// tick, so a stall that begins just after a tick fires is not observed,
// and therefore not detected, until nearly a full interval later. At the
// default, 55.5s + 10s = 65.5s.
//
// A stall shorter than the lower bound is always protected; a stall
// longer than the upper bound is never protected (BoundHit fires and
// reclaiming resumes mid-stall); a stall between the two may or may not
// be, depending on tick phase. This does not model reapingIsSafe's own
// grace period (#2166), which covers the reaper's OWN observed trouble
// and runs independently of this suppression.
func stallProtectionLower(heartbeat, reclaimAfter time.Duration) time.Duration {
	return missedBeatThreshold(heartbeat) + reclaimAfter
}

func stallProtectionUpper(heartbeat, reclaimAfter time.Duration) time.Duration {
	return stallProtectionLower(heartbeat, reclaimAfter) + max(heartbeat, 10*time.Second)
}

// evaluate is one reaper tick's decision for one episode. reclaimAfter is
// the caller's current R (minimumReclaimAfter-derived window); the
// suppression bound reuses that same duration rather than a new constant --
// see the doc comment on suspectedDBStall's call site (reapOnce) for why.
//
// WORST-CASE DEAD-RUN RECOVERY. A genuinely dead worker's run, discovered
// mid-episode right as an unrelated fleet-wide stall trips this suppression,
// can wait up to 2*R for the bound to hit -- R for the episode already in
// progress when it happened to start observing the dead row, plus another
// full R because the row's own individual staleness only just crossed the
// gate as the bound was reached, then one more reaper tick (interval,
// floored at 10s) before the next reapOnce actually reclaims it. At the
// heartbeat default this is 2*47s + 10s = 104s (cleat#3258 ROUND 6; was
// 2*14.5s + 10s = 39s) -- worse than the pre-#2006
// R alone, and deliberately so: the alternative is reclaiming a run that is
// still alive, which #2166 exists to prevent.
//
// THE RECOVERY TAIL (cleat-review on cleat#2006, round 2, 2026-09-24). A
// stall does not end for every worker at once: one worker's heartbeat can
// land before its siblings', and the moment it does, shape.NoRecentHeartbeat
// flips false -- suspectedDBStall stops firing -- while the siblings' rows
// are still individually stale and still eligible under reclaimAfter alone.
// Un-suppressing on THAT tick reclaims the siblings on the strength of one
// survivor's heartbeat, which is the exact wrongful reclaim this whole
// mechanism exists to prevent; it is just reached through the un-suspected
// branch instead of the suspected one. So suppression is STICKY: once an
// episode is open, a tick that stops looking suspected but still has
// reclaim-eligible rows (shape.Stale > 0) keeps suppressing on the SAME
// clock, exactly as if it were still suspected. Only true quiescence
// (shape.Stale == 0 -- nothing left that reclaimAfter alone would take)
// resets the episode; a tick with no episode open (since == 0) and nothing
// suspected has nothing to stay suppressed on behalf of, and reclaims
// normally, which is what keeps a genuinely non-suspected stale set (a
// single dead worker, TestReapOnceDoesNotSuppressAHealthyStaleSet)
// unaffected.
//
// A reaper that starts up (or whose episode map is otherwise empty) mid-tail
// -- after the stall was suspected but before this reaper ever observed
// it -- has no episode to be sticky about, and reclaims the still-stale
// laggards as soon as they individually cross reclaimAfter. That window is
// bounded by missedBeatSlack (~1s): the gap between one worker's heartbeat
// landing and the rest following is not itself something this suppression
// models or protects.
func (e *stallSuppressionEpisode) evaluate(shape engine.StaleSetShape, reclaimAfter time.Duration, now time.Time) stallSuppressionDecision {
	suspected := suspectedDBStall(shape)
	if !suspected && shape.Stale == 0 {
		// True quiescence: nothing even reclaim-eligible remains. Reset,
		// so the NEXT suspected episode gets its own full grace period
		// rather than inheriting elapsed time from a stall that already
		// ended.
		e.since.Store(0)
		e.alerted.Store(false)
		return stallSuppressionDecision{}
	}
	if !suspected && e.since.Load() == 0 {
		// Not suspected, and no episode is open to be sticky about --
		// ordinary dead-worker staleness (or the reaper missed the stall
		// entirely, see the recovery-tail doc above). Reclaim normally.
		return stallSuppressionDecision{}
	}
	// Either genuinely suspected this tick, or sticky: an episode is
	// already open and reclaim-eligible rows remain even though this
	// particular tick no longer looks suspected (the recovery tail).
	// Both share the same clock and bound -- a survivor's heartbeat must
	// not buy the laggards a fresh window, and must not cut their existing
	// one short either.
	sinceNano := e.since.Load()
	if sinceNano == 0 {
		e.since.Store(now.UnixNano())
		return stallSuppressionDecision{Suppress: true}
	}
	elapsed := now.Sub(time.Unix(0, sinceNano))
	if elapsed < reclaimAfter {
		return stallSuppressionDecision{Suppress: true}
	}
	// Bound hit: stop suppressing. Deliberately does NOT reset `since` --
	// a persistent stall past the bound must keep losing the benefit of the
	// doubt on every subsequent tick, not earn a fresh window each time.
	firstAlert := !e.alerted.Swap(true)
	return stallSuppressionDecision{Suppress: false, BoundHit: firstAlert}
}

// reapUnit is one independently-processed reap target: a whole store, or
// one shard of a MultiShard one.
type reapUnit struct {
	// name is the shard name for a MultiShard store, "" for a plain one.
	name string
	// tenant is "" for the worker's own tenant and the tenant's id for another
	// tenant's store (cleat#3570).
	tenant string
	store  engine.WorkflowStore
}

// shardLabel is the shard alone, "default" for a plain store. It is what the
// suspected-stall metric is tagged with, and deliberately carries no tenant: a
// tenant id is an unbounded label.
func (u reapUnit) shardLabel() string {
	if u.name == "" {
		return "default"
	}
	return u.name
}

// logLabel is what reapOnce logs: the shard, with the tenant in front when it is
// not the worker's own.
func (u reapUnit) logLabel() string {
	if u.tenant == "" {
		return u.shardLabel()
	}
	return u.tenant + "/" + u.shardLabel()
}

// episodeKey names the unit's cleat#2006 suppression episode. The worker's own
// units keep the bare shard name they have always had.
func (u reapUnit) episodeKey() string {
	if u.tenant == "" {
		return u.name
	}
	return u.tenant + "/" + u.name
}

// reapUnitsOf enumerates what reapOnce processes this tick for one store: the
// worker's own (tenant "") or one tenant's. A MultiShard store (ShardedStore)
// yields one unit per shard, so cleat#2006's suspected-stall suppression -- and
// any per-call failure -- is decided independently per shard: one stalled shard
// must not pause reclaiming on a healthy sibling, and a healthy majority must
// not mask a genuinely stalled minority. A plain store yields exactly one unit.
// A tenant's store from the sharded factory is a ShardedStore scoped to that
// tenant, so it yields one unit per shard like the worker's own.
func (w *Worker) reapUnitsOf(store engine.WorkflowStore, tenant string) []reapUnit {
	ms, ok := store.(engine.MultiShard)
	if !ok {
		return []reapUnit{{tenant: tenant, store: store}}
	}
	names := ms.ShardNames()
	units := make([]reapUnit, 0, len(names))
	for _, name := range names {
		if shard, ok := ms.ShardStore(name); ok {
			units = append(units, reapUnit{name: name, tenant: tenant, store: shard})
		}
	}
	return units
}

// stallEpisodeFor returns the cleat#2006 suppression episode for one reap
// unit, creating it on first use. One episode per unit for the life of the
// Worker, so the "first suspected" clock and the alert-once flag persist
// across ticks -- see stallSuppressionEpisode's doc.
func (w *Worker) stallEpisodeFor(unitName string) *stallSuppressionEpisode {
	v, _ := w.stallEpisodes.LoadOrStore(unitName, &stallSuppressionEpisode{})
	return v.(*stallSuppressionEpisode)
}

// reclaimWindow is reclaimAfter's arithmetic, as a function of its two
// inputs. Split out so that startup advice which has to reason about the
// window -- flushRetryWindowAdvice, before any Worker exists -- computes it
// rather than restating it. A second copy of the same arithmetic somewhere
// else is a second source of truth that nothing would notice diverging.
//
// The 10s floor is a separate, simpler concern from minimumReclaimAfter's
// invariant: a sane minimum wait even at a very low --heartbeat, where the
// invariant itself might compute something smaller. It only ever raises the
// value minimumReclaimAfter already guarantees is safe.
//
// ROUND 6 (cleat#3258): under today's constants this floor cannot bind at
// all. maxTolerableStall (30s) plus mssqlDrainSlack (5s) alone already
// exceed it, so minimumReclaimAfter(heartbeat) is bounded below by roughly
// 40s for every heartbeat, not only large ones -- TestTheRegistryOutlivesTheWindowAReaperCanAskIn
// found this directly (a_holder_that_answers_keeps_its_run_for_one_more_window_test.go)
// when the lease/reclaim-window equality it used to assert at low
// heartbeats stopped holding. Kept rather than removed: it is a backstop
// for a smaller maxTolerableStall or mssqlDrainSlack than today's, not
// dead code to delete just because today's constants never reach it.
func reclaimWindow(reclaimTimeout, heartbeat time.Duration) time.Duration {
	if reclaimTimeout > 0 {
		return reclaimTimeout
	}
	return max(minimumReclaimAfter(heartbeat), 10*time.Second)
}

// minimumHeldReclaimAfter is the floor for --held-reclaim-after, and its default: minimumReclaimAfter without the maxTolerableStall term (cleat#4275). That term is what keeps a
// database stall of up to maxTolerableStall from reclaiming a RUNNING run whose heartbeat the stall delayed, where a false reclaim repeats an effect. A held run is not executing,
// and what ends its hold is a fenced claim check, so it does not need to be paid for; every other term (the heartbeat, a failed-and-retried heartbeat, the reconnect slack) is.
func minimumHeldReclaimAfter(heartbeat time.Duration) time.Duration {
	return minimumReclaimAfter(heartbeat) - maxTolerableStall
}

// heldReclaimWindow is the staleness at which a held run is reclaimed, or 0 for "no fast path": the flag is negative, or the result would not be shorter than the ordinary window
// (a --reclaim-timeout set at or below it, where there is nothing to gain and the held arm would only add a predicate).
func heldReclaimWindow(configured, reclaimTimeout, heartbeat time.Duration) time.Duration {
	if configured < 0 {
		return 0
	}
	d := configured
	if d == 0 {
		d = minimumHeldReclaimAfter(heartbeat)
	}
	if d >= reclaimWindow(reclaimTimeout, heartbeat) {
		return 0
	}
	return d
}

// reapSkipWarnThreshold is how many reaper ticks in a row reapOnce will fail
// to reclaim -- via its grace-period gate, OR via the probe/reclaim call
// itself erroring out -- before escalating to a distinct, harder-to-miss
// warning (see reapOnce and recordReapSkip). Three, not one: a single skip
// right after a real stall is the gate doing exactly its job and is already
// logged at the normal level: this is for the case where it never seems to
// clear.
const reapSkipWarnThreshold = 3

// recordReapSkip increments consecutiveReapSkips and, on the tick that
// reaches reapSkipWarnThreshold, fires the "chronically skipped" alarm once
// per streak. It is the ONLY place that increments the counter, and it is
// called from both places reapOnce can end a tick without reclaiming
// anything for database reasons: the grace-period gate (reapingIsSafe ==
// false) and a probe or reclaim call that itself errors out.
//
// cleat#2193: those two call sites used to disagree about what counted.
// Only the gate branch incremented; the error branch (lastErr != nil) did
// not, and reapOnce reset the counter to 0 the moment reapingIsSafe()
// returned true -- BEFORE the error branch could even run, since the gate
// is checked first. A persistently failing stall probe calls recordDBTrouble
// on every failure, which re-arms the gate for roughly one more tick (the
// grace period is one to two tick intervals wide in practice) -- so the
// sequence became error(reset to 0, untouched) -> gate-skip(1) ->
// error(reset to 0 again, untouched) -> gate-skip(1) -> ... forever, never
// reaching 3. The counter now advances on every tick that fails to
// reclaim for a database reason, and resets to 0 only on a tick that
// actually completes (reapOnce's own success path, after the reclaim loop
// finishes with no error) -- so a probe that never recovers now trips the
// alarm, whichever of the two branches keeps failing.
func (w *Worker) recordReapSkip() int64 {
	skips := w.consecutiveReapSkips.Add(1)
	if skips == reapSkipWarnThreshold {
		// A single skip, or a handful right after a real outage, is the
		// gate (or a transient DB error) working as designed. A STREAK
		// this long is a different thing worth an operator's attention:
		// either the grace period keeps re-arming because the link is
		// chronically slow or unreliable (cleat-review's GAP3), the
		// stall-detection probe or the reclaim call itself is chronically
		// failing (cleat#2193), or something is wrong with this worker's
		// clock or database contact that never clears on its own -- either
		// way, this worker's reaper is not reclaiming anyone's dead work
		// right now, silently, and could stay that way indefinitely
		// without this. Fires once per streak, at the threshold, rather
		// than on every tick past it, so a genuinely long outage does not
		// spam the log once a minute for its duration.
		//
		// WARN, not ERROR, and no escalation beyond the metric below: a
		// genuine probe/reclaim failure already logs at ERROR (or WARN for
		// a recognized connection error) on every tick it happens, via
		// reapOnce's own lastErr branch -- this is a rollup on top of an
		// already-loud per-tick signal, not the primary alert. It exists so
		// a human or a dashboard notices the PATTERN (persistent, not
		// occasional) rather than needing to count log lines; paging
		// policy on cleat_background_loops_total{status="chronically_skipped"}
		// is an operational decision for whoever owns alerting on this
		// metric, not something to hardcode into the worker itself.
		w.logger.WarnContext(w.ctx, "Reaper: skipped its last several ticks in a row -- this worker has not reclaimed a stale run in a while; check its database connectivity",
			"worker_id", w.id, "consecutive_skips", skips)
		w.Metrics.RecordBackgroundLoop(w.ctx, "reaper", "chronically_skipped")
	}
	return skips
}

func (w *Worker) reaperLoop() {
	defer w.wg.Done()
	// Reap stale instances on a configurable interval derived from the
	// heartbeat interval so that the reaper never runs more often than
	// the heartbeat (but at least every 10s).
	interval := max(w.heartbeatInterval, 10*time.Second)
	w.healthTracker.setInterval("reaper", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("reaper").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("reaper")
			w.reapOnce()
		}
	}
}

// ---------------------------------------------------------------------------
// cleat#2196: the reaper's veto channel
// ---------------------------------------------------------------------------
//
// Before reclaiming a stale run, the reaper ASKS the worker named in the row
// whether it still holds it, and takes a "yes, and I am making progress" as a
// veto for one more window. The database stays the only authority on who holds
// a run -- the channel never grants ownership and generation fencing is
// unchanged -- so it buys liveness for a worker whose own path to the database
// is degraded (the one case neither #2166's grace period nor #2006's stall
// shape covers: the database is healthy and exactly one worker is stale), at
// the cost of one extra window before that worker's runs are reclaimed.
//
// Everything here fails toward RECLAIMING. A store without the interface, a
// worker with no shared secret, a holder with no published address, a dial
// error, a timeout, a non-200 -- each is "no veto", and the row is reclaimed
// exactly as it was before any of this existed. Only an explicit, authenticated
// "held: true" from the named holder removes a row from a tick's sweep.

// askerFunc asks one worker whether it still holds one run at one generation.
// A function rather than a direct askInternalHolds call so the split and the
// ask phase are both testable without a live peer -- the tests pass a stub.
type askerFunc func(ctx context.Context, address, runID string, generation int64) bool

// holderQuestion is one row this tick will ask a holder about.
type holderQuestion struct {
	holder  string
	address string
	key     engine.GenerationKey
}

// staleRowsToAsk returns the rows this tick should ASK about, which is
// deliberately a NARROWER set than the sweep covers.
//
// THE TWO-WINDOW SPLIT, and why carrying it needs no state at all. WS-2's
// design on cleat#2009 bounds the veto to one extra reclaim window; this is
// that bound, expressed with nothing persisted:
//
//	normal  = rows stale by >= 1 window   (what the sweep may reclaim)
//	doubled = rows stale by >= 2 windows  (what it reclaims WITHOUT asking)
//	ask     = normal - doubled            (asked; a "held" answer excludes it)
//
// A row vetoed now is in ask on this tick and in doubled on the next, so the
// exclusion lifts by itself one window later -- no per-row bookkeeping to
// expire, leak, or get stuck holding a run forever. A row already past the
// second window is never asked, so no holder, honest or lying, can delay its
// own reclaim past one extra window.
//
// Both reads use the same limit, which is what makes doubled a subset of
// normal rather than merely overlapping it: each takes the OLDEST rows by
// heartbeat_at on its own side of the threshold, and everything older than two
// windows is older than everything in [one, two).
func (w *Worker) staleRowsToAsk(ctx context.Context, reaper engine.StaleHolderReaper, staleTimeout time.Duration) ([]engine.StaleHold, error) {
	normal, err := reaper.ListStaleHolders(ctx, staleTimeout, w.maxReclaimPerTick)
	if err != nil {
		return nil, err
	}
	if len(normal) == 0 {
		return nil, nil
	}
	doubled, err := reaper.ListStaleHolders(ctx, 2*staleTimeout, w.maxReclaimPerTick)
	if err != nil {
		return nil, err
	}
	past := make(map[engine.GenerationKey]struct{}, len(doubled))
	for _, h := range doubled {
		past[h.Key] = struct{}{}
	}
	ask := make([]engine.StaleHold, 0, len(normal))
	for _, h := range normal {
		if _, ok := past[h.Key]; !ok {
			ask = append(ask, h)
		}
	}
	return ask, nil
}

// registryAddresses returns worker_id -> the address that worker published, in
// ONE registry read rather than one per holder.
//
// THE WINDOW IS workerRegistryRetention, NOT THE MEMBERSHIP LEASE, and that is
// load-bearing rather than tidy: the holders this exists to resolve are exactly
// the ones whose heartbeats have stopped, so under the lease (10s at the
// default heartbeat) they are ALREADY SWEPT while their runs remain askable
// until two reclaim windows (29s). Reading with the lease would return an empty
// map for every holder worth asking -- see workerRegistryRetention for the
// arithmetic, and for why the sweep had to be widened to match.
func (w *Worker) registryAddresses(ctx context.Context) (map[string]string, error) {
	if w.workerRegistry == nil {
		return nil, nil
	}
	live, err := w.workerRegistry.ListLive(ctx, workerRegistryRetention(w.heartbeatInterval, w.reclaimAfter()))
	if err != nil {
		return nil, err
	}
	byID := make(map[string]string, len(live))
	for _, r := range live {
		if r.Address != "" {
			byID[r.WorkerID] = r.Address
		}
	}
	return byID, nil
}

// holderQuestions pairs each row to ask about with the address of the worker
// holding it. Takes the address map rather than reading the registry itself, so
// the pairing is testable without a database.
//
// A row whose holder published no address is dropped rather than asked
// anywhere: this worker predates --worker-service-name, runs outside
// Kubernetes, is in a deployment whose headless Service does not select it, or
// has aged out of the registry. Told apart from an unreachable holder in no way
// that matters -- both are "no veto, reclaim proceeds", the pre-#2196
// behaviour.
func (w *Worker) holderQuestions(rows []engine.StaleHold, addresses map[string]string) []holderQuestion {
	out := make([]holderQuestion, 0, len(rows))
	for _, h := range rows {
		address := addresses[h.AssignedTo]
		if address == "" {
			continue
		}
		out = append(out, holderQuestion{holder: h.AssignedTo, address: address, key: h.Key})
	}
	return out
}

// askHolders asks each holder whether it still holds the runs it was named for,
// and returns the (run, generation) pairs a live holder vetoed.
//
// ONE BOUNDED PHASE, one goroutine per HOLDER rather than per row: a worker
// holding several stale runs is asked about them in sequence, so a single
// unhealthy holder cannot fan out into a burst of connections, while distinct
// holders are asked concurrently so a tick's total wait stays near one timeout
// instead of growing with the number of stale workers.
//
// An ask that does not answer inside the budget is NO VETO, and its row is
// reclaimed -- which is the pre-#2196 behaviour, and precisely what the
// acceptance criterion asks of a killed worker ("a worker that is killed loses
// them within the normal window"). Nothing here can block a reclaim.
//
// WHAT IT COSTS A TICK. One dbCallDeadline for the whole phase, whatever the
// number of holders, so at the defaults the reaper's worst case is three such
// phases (list, ask, reclaim, ~2.5s each) inside a 10s tick interval -- asking
// cannot push the reaper past its own cadence.
func (w *Worker) askHolders(ctx context.Context, questions []holderQuestion, ask askerFunc) []engine.GenerationKey {
	if len(questions) == 0 {
		return nil
	}
	byHolder := make(map[string][]engine.GenerationKey, len(questions))
	addresses := make(map[string]string, len(questions))
	for _, q := range questions {
		byHolder[q.holder] = append(byHolder[q.holder], q.key)
		addresses[q.holder] = q.address
	}

	askCtx, cancel := context.WithTimeout(ctx, w.dbCallDeadline())
	defer cancel()

	var mu sync.Mutex
	var vetoed []engine.GenerationKey
	var wg sync.WaitGroup
	for holder, keys := range byHolder {
		wg.Add(1)
		go func(holder string, keys []engine.GenerationKey) {
			defer wg.Done()
			defer recoverBackgroundGoroutine(w.logger, w.id, "reaper-ask-holder")
			address := addresses[holder]
			var held []engine.GenerationKey
			for _, k := range keys {
				if askCtx.Err() != nil {
					// Budget spent: the remaining rows are "no veto", which is
					// the safe direction -- they get reclaimed.
					break
				}
				if ask(askCtx, address, k.WorkflowID, k.Generation) {
					held = append(held, k)
				}
			}
			if len(held) == 0 {
				return
			}
			mu.Lock()
			vetoed = append(vetoed, held...)
			mu.Unlock()
			w.logger.InfoContext(w.ctx, "Reaper: a holder vetoed reclaim of its run for one more window",
				"worker_id", w.id, "holder", holder, "held", len(held))
		}(holder, keys)
	}
	wg.Wait()
	return vetoed
}

// askHolder is the production askerFunc: one authenticated GET to the holder's
// --internal-addr listener. askInternalHolds already collapses every failure to
// held=false, and the error it returns is nil by construction; it is dropped
// here as well so no future caller can mistake "could not ask" for "must not
// reclaim".
//
// ONE CLIENT PER ASK, AND EGRESS-GUARDED -- not the stock client this started
// as. A worker address is a cluster-internal name, so it is RFC1918 by
// construction; the absolute floor would refuse it, and the tree-wide guard
// (plugins/every_plugin_routes_its_egress_through_the_guard_test.go) requires
// every http.Client here to carry an explicit Transport rather than the
// default, so an unguarded one is a build failure as well as a denied dial.
//
// The grant is the host being dialled and nothing else, which is the
// OPERATOR-named side of that guard's line: the address comes from
// --worker-service-name, never from a guest. A pooled client could not carry a
// per-host exempt set, so this is built per ask -- the same shape, and the same
// reason, as forwardToService's client. See service_egress.go.
func (w *Worker) askHolder(ctx context.Context, address, runID string, generation int64) bool {
	client := &http.Client{
		// A backstop only, NOT derived from minimumReclaimAfter -- see
		// durableCallClientTimeout's doc comment on why this site is the
		// opposite direction from the other four: a longer timeout here would
		// make the reaper wait longer before concluding a holder is gone,
		// which is backwards for the window's own mechanism. The ask phase's
		// own context (askHolders) is the real bound, at one dbCallDeadline
		// for every holder together -- askHolders wraps ctx in exactly that
		// (context.WithTimeout(ctx, w.dbCallDeadline())), so this backstop
		// only has to outlast THAT, not minimumReclaimAfter.
		//
		// cleat#3279: a bare 30s literal here was WRONG, independent of
		// ROUND 6's window widening -- dbCallDeadlineFor(heartbeat) is
		// heartbeat/2 with a 2s floor, and the largest --heartbeat
		// validateHeartbeat allows (150s, exclusive) makes it ~75s, past this
		// backstop's old 30s. At any --heartbeat above ~60s the "backstop
		// only" claim above was already false: THIS Timeout, not askCtx's,
		// would have fired first. 2x keeps the backstop strictly above
		// askCtx's own deadline at every valid heartbeat, by construction,
		// rather than by a literal nobody will remember to re-check against
		// validateHeartbeat's ceiling.
		Timeout:   2 * w.dbCallDeadline(),
		Transport: &http.Transport{DialContext: w.serviceEgressGuard(ctx, "http://"+address).DialContext},
	}
	held, _ := askInternalHolds(ctx, client, address, w.internalAuthSecret, runID, generation)
	return held
}

// reapUnitOnce performs one reap unit's sweep for this tick, consulting the
// veto channel when both the store and this worker's configuration support it.
//
// A store that does not implement StaleHolderReaper, or a worker with no
// CLEAT_INTERNAL_AUTH_KEY, gets exactly the unconditional ReapStaleInstances
// every worker ran before the channel existed -- the channel is additive and a
// deployment that never opted in is bit-for-bit unchanged.
//
// The two database phases are wrapped in probeBoundedCall; the asks BETWEEN
// them are not, and that separation is the point. An ask is HTTP to another
// worker, and folding it into the database-reachability probe would report a
// slow peer as this worker's DATABASE being unreachable -- the one reading that
// must not happen here, since the premise of the whole channel is that the
// database is healthy and one worker is not.
//
// WHAT A TICK COSTS WITH THE CHANNEL ON. One extra indexed SELECT against each
// unit (ListStaleHolders) before the reclaim that would otherwise be the tick's
// only statement. Nothing else: when there is nothing stale -- the ordinary
// tick -- the second listing, the registry read and the asks are all skipped.
// A unit of another tenant that reapStore finds idle (cleat#5390) never reaches
// this function, so it costs none of the above.
func (w *Worker) reapUnitOnce(unit reapUnit, staleTimeout time.Duration) (int, error) {
	reaper, ok := unit.store.(engine.StaleHolderReaper)
	if !ok || w.internalAuthSecret == "" {
		var n int
		err := w.probeBoundedCall(func(reapCtx context.Context) error {
			var err error
			n, err = unit.store.ReapStaleInstances(w.withHeldReclaim(reapCtx), staleTimeout, w.maxReclaimPerTick)
			return err
		})
		return n, err
	}

	var rows []engine.StaleHold
	var addresses map[string]string
	err := w.probeBoundedCall(func(reapCtx context.Context) error {
		var e error
		rows, e = w.staleRowsToAsk(w.withHeldReclaim(reapCtx), reaper, staleTimeout)
		if e != nil || len(rows) == 0 {
			// Nothing to ask about -- the ordinary tick, and the one the
			// registry read below would otherwise charge for.
			return e
		}
		addresses, e = w.registryAddresses(reapCtx)
		return e
	})
	if err != nil {
		// The listing and the address read are this worker's OWN database
		// reads, so a failure is a failure of the reclaim attempt and is treated
		// as one -- skip this unit this tick rather than reclaim unasked. Same
		// choice, and same reasoning, as the suspected-stall probe's FAIL
		// CLOSED: the tick a read like this is most likely to fail on is the one
		// where reclaiming blind would take a live worker's run, and
		// recordDBTrouble (from probeBoundedCall) still covers the failure.
		return 0, err
	}

	exclude := w.askHolders(w.ctx, w.holderQuestions(rows, addresses), w.askHolder)

	var n int
	err = w.probeBoundedCall(func(reapCtx context.Context) error {
		var err error
		n, err = reaper.ReapStaleInstancesExcept(w.withHeldReclaim(reapCtx), staleTimeout, w.maxReclaimPerTick, exclude)
		return err
	})
	return n, err
}

// reapStore is one reap pass over one tenant's store: one unit per shard for a
// MultiShard store, or one plain unit -- see reapUnitsOf's doc. tenant is "" for the
// worker's own store and the tenant's id for another tenant's (cleat#3570).
//
// Units are processed independently: cleat#2006's suspected-stall suppression,
// and any failure, on one unit must not affect a healthy sibling's reclaim this
// tick. It returns how many runs it reclaimed, whether ANY unit was suppressed
// this tick (suspected stall, its sticky continuation, or a probe that failed
// closed), whether the whole store was idle, and the last unit failure. It
// decides nothing about what a failure means for the worker: that is the
// caller's, because a failure on the worker's own store is evidence about the
// worker's database contact and a failure on one tenant's store is not.
//
// IDLE (cleat#5390) is true only for ANOTHER tenant's store (tenant != "") in
// which every unit seen this tick read a shape saying NothingToSweep. For such a
// unit this skips reapUnitOnce -- the shape read is the whole of that unit's
// cost this tick -- and the caller uses the same verdict to skip the tenant's
// defer-phase sweep. The shape is still read and still fed to the stall
// episode, so cleat#2006's state is exactly what it was. A shape error, a
// suppression, a store with no DBStallDetector, or a shape that does not claim
// NothingToSweep (the zero value, which is what MySQL and every test double
// return) leaves the unit not idle and every statement runs as before. The own
// store (tenant == "") is never marked idle: its pass is this worker's
// database-contact evidence, and it is one tenant.
//
// WHY SKIPPING IS SAFE. NothingToSweep says the scope held no running row and
// no pending_terminal_status row at the shape's snapshot, and the skipped
// statements change only such rows (when stale, or when their deadline has
// passed). What the skip changes is WHEN the decision snapshot is taken: one
// shape transaction -- milliseconds -- earlier than the reap's own would have
// been. The reap was already a separate transaction after the shape, with the
// same race against a row that commits in the gap, and a row that lands in the
// gap is seen by the next tick's shape, one reaper interval later. So the
// interval bound is unchanged. It is not argued from the new row's heartbeat
// being fresh: a claim transaction that began long before the shape and
// committed just after it can carry an old now(), and that case is left to the
// holder's next heartbeat where today's reap could have reclaimed a live run.
func (w *Worker) reapStore(store engine.WorkflowStore, tenant string, staleTimeout, missedBeat time.Duration) (int, bool, bool, error) {
	var lastErr error
	var reaped int
	var anySuppressed bool
	units := w.reapUnitsOf(store, tenant)
	idleUnits := 0
	for _, unit := range units {
		suppressed := false
		idle := false
		if detector, ok := unit.store.(engine.DBStallDetector); ok {
			var shape engine.StaleSetShape
			shapeErr := w.probeBoundedCall(func(reapCtx context.Context) error {
				var err error
				shape, err = detector.StaleSetShape(reapCtx, staleTimeout, missedBeat)
				return err
			})
			if shapeErr != nil {
				// FAIL CLOSED, not open (cleat-review on cleat#2006,
				// 2026-09-24). This used to fall through to the ordinary
				// reclaim attempt below, unsuppressed -- but a slow or
				// failing aggregate over the very table ReapStaleInstances
				// is about to UPDATE is exactly the shape a genuine
				// database stall takes. Treating "I could not check" as
				// "assume it's fine" defeats the whole point of checking:
				// the one tick this probe is most likely to fail is the
				// one where suppressing matters most. Skip this unit's
				// reclaim for the tick instead, the same as an explicit
				// Suppress=true decision; recordDBTrouble below still
				// covers the probe failure itself.
				lastErr = shapeErr
				w.logger.WarnContext(w.ctx, "Reaper: suspected-database-stall probe failed -- skipping this unit's reclaim this tick rather than reclaiming blind",
					"worker_id", w.id, "shard", unit.logLabel(), "error", shapeErr)
				suppressed = true
			} else {
				episode := w.stallEpisodeFor(unit.episodeKey())
				decision := episode.evaluate(shape, staleTimeout, time.Now())
				if decision.BoundHit {
					w.logger.WarnContext(w.ctx, "Reaper: suspected-database-stall suppression bound reached -- reclaiming despite a stall-shaped stale set; this may be a genuine mass worker failure rather than a database stall",
						"worker_id", w.id, "shard", unit.logLabel(), "running", shape.Running, "missed_beat", shape.MissedBeat, "bound", staleTimeout,
						"protection_lower", stallProtectionLower(w.heartbeatInterval, staleTimeout),
						"protection_upper", stallProtectionUpper(w.heartbeatInterval, staleTimeout))
				}
				if decision.Suppress {
					w.logger.WarnContext(w.ctx, "Reaper: stale set looks like a suspected database stall, not dead workers -- deferring reclaim by one tick",
						"worker_id", w.id, "shard", unit.logLabel(), "running", shape.Running, "missed_beat", shape.MissedBeat,
						"missed_beat_distinct_assigned_to", shape.MissedBeatDistinctAssignedTo)
					w.Metrics.RecordSuspectedDBStall(w.ctx, attribute.String("shard", unit.shardLabel()))
					suppressed = true
				}
				idle = tenant != "" && !suppressed && shape.NothingToSweep
			}
		}
		if suppressed {
			anySuppressed = true
			continue
		}
		if idle {
			idleUnits++
			continue
		}
		n, err := w.reapUnitOnce(unit, staleTimeout)
		reaped += n
		if err != nil {
			lastErr = err
		}
	}
	return reaped, anySuppressed, len(units) > 0 && idleUnits == len(units), lastErr
}

// reapOtherTenants is the reaper's pass over every tenant other than the
// worker's own, through that tenant's own store (cleat#3570).
//
// ReapStaleInstances carries no tenant predicate; what it can see is whatever
// the row-level-security policy (PostgreSQL) or security policy (SQL Server)
// admits for the store's tenant. The reaper used to run through w.store only, so
// a crashed worker's run of any OTHER tenant was invisible to every survivor:
// measured with two workers as cleat_app, the run stayed `running` on the dead
// worker with a frozen heartbeat_at for as long as it was watched, while a run of
// the survivor's own tenant was reclaimed within the window. The claim,
// the schedule loop and, since cleat#3566, the heartbeat already visit each
// tenant; the reaper is the one that carries the consequence of not doing so.
//
// A role that sees every tenant's rows was considered and rejected: it is a
// standing privilege to defend, and the per-tenant enumeration already exists.
//
// A tenant's failure is that tenant's, and is not the worker's database trouble:
// it is logged and counted, it does not call recordDBTrouble or recordReapSkip
// (which keep THIS worker's reaper in grace), and the other tenants are still
// reaped. A worker's own store failing is what says the database is in trouble,
// and that is decided before this runs.
//
// Returns how many runs it reclaimed, and the set of tenants whose store was
// idle this tick (see reapStore: every unit read NothingToSweep), which the
// defer-phase sweep that follows uses to skip them (cleat#5390). The set holds
// only tenants seen this tick; a tenant it does not name is swept as before.
// It does nothing for a worker that cannot serve other tenants (no factory, a
// store that cannot list them, or --claim-across-tenants off): its own tenant
// was all it ever reaped.
func (w *Worker) reapOtherTenants(staleTimeout, missedBeat time.Duration) (int, map[string]struct{}) {
	if !w.claimAcrossTenants {
		return 0, nil
	}
	var reaped, failedTenants int
	var firstErr error
	var idleTenants map[string]struct{}
	sweep, err := w.forEachOtherTenantStore(func(tenantID string, st engine.WorkflowStore) {
		n, _, idle, rerr := w.reapStore(st, tenantID, staleTimeout, missedBeat)
		if idle && rerr == nil {
			if idleTenants == nil {
				idleTenants = make(map[string]struct{})
			}
			idleTenants[tenantID] = struct{}{}
		}
		reaped += n
		if w.maxReclaimPerTick > 0 && n >= w.maxReclaimPerTick {
			w.logger.WarnContext(w.ctx, "Reaper: hit the per-tick reclaim limit for a tenant; more of its instances remain stale",
				"worker_id", w.id, "tenant_id", tenantID, "count", n, "limit", w.maxReclaimPerTick)
		}
		if rerr != nil {
			failedTenants++
			if firstErr == nil {
				firstErr = fmt.Errorf("tenant %s: %w", tenantID, rerr)
			}
		}
	})
	if err != nil {
		if !errors.Is(err, errRotatingClaimUnavailable) {
			w.logger.ErrorContext(w.ctx, "Reaper: could not list tenants; other tenants' stale runs were not reaped this tick",
				"worker_id", w.id, "error", err)
		}
		return 0, nil
	}
	if sweep.OpenFailed > 0 || failedTenants > 0 {
		w.logger.WarnContext(w.ctx, "Reaper: some tenants could not be reaped this tick; their stale runs wait for the next",
			"worker_id", w.id, "tenants", sweep.Visited, "open_failed", sweep.OpenFailed, "reap_failed", failedTenants,
			"first_open_error", sweep.FirstErr, "first_reap_error", firstErr)
	}
	return reaped, idleTenants
}

// reapOnce is one reaper tick, extracted from reaperLoop so a test can drive
// it directly without a ticker. cleat#2005.
func (w *Worker) reapOnce() {
	reaperStart := time.Now()

	// THE GRACE PERIOD. A stale heartbeat_at only proves a run's holder is
	// dead if THIS worker could have seen a fresh one arrive -- see
	// reapingIsSafe's doc. Skipping here, before ever calling
	// ReapStaleInstances, is what cleat#2005's reproduction had nothing
	// doing: the reaper reclaimed its own worker's live run 56ms after a
	// database stall ended, because nothing distinguished "the holder died"
	// from "my own observation of every worker just went dark, briefly,
	// including of myself".
	if !w.reapingIsSafe() {
		if w.startingUp() {
			// Nothing has gone wrong: a new worker has not yet proven a clean
			// reclaim window, so it does not reclaim anyone's run. That is the
			// gate working, and it used to say "recent database trouble" and
			// then warn that the worker "has not reclaimed a stale run in a
			// while" on a healthy first start (cleat#3792). Not counted as a
			// skip: the streak alarm is for a gate that stays closed.
			w.logger.InfoContext(w.ctx, "Reaper: a new worker waits out its start-up grace period before reclaiming stale runs; nothing is wrong",
				"worker_id", w.id, "reclaim_after", w.reclaimAfter())
			w.Metrics.RecordBackgroundLoop(w.ctx, "reaper", "skipped")
			w.Metrics.SetBackgroundLoopDuration(w.ctx, "reaper", time.Since(reaperStart).Seconds())
			return
		}
		skips := w.recordReapSkip()
		w.logger.WarnContext(w.ctx, "Reaper: skipping this tick -- recent database trouble on this worker, waiting out the recovery grace period before trusting a stale heartbeat",
			"worker_id", w.id, "reclaim_after", w.reclaimAfter(), "consecutive_skips", skips)
		w.Metrics.RecordBackgroundLoop(w.ctx, "reaper", "skipped")
		w.Metrics.SetBackgroundLoopDuration(w.ctx, "reaper", time.Since(reaperStart).Seconds())
		return
	}

	// Bounded for the same reason heartbeatAndFenceInFlight's call is: a
	// call already in flight from before a stall began would otherwise
	// return SUCCESS the moment the database responds, with the stale
	// predicate satisfied by the stall's own duration -- see
	// dbCallDeadlineFor's doc. The gate above cannot protect against a call
	// that passed it before the stall was detectable; this can.
	staleTimeout := w.reclaimAfter()
	missedBeat := missedBeatThreshold(w.heartbeatInterval)

	// The worker's own tenant first, through w.store, exactly as before.
	reaped, ownSuppressed, _, lastErr := w.reapStore(w.store, "", staleTimeout, missedBeat)
	if lastErr != nil {
		w.recordDBTrouble()
		skips := w.recordReapSkip()
		if isConnectionError(lastErr) {
			w.logger.WarnContext(w.ctx, "Reaper: DB appears down", "worker_id", w.id, "consecutive_skips", skips)
		} else {
			w.logger.ErrorContext(w.ctx, "Reaper error", "worker_id", w.id, "error", lastErr, "consecutive_skips", skips)
		}
		w.Metrics.RecordBackgroundLoop(w.ctx, "reaper", "error")
		w.Metrics.SetBackgroundLoopDuration(w.ctx, "reaper", time.Since(reaperStart).Seconds())
		return
	}
	w.consecutiveReapSkips.Store(0)
	w.recordDBContactOK()
	// The worker's own tenant reaped cleanly; now every other tenant's runs
	// (cleat#3570). After, and only if, the own pass succeeded: a failure there is
	// the worker's own database trouble, which says nothing is safe to reclaim.
	//
	// And NOT when the own pass suppressed any unit this tick. cleat#2006's
	// suppression decides that the stale set looks like a database stall and not
	// dead workers, and it needs several distinct holders in scope to say so; a
	// tenant with one holder never qualifies through its own store, so under the
	// same stall it would be reclaimed while the own tenant waits. The own
	// store's verdict is the only whole-database evidence this worker has, so it
	// gates the rest. (cleat-review on #3574, measured with doubles.)
	ownReaped := reaped
	// idleTenants stays nil unless the pass below ran and saw tenants with
	// nothing to sweep, so every other path sweeps every tenant's defer phases.
	var idleTenants map[string]struct{}
	if ownSuppressed {
		w.logger.WarnContext(w.ctx, "Reaper: the own store's stale set looks like a suspected database stall -- not reaping other tenants this tick either",
			"worker_id", w.id)
	} else {
		var otherReaped int
		otherReaped, idleTenants = w.reapOtherTenants(staleTimeout, missedBeat)
		reaped += otherReaped
	}
	if reaped > 0 {
		w.logger.InfoContext(w.ctx, "Reaper: reclaimed stale instances", "worker_id", w.id, "count", reaped)
		w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "reaper", int64(reaped))
		// The fleet-wide reclaim counter. It had NO call site until
		// now, so cleat_reaper_instances_claimed_total has never
		// emitted a sample -- despite migration 052 and
		// engine/reclaim_count_records_reclaims_only_test.go both
		// describing it as an existing counter that "counts every row
		// it takes". cleat#1317.
		//
		// Fed here rather than inside ReapStaleInstances: the store
		// has no Metrics handle, and this is the one funnel every
		// dialect's reaper returns through.
		w.Metrics.RecordReaperInstancesClaimed(w.ctx, int64(reaped))
		// READ: after every store call above returned, and each dialect's reap commits before it returns: PostgresStore.ReapStaleInstances (engine/store_lifecycle.go:2081),
		// MySQLStore.ReapStaleInstances (engine/mysql_lifecycle.go:1249, `return int(n), tx.Commit()`), MSSQLStore.ReapStaleInstances (engine/mssql_operations.go:36). So the claim this wakes can see the run (cleat#4719).
		select {
		case w.reclaimWakeCh <- struct{}{}:
		default:
		}
	}
	// A full tick is the signal worth surfacing, and it is the only
	// place this is observable: the sweep bounded at the limit looks
	// exactly like a sweep that found precisely that many. An
	// ordinary failure does not fill a tick -- 200 is twenty workers'
	// worth at the default concurrency -- so this means either a
	// stall aged the whole running set past the threshold at once, or
	// there is more to reclaim than one tick can carry. Both want an
	// operator's attention, and neither is visible from the count
	// alone. cleat#1320.
	if w.maxReclaimPerTick > 0 && ownReaped >= w.maxReclaimPerTick {
		w.logger.WarnContext(w.ctx, "Reaper: hit the per-tick reclaim limit; more instances remain stale",
			"worker_id", w.id, "count", ownReaped, "limit", w.maxReclaimPerTick,
			"hint", "a whole-set stall (a boot migration holding a lock, a failover, a paused volume) ages every heartbeat at once; recovery continues on later ticks")
	}
	w.expireDeferPhasesSkipping(idleTenants)
	w.Metrics.RecordBackgroundLoop(w.ctx, "reaper", "ok")
	w.Metrics.SetBackgroundLoopDuration(w.ctx, "reaper", time.Since(reaperStart).Seconds())
}

// expireDeferPhasesSkipping bounds the number of ATTEMPTS a defer phase gets, which is
// a different job from the sweep it rides along with.
//
// The stale-instance sweep above handles a worker that DIED mid-phase: the
// heartbeat goes stale, the workflow returns to 'terminating' and another
// worker replays it. That is the right answer once and the wrong answer
// forever -- a guest that traps every time it replays would be re-queued on
// every tick, and the workflow would never leave 'terminating'. Past
// defer_phase_deadline this applies the outcome that was recorded when the
// transition was marked, without the cleanup. A terminate that cannot run its
// defers must still terminate.
//
// It shares the reaper's tick rather than having its own loop: both are "sweep
// rows whose time is up", the deadline is minutes and the tick is seconds, and
// a second goroutine would buy nothing but another thing to shut down.
//
// A store that cannot expire is silent, not an error. It is also a store that
// cannot MARK a phase -- TerminateWorkflow and the DeferPhaseStore pair ship
// together -- so it has nothing to sweep.
//
// It leaves out the tenants in idle: the other tenants this tick's reap pass
// read as holding no running row and no pending-terminal row (cleat#5390), for
// which ExpireDeferPhases has nothing it could change. A nil or empty set sweeps every tenant, which is
// what a direct call, a suppressed own store and a failed shape read all want.
// The worker's own store is never in the set.
func (w *Worker) expireDeferPhasesSkipping(idle map[string]struct{}) {
	// A worker whose own store cannot sweep has nothing to sweep anywhere: every store
	// in one process is the same kind, and a kind that cannot expire a phase cannot mark
	// one either. Not visiting the other tenants also avoids opening each of them for
	// nothing on every tick.
	if _, ok := w.store.(engine.DeferPhaseStore); !ok {
		return
	}
	if w.expireDeferPhasesOf(w.store, "") {
		w.expireDeferPhasesOfOtherTenants(idle)
	}
}

// expireDeferPhasesOf sweeps one store, logging as the sweep always did, and
// reports whether the sweep ran without error (a store with no defer-phase
// support has nothing to sweep and counts as having run). tenantID is empty for the worker's
// own store and the tenant otherwise.
func (w *Worker) expireDeferPhasesOf(st engine.WorkflowStore, tenantID string) bool {
	dps, ok := st.(engine.DeferPhaseStore)
	if !ok {
		return true
	}
	n, err := dps.ExpireDeferPhases(w.ctx)
	if err != nil {
		if isConnectionError(err) {
			w.logger.WarnContext(w.ctx, "Defer-phase deadline sweep: DB appears down", "worker_id", w.id, "tenant_id", tenantID)
		} else {
			w.logger.ErrorContext(w.ctx, "Defer-phase deadline sweep error", "worker_id", w.id, "tenant_id", tenantID, "error", err)
		}
		return false
	}
	if n > 0 {
		w.logger.WarnContext(w.ctx, "Defer-phase deadline sweep: terminated workflows whose cleanup did not finish in time",
			"worker_id", w.id, "tenant_id", tenantID, "count", n)
	}
	return true
}

// expireDeferPhasesOfOtherTenants runs the same sweep through each other
// tenant's own store (cleat#3572). ExpireDeferPhases is scoped to its store's
// tenant, so through the worker's own store alone a terminating run of any
// other tenant was never expired: its deadline passed and it stayed in
// 'terminating', and the only worker that could end it was one whose own tenant
// it was.
//
// Unlike the stale-run reaper this needs no stall guard. It decides from a
// deadline the database recorded, not from a heartbeat this worker may have
// failed to observe, so a stall of this worker's view cannot make it wrong.
//
// A tenant's failure is logged by expireDeferPhasesOf and does not mean the
// worker's own database is in trouble, so nothing here records it as such.
// Gated on --claim-across-tenants like the other cross-tenant reapers.
//
// A tenant in idle is not swept (cleat#5390): this tick's shape read found it
// with no pending_terminal_status row, so the sweep's UPDATE has nothing to
// change. The tenant's store is still opened first -- a struct allocation for a
// warm tenant -- because forEachOtherTenantStore opens before it calls back.
func (w *Worker) expireDeferPhasesOfOtherTenants(idle map[string]struct{}) {
	if !w.claimAcrossTenants {
		return
	}
	sweep, err := w.forEachOtherTenantStore(func(tenantID string, st engine.WorkflowStore) {
		if _, skip := idle[tenantID]; skip {
			return
		}
		w.expireDeferPhasesOf(st, tenantID)
	})
	if err != nil {
		if !errors.Is(err, errRotatingClaimUnavailable) {
			w.logger.ErrorContext(w.ctx, "Defer-phase deadline sweep: could not list tenants; other tenants' phases were not swept this tick",
				"worker_id", w.id, "error", err)
		}
		return
	}
	if sweep.OpenFailed > 0 {
		w.logger.WarnContext(w.ctx, "Defer-phase deadline sweep: some tenants could not be opened this tick; their phases wait for the next",
			"worker_id", w.id, "tenants", sweep.Visited, "open_failed", sweep.OpenFailed, "first_open_error", sweep.FirstErr)
	}
}

// reapIdleTenantPools releases what both sources will give up, and reports the
// total.
//
// SEPARATE FROM THE LOOP ON PURPOSE. The loop's interval is five minutes, so a
// test of the tick body through the ticker would have to either wait or fake
// time; a test of the loop's WIRING that builds its own two sources proves
// only that the test can add. Extracting the decision means a test can hand a
// worker a factory and a pool manager and assert which of them got reaped --
// the same lesson as perTenantPoolCeiling in connection_budget.go.
func (w *Worker) reapIdleTenantPools(idleWindow time.Duration) int {
	evicted := 0
	if w.tenantPools != nil {
		evicted += w.tenantPools.EvictIdle(idleWindow)
	}
	if reaper, ok := w.storeFactory.(engine.TenantPoolReaper); ok {
		// The store factory's pools are LEASED, so this closes only the ones
		// no store is holding -- a workflow sitting inside a long activity
		// keeps its tenant's pool whatever the clock says. See
		// engine.TenantPoolReaper.
		evicted += reaper.EvictIdle(idleWindow)
	}
	return evicted
}

// hasReapablePools reports whether this worker holds per-tenant pools that can
// be released without stopping the process. See tenantPoolReaperLoop for the
// two sources and why they are reaped together.
func (w *Worker) hasReapablePools() bool {
	if w.tenantPools != nil {
		return true
	}
	_, ok := w.storeFactory.(engine.TenantPoolReaper)
	return ok
}

// tenantPoolReaperLoop releases tenant pools nobody has touched.
//
// IT IS HOUSEKEEPING, NOT A BUDGET, and the distinction is the whole of
// cleat#1470. A timer-driven sweep can only shrink an overshoot after the fact:
// between two ticks the pool count is whatever demand made it. A connection
// budget has to hold an INVARIANT, and an invariant is enforced where it would
// be violated -- admission, in TenantPools.For -- which is why the repository
// owner rejected TTL as the mechanism. This loop exists so that a worker which
// served a thousand tenants overnight is not still holding a thousand pool
// objects at breakfast; it is not what will keep the worker under a limit, and
// wiring a limit to it would rebuild the rejected design under a new name.
//
// THE IDLE WINDOW IS LONG ON PURPOSE. Fifteen minutes is three times the pools'
// own SetConnMaxLifetime, so by the time a pool is evicted its connections have
// already been closed by database/sql and what is reclaimed is the struct and
// the map entry. Evicting sooner would trade a real reconnect -- role lookup,
// TCP, TLS, auth -- for a few bytes.
//
// IT REAPS BOTH SOURCES OF PER-TENANT POOL. cleat#1928 added the second: the
// store factory's own pools on MySQL and SQL Server, which had no reaper and so
// accumulated one *sql.DB -- and the connection-opener goroutine database/sql
// runs behind it -- per tenant the worker had ever served. They are reaped
// together because they are the same fact about a worker ("what is this tenant
// still costing me when nobody is asking for it"), and splitting them into two
// loops would mean two health entries, two intervals and two chances for one of
// them to be the one that was never launched.
func (w *Worker) tenantPoolReaperLoop() {
	defer w.wg.Done()
	const (
		interval   = 5 * time.Minute
		idleWindow = 15 * time.Minute
	)
	w.healthTracker.setInterval("tenant_pool_reaper", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("tenant_pool_reaper").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("tenant_pool_reaper")
			start := time.Now()
			// No error to classify: eviction touches no database. Closing the
			// pools happens asynchronously inside EvictIdle precisely so this
			// tick cannot block on another tenant's in-flight query.
			evicted := w.reapIdleTenantPools(idleWindow)
			if evicted > 0 {
				w.logger.InfoContext(w.ctx, "Tenant pool reaper: released idle pools",
					"worker_id", w.id, "count", evicted, "idle_window", idleWindow)
				w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "tenant_pool_reaper", int64(evicted))
			}
			w.Metrics.RecordBackgroundLoop(w.ctx, "tenant_pool_reaper", "ok")
			w.Metrics.SetBackgroundLoopDuration(w.ctx, "tenant_pool_reaper", time.Since(start).Seconds())
		}
	}
}

func (w *Worker) concurrencyKeyReaperLoop() {
	defer w.wg.Done()
	// Reap expired concurrency keys every 60 seconds.
	w.healthTracker.setInterval("concurrency_key_reaper", 60*time.Second)
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("concurrency_key_reaper").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("concurrency_key_reaper")
			w.reapConcurrencyKeysOnce()
		}
	}
}

// reapConcurrencyKeysOnce is one tick of concurrencyKeyReaperLoop, extracted so
// a test can drive it without a ticker, as reapOnce is for the stale-run reaper.
func (w *Worker) reapConcurrencyKeysOnce() {
	ckStart := time.Now()
	reaped, err := w.store.ReapExpiredConcurrencyKeys(w.ctx)
	if err != nil {
		if isConnectionError(err) {
			w.logger.WarnContext(w.ctx, "Concurrency key reaper: DB appears down", "worker_id", w.id)
		} else {
			w.logger.ErrorContext(w.ctx, "Concurrency key reaper error", "worker_id", w.id, "error", err)
		}
		w.Metrics.RecordBackgroundLoop(w.ctx, "concurrency_key_reaper", "error")
		w.Metrics.SetBackgroundLoopDuration(w.ctx, "concurrency_key_reaper", time.Since(ckStart).Seconds())
		return
	}
	// The other tenants, each through its own store (cleat#3572). Only after the
	// worker's own store answered: a failure of THIS worker's database stops the
	// tick above, and everything below is about other tenants.
	reaped += w.reapConcurrencyKeysOfOtherTenants()
	if reaped > 0 {
		w.logger.InfoContext(w.ctx, "Concurrency key reaper: removed expired keys", "worker_id", w.id, "count", reaped)
		w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "concurrency_key_reaper", reaped)
	}
	w.Metrics.RecordBackgroundLoop(w.ctx, "concurrency_key_reaper", "ok")
	w.Metrics.SetBackgroundLoopDuration(w.ctx, "concurrency_key_reaper", time.Since(ckStart).Seconds())
}

// reapConcurrencyKeysOfOtherTenants frees the concurrency keys, queue holders and
// rate tokens of every tenant other than the worker's own, through that tenant's
// own store.
//
// ReapExpiredConcurrencyKeys scopes itself to its store's tenant (an explicit
// tenant_id predicate, and row-level security besides), and the loop ran it
// through the worker's own store only. A key whose run had finished but whose
// post-commit release had failed (releaseWorkflowResources is best-effort by
// design) was therefore never freed for any tenant but the worker's own, and a
// new run of that tenant under the same key was refused on every poll until the
// key's seven-day backstop expired. Measured as cleat_app, cleat#3572. The claim,
// the schedule loop, the heartbeat (cleat#3566) and the stale-run reaper
// (cleat#3570) already visit each tenant; this is the same enumeration.
//
// A tenant's failure is that tenant's, and is not the worker's database trouble:
// it is logged and counted, and the other tenants are still reaped. Nothing here
// calls recordDBTrouble or recordReapSkip, which mean "this worker's database is
// in trouble" and hold this worker's stale-run reaper in grace.
//
// Returns how many rows it removed. It does nothing for a worker that cannot
// serve other tenants (no factory, a store that cannot list them, or
// --claim-across-tenants off): its own tenant was all it ever reaped.
func (w *Worker) reapConcurrencyKeysOfOtherTenants() int64 {
	if !w.claimAcrossTenants {
		return 0
	}
	var reaped int64
	var failedTenants int
	var firstErr error
	sweep, err := w.forEachOtherTenantStore(func(tenantID string, st engine.WorkflowStore) {
		n, rerr := st.ReapExpiredConcurrencyKeys(w.ctx)
		reaped += n
		if rerr != nil {
			failedTenants++
			if firstErr == nil {
				firstErr = fmt.Errorf("tenant %s: %w", tenantID, rerr)
			}
		}
	})
	if err != nil {
		if !errors.Is(err, errRotatingClaimUnavailable) {
			w.logger.ErrorContext(w.ctx, "Concurrency key reaper: could not list tenants; other tenants' keys were not reaped this tick",
				"worker_id", w.id, "error", err)
		}
		return 0
	}
	if sweep.OpenFailed > 0 || failedTenants > 0 {
		w.logger.WarnContext(w.ctx, "Concurrency key reaper: some tenants could not be reaped this tick; their keys wait for the next",
			"worker_id", w.id, "tenants", sweep.Visited, "open_failed", sweep.OpenFailed, "reap_failed", failedTenants,
			"first_open_error", sweep.FirstErr, "first_reap_error", firstErr)
	}
	return reaped
}

func (w *Worker) scheduleLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("schedule", w.scheduleInterval)
	ticker := time.NewTicker(w.scheduleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("schedule").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("schedule")
			schStart := time.Now()
			w.scheduleMu.Lock()
			schedules, err := w.dueSchedules()
			if err != nil {
				w.scheduleMu.Unlock()
				if isConnectionError(err) {
					w.logger.WarnContext(w.ctx, "Scheduler: DB appears down", "worker_id", w.id)
				} else {
					w.logger.ErrorContext(w.ctx, "Scheduler error", "worker_id", w.id, "error", err)
				}
				w.Metrics.RecordBackgroundLoop(w.ctx, "schedule", "error")
				w.Metrics.SetBackgroundLoopDuration(w.ctx, "schedule", time.Since(schStart).Seconds())
				continue
			}

			// Tenant stores opened while firing this tick's schedules, released
			// together when the tick ends.
			//
			// NOT DEFERRED, because the enclosing function is the schedule loop
			// and it does not return until the worker stops -- a defer here
			// would pin every tenant's pool for the life of the process, which
			// is the leak cleat#1928 is about, rebuilt one level up. NOT
			// RELEASED AT EACH `continue` EITHER: the body below has six of
			// them at three nesting depths, and the cost of missing one is an
			// invisible pinned pool. Collecting them makes the release
			// unmissable and bounds the hold to a single tick.
			var tickStoreReleases []func()
			for _, sch := range schedules {
				// Build input with entry point if specified.
				input := sch.Input
				if len(input) == 0 {
					input = json.RawMessage("{}")
				}
				if sch.EntryPoint != "" {
					var m map[string]any
					json.Unmarshal(input, &m)
					if m == nil {
						m = make(map[string]any)
					}
					m["__entry_point"] = sch.EntryPoint
					input, _ = json.Marshal(m)
				}

				// Everything below this line runs against the schedule's OWN
				// tenant, not the worker's. That is the whole bargain of the
				// cross-tenant read above: the due set is read tenant by tenant,
				// each read under that tenant's own RLS context, and the firing
				// itself -- the definition lookup, the overlap
				// check, the run, the compare-and-swap -- is scoped again
				// immediately. Nothing downstream of here sees another tenant.
				tenantID := sch.TenantID
				if tenantID == "" {
					// Rows written before tenant_id existed, and every fixture
					// that does not set one.
					tenantID = engine.DefaultTenantUUID
				}
				schStore, releaseSchStore, terr := w.storeForTenant(tenantID)
				tickStoreReleases = append(tickStoreReleases, releaseSchStore)
				if terr != nil {
					// Refuse rather than fall back to w.store: firing this
					// schedule through the wrong tenant's store would write one
					// tenant's run under another's isolation, which is worse
					// than a schedule that is late.
					w.logger.ErrorContext(w.ctx, "Scheduler: no store for the schedule's tenant; not firing",
						"worker_id", w.id, "schedule", sch.Name, "tenant_id", tenantID, "error", terr)
					continue
				}

				// Find latest version.
				versions, verr := schStore.ListVersions(w.ctx, sch.DefName)
				if verr != nil || len(versions) == 0 {
					w.logger.WarnContext(w.ctx, "Scheduler: definition not found", "worker_id", w.id, "schedule", sch.Name, "def_name", sch.DefName)
					continue
				}

				// The run belongs to the tenant that owns the schedule, which
				// is not necessarily the constant that used to be hardcoded
				// here (engine.DefaultTenantUUID).
				//
				// Today those are always the same value, and it is worth being
				// precise about WHY, because the reason is not "schedules are
				// single-tenant". The worker opens exactly one store, scoped to
				// the default tenant (cmd/cleat-worker/main.go), and every
				// dialect scopes GetDueSchedules to the store's tenant -- RLS on
				// Postgres and SQL Server, an explicit predicate on MySQL. So
				// the loop only ever SEES default-tenant schedules, and the
				// constant was right by accident rather than by construction.
				//
				// Measured 2026-08-08 against SQL Server: a schedule created
				// through POST /api/schedules by a non-default tenant is
				// returned by that tenant's own store and is NOT returned to
				// this loop. It is listed in the dashboard, shows as enabled
				// with a next_run_at, and never fires. That is a property of
				// the worker's single-tenant execution scope -- dispatch has it
				// too -- and not something this line can fix. It is recorded in
				// TestScheduleLoop_OnlySeesItsOwnTenantsSchedules so the next
				// person does not have to rediscover it.
				//
				// tenantID and schStore were resolved above, before the first
				// store call, so no read in this iteration can precede the
				// re-scoping.
				// In the SCHEDULE's zone, not the worker's. This used to be
				// engine.NextCronTime(sch.CronExpression, time.Now()), and
				// time.Now() carries the local zone of whichever machine in the
				// fleet happened to claim the row -- so "0 7 * * *" fired at
				// 07:00 in a zone nobody chose, and two workers in different
				// regions computed different next-run times for the same
				// schedule.
				loc, fellBack := engine.LoadScheduleLocation(sch.Timezone)
				if fellBack && sch.Timezone != "" {
					// Distinct from "this schedule is UTC": the zone was named
					// and this process could not load it, which on a container
					// without tzdata would otherwise silently re-time every
					// schedule to UTC. cmd/cleat-worker embeds tzdata to make
					// this unreachable, so if it fires something is wrong.
					w.logger.WarnContext(w.ctx, "Scheduler: unknown timezone, falling back to UTC",
						"worker_id", w.id, "schedule", sch.Name, "timezone", sch.Timezone)
				}

				// The instant this firing IS FOR, which is not the same as the
				// instant we noticed it. Everything below keys off the former.
				scheduled := sch.NextRunAt

				// OVERLAP. Under "skip", an instant that arrives while the run
				// this schedule started last is still going is dropped rather
				// than stacked. The schedule still advances -- otherwise it
				// would stay due and re-check every tick, which is the same
				// answer at higher cost.
				//
				// "allow" is the default only because it is what the scheduler
				// has always done and changing it would silently alter existing
				// deployments. It is the wrong default for most real schedules:
				// a job that occasionally overruns its interval quietly becomes
				// an unbounded fan-out.
				if engine.OverlapPolicyOrDefault(sch.OverlapPolicy) == engine.OverlapSkip && sch.LastRunID != "" {
					prev, gerr := schStore.GetWorkflowByID(w.ctx, sch.LastRunID)
					switch {
					case gerr != nil:
						// Cannot tell. Fire rather than skip: the promise is
						// at-least-once, so an unanswerable overlap check must
						// fail towards delivery.
						w.logger.WarnContext(w.ctx, "Scheduler: overlap check failed, firing anyway",
							"worker_id", w.id, "schedule", sch.Name, "last_run_id", sch.LastRunID, "error", gerr)
					case prev != nil && (prev.Status == "running" || prev.Status == "ready"):
						nextRun, _ := scheduleAdvance(sch.CronExpression, scheduled, loc, time.Now(), engine.CatchUpLimitOrDefault(sch.CatchUpLimit))
						if _, cerr := schStore.ClaimDueSchedule(w.ctx, sch.Name, scheduled, nextRun, ""); cerr != nil {
							w.logger.ErrorContext(w.ctx, "Scheduler: failed to advance a skipped-for-overlap schedule", "worker_id", w.id, "schedule", sch.Name, "error", cerr)
						}
						w.logger.InfoContext(w.ctx, "Scheduler: firing skipped, previous run still in flight",
							"worker_id", w.id, "schedule", sch.Name, "last_run_id", sch.LastRunID,
							"status", prev.Status, "scheduled_at", scheduled.Format(time.RFC3339))
						w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule_overlap_skipped", 1)
						continue
					}
				}

				// MISFIRE. "skip" resumes at the next future instant and
				// delivers none of the backlog, for schedules where a late
				// firing is worse than no firing.
				if engine.MisfirePolicyOrDefault(sch.MisfirePolicy) == engine.MisfireSkip {
					future := engine.NextCronTimeIn(sch.CronExpression, time.Now(), loc)
					if scheduled.Before(time.Now().Add(-time.Minute)) {
						w.logger.InfoContext(w.ctx, "Scheduler: misfire policy is skip; not delivering the backlog",
							"worker_id", w.id, "schedule", sch.Name,
							"was_due_at", scheduled.Format(time.RFC3339), "resuming_at", future.Format(time.RFC3339))
						if _, cerr := schStore.ClaimDueSchedule(w.ctx, sch.Name, scheduled, future, ""); cerr != nil {
							w.logger.ErrorContext(w.ctx, "Scheduler: failed to advance a misfired schedule", "worker_id", w.id, "schedule", sch.Name, "error", cerr)
						}
						w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule_misfire_skipped", 1)
						continue
					}
				}

				nextRun, skipped := scheduleAdvance(sch.CronExpression, scheduled, loc, time.Now(), engine.CatchUpLimitOrDefault(sch.CatchUpLimit))
				if skipped > 0 {
					// A silent skip is the failure mode at-least-once exists to
					// rule out, so it is logged with a count rather than just
					// happening.
					w.logger.WarnContext(w.ctx, "Scheduler: schedule was too far behind to catch up; instants were skipped",
						"worker_id", w.id, "schedule", sch.Name, "skipped_firings", skipped,
						"was_due_at", scheduled.Format(time.RFC3339), "resuming_at", nextRun.Format(time.RFC3339))
					w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule_skipped_firings", int64(skipped))
				}

				// START FIRST, ADVANCE SECOND. The order is the guarantee.
				//
				// Advancing first would give at-most-once: a crash between the
				// two loses the firing entirely, with nothing recording that it
				// was lost. Starting first means a crash before the advance
				// leaves the schedule still due, so the next poll retries it --
				// and the idempotency key below makes that retry produce the
				// same run rather than a second one.
				//
				// The key is (schedule, tenant, SCHEDULED INSTANT), not
				// time.Now(): two workers racing the same instant, or one
				// worker retrying after a crash, must derive the same key.
				// StartNewRun hashes it, looks it up scoped by tenant, and
				// returns the existing run with alreadyExisted=true on a hit
				// (engine/store_lifecycle.go). Duplicate DELIVERY still
				// happens at this layer; it stops at admission.
				//
				// Bound worth knowing: the idempotency key TTL is 30 days
				// (720h, identical in all three stores). A catch-up firing for
				// an instant staler than that would not dedup -- irrelevant up
				// to weekly, real for a monthly schedule after a long outage.
				idemKey := fmt.Sprintf("cron:%s:%s:%d", tenantID, sch.Name, scheduled.UTC().Unix())
				runID, alreadyExisted, serr := schStore.StartNewRun(w.ctx, "", sch.DefName, versions[0], input, idemKey, tenantID, 0)
				if errors.Is(serr, engine.ErrIdempotencyKeyInputMismatch) {
					// A DIFFERENT input under the same (schedule, instant) key.
					// For an HTTP caller that is a refusal (cleat#1170): their
					// key derivation does not capture something their requests
					// distinguish, and replaying would hand them a run started
					// with someone else's arguments.
					//
					// Here it is neither surprising nor the caller's mistake.
					// The key is (schedule, tenant, scheduled instant) by
					// design, so two workers racing one firing derive the same
					// key -- and if the schedule's input was edited between
					// their reads of the row, they present different payloads
					// for the same firing. The contract this loop owes is ONE
					// RUN PER INSTANT, and that run already exists.
					//
					// Treating it as an error would be worse than useless: the
					// branch below leaves the schedule due, the retry reads the
					// NEW input, and it mismatches the stored digest again --
					// for as long as the key lives, which is 30 days. A
					// schedule edited at the wrong moment would wedge.
					// serr only. Setting alreadyExisted would ALSO fire the
					// suppression log below, twice-counting the metric and
					// printing an empty workflow_id -- this branch does not
					// learn which run won.
					//
					// runID stays "", which ClaimDueSchedule already models:
					// `last_run_id = CASE WHEN $5 = '' THEN last_run_id ELSE $5
					// END` leaves the column alone rather than blanking it.
					w.logger.InfoContext(w.ctx, "Scheduler: duplicate firing suppressed at admission; the schedule's input changed between two readings of the same firing", "worker_id", w.id, "schedule", sch.Name, "scheduled_at", scheduled.Format(time.RFC3339))
					w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule_duplicates_suppressed", 1)
					serr = nil
				}
				if serr != nil {
					// Deliberately NOT advancing. The schedule stays due and
					// the next tick retries it, which is what at-least-once
					// means.
					w.logger.ErrorContext(w.ctx, "Scheduler: failed to start workflow; leaving the schedule due for retry", "worker_id", w.id, "schedule", sch.Name, "error", serr)
					continue
				}
				if alreadyExisted {
					// Suppression must be visible. If this is silent we lose
					// the ability to tell "dedup is working" from "dedup
					// silently stopped engaging", and the latter looks
					// identical to a healthy scheduler right up until it
					// double-bills someone.
					w.logger.InfoContext(w.ctx, "Scheduler: duplicate firing suppressed at admission", "worker_id", w.id, "schedule", sch.Name, "workflow_id", runID, "scheduled_at", scheduled.Format(time.RFC3339))
					w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule_duplicates_suppressed", 1)
				}

				// Compare-and-swap the schedule forward. Whoever wins owns this
				// instant. GetDueSchedules' row locks are released when its own
				// transaction ends -- before any of the above ran -- so two
				// workers polling milliseconds apart both saw this row as due.
				claimed, cerr := schStore.ClaimDueSchedule(w.ctx, sch.Name, scheduled, nextRun, runID)
				if cerr != nil {
					w.logger.ErrorContext(w.ctx, "Scheduler: failed to advance next run", "worker_id", w.id, "schedule", sch.Name, "error", cerr)
					continue
				}
				if !claimed {
					w.logger.DebugContext(w.ctx, "Scheduler: another worker advanced this schedule first", "worker_id", w.id, "schedule", sch.Name, "scheduled_at", scheduled.Format(time.RFC3339))
					continue
				}
				w.wakeIdleDispatch() // the run exists and this worker owns the instant: its idle dispatch loop claims it now, not at the next rung of the ladder (cleat#4133, as cleat#4507)

				w.logger.InfoContext(w.ctx, "Scheduler: fired schedule", "worker_id", w.id, "schedule", sch.Name, "workflow_id", runID, "scheduled_at", scheduled.Format(time.RFC3339), "next_at", nextRun.Format(time.RFC3339), "timezone", loc.String())
			}
			for _, release := range tickStoreReleases {
				release()
			}
			w.scheduleMu.Unlock()
			w.Metrics.RecordBackgroundLoop(w.ctx, "schedule", "ok")
			w.Metrics.SetBackgroundLoopDuration(w.ctx, "schedule", time.Since(schStart).Seconds())
			w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "schedule", int64(len(schedules)))
		}
	}
}

// metricsSweepLoop publishes the four gauges that no other code path feeds.
//
// The queries already existed (engine/db_metrics.go) and MetricsStore already
// declared the way to reach them. Nothing called it, so cleat_workflows_stuck,
// cleat_event_history_size_bytes, cleat_event_history_rows and
// cleat_concurrency_keys_total emitted NO SERIES -- an OTel gauge that is never
// Set is absent, not zero, so an alert on any of them could never fire and a
// panel read "No data" rather than a stale value. cleat#1317.
//
// ONE SWEEP FOR FOUR GAUGES rather than hanging each off a related loop. They
// are all "ask the database a question nothing else asks", their cost is the
// query rather than the publish, and a single interval is one thing for an
// operator to turn down when it is too expensive. --metrics-sweep-interval 0
// disables it, and the loop is then never registered at all.
//
// A FAILED SWEEP LEAVES THE PREVIOUS VALUE STANDING, which is the right
// behaviour and worth naming: these are gauges, so not publishing is not the
// same as publishing zero. Reporting zero stuck workflows because the count
// query failed would be the lying-metric failure this whole area keeps paying
// for. The error is logged and the loop reports "error" to the health tracker.
func (w *Worker) metricsSweepLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("metrics_sweep", w.metricsSweepInterval)
	ticker := time.NewTicker(w.metricsSweepInterval)
	defer ticker.Stop()

	// Asserted ONCE, not per tick: it is a static property of the store, and
	// the answer is worth a line in the log either way. A store that cannot
	// answer these leaves the gauges absent, and absent is exactly what a
	// healthy system looks like -- so an operator on a dialect that does not
	// implement MetricsStore would otherwise have no way to tell "nothing is
	// stuck" from "nobody is counting". MySQL and SQL Server are in that
	// position today.
	ms, ok := w.store.(MetricsStore)
	if !ok {
		w.logger.WarnContext(w.ctx,
			"metrics sweep: this store does not implement MetricsStore, so the stuck-workflow, "+
				"event-history and concurrency-key gauges will emit no series; alerts on them "+
				"cannot fire and panels will read \"No data\" rather than zero",
			"worker_id", w.id, "store", fmt.Sprintf("%T", w.store))
		return
	}

	for {
		select {
		case <-w.getLoopCtx("metrics_sweep").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("metrics_sweep")
			w.metricsSweepOnce(ms)
		}
	}
}

// The gauges metricsSweepOnce publishes, in the order it computes them.
const (
	gaugeStuck = iota
	gaugeEventRows
	gaugeEventSize
	gaugeKeysTotal
	gaugeKeysExpiring
	gaugeCount
)

var gaugeNames = [gaugeCount]string{
	"count stalled workflows", "count event history", "estimate event history size",
	"count active concurrency keys", "count concurrency keys expiring soon",
}

// metricsSweepOnce is one tick of metricsSweepLoop, extracted so a test can drive
// it without a ticker.
//
// FOUR OF THE FIVE GAUGES ARE TENANT-SCOPED COUNTS (an explicit tenant_id
// predicate each), and the sweep ran them through the worker's own store only, so
// on a worker that serves other tenants every one of them described one tenant
// (cleat#3572). They are now the SUM over every tenant the worker serves, each
// counted through that tenant's own store under its own row-level security. The
// fifth, the event history SIZE, is pg_total_relation_size of the whole table on
// the plain pool: it is the same figure whichever store asks, already covers every
// tenant, and is taken from the worker's own store ONLY -- summing it across
// tenants would multiply it by the tenant count.
//
// A PARTIAL SUM MUST NOT BE PUBLISHED AS THE TOTAL. A count gauge is published only
// when every query that feeds it answered, for the worker's own tenant and for
// every other tenant, and the tenant list was read and every tenant's store opened.
// (The size depends on none of that and is published whenever the worker's own
// query answered.) A gap in the tenants, a tenant's failed query or a store that
// cannot answer leaves the PREVIOUS value standing (as a failed own query always did: not publishing is
// not the same as publishing zero), logs it, and counts the pass as "incomplete"
// in the background-loop counter, so a stale total is visible. There is no
// per-tenant label: the series count stays what it was.
//
// Every query still runs for every tenant it can: one failing gauge does not stop
// the others, and one tenant failing does not stop the rest being counted, because
// the gauges it did not touch are still complete.
func (w *Worker) metricsSweepOnce(ms MetricsStore) {
	sweepStart := time.Now()
	var vals [gaugeCount]int64
	var ownOK, crossOK [gaugeCount]bool
	for g := range ownOK {
		ownOK[g], crossOK[g] = true, true
	}
	ownFailed := 0

	// query runs one gauge's query against one store; the caller adds the answer
	// to the gauge's running total.
	query := func(st MetricsStore, g int) (int64, error) {
		switch g {
		case gaugeStuck:
			n, err := st.CountStalledWorkflows(w.ctx, w.stallThreshold)
			return int64(n), err
		case gaugeEventRows:
			n, err := st.CountEventHistoryTotal(w.ctx)
			return int64(n), err
		case gaugeEventSize:
			return st.EstimateEventHistorySize(w.ctx)
		case gaugeKeysTotal:
			n, err := st.CountActiveConcurrencyKeys(w.ctx)
			return int64(n), err
		default:
			n, err := st.CountConcurrencyKeysExpiringSoon(w.ctx, w.keyExpiryWindow)
			return int64(n), err
		}
	}

	for g := 0; g < gaugeCount; g++ {
		n, err := query(ms, g)
		if err != nil {
			ownOK[g] = false
			ownFailed++
			w.logger.ErrorContext(w.ctx, "metrics sweep: "+gaugeNames[g], "worker_id", w.id, "error", err)
			continue
		}
		vals[g] = n
	}

	// The other tenants, only if the worker serves them. A gap in WHICH tenants were
	// counted taints every gauge; a tenant's own failure taints only the gauge that
	// failed.
	gap := false
	var firstErr error
	if w.claimAcrossTenants {
		sweep, err := w.forEachOtherTenantStore(func(tenantID string, st engine.WorkflowStore) {
			tms, isMetrics := st.(MetricsStore)
			for g := 0; g < gaugeCount; g++ {
				if g == gaugeEventSize {
					continue // whole-table, taken from the worker's own store only
				}
				if !isMetrics {
					crossOK[g] = false
					if firstErr == nil {
						firstErr = fmt.Errorf("tenant %s: its store does not implement MetricsStore", tenantID)
					}
					continue
				}
				n, qerr := query(tms, g)
				if qerr != nil {
					crossOK[g] = false
					if firstErr == nil {
						firstErr = fmt.Errorf("tenant %s: %s: %w", tenantID, gaugeNames[g], qerr)
					}
					continue
				}
				vals[g] += n
			}
		})
		switch {
		case err != nil && errors.Is(err, errRotatingClaimUnavailable):
			// This worker serves its own tenant only: the sum IS the own value.
		case err != nil:
			gap = true
			firstErr = err
		case sweep.OpenFailed > 0:
			gap = true
			if firstErr == nil {
				firstErr = sweep.FirstErr
			}
		}
	}

	// The whole-table size does not depend on which tenants were counted, so a gap
	// in them neither holds it back nor makes a pass incomplete: it is published
	// whenever the worker's own query answered.
	crossIncomplete := gap
	published := 0
	for g := 0; g < gaugeCount; g++ {
		if g != gaugeEventSize && !crossOK[g] {
			crossIncomplete = true
		}
		if !ownOK[g] || (g != gaugeEventSize && (!crossOK[g] || gap)) {
			continue
		}
		published++
		switch g {
		case gaugeStuck:
			w.Metrics.SetWorkflowsStuck(w.ctx, vals[g])
		case gaugeEventRows:
			w.Metrics.SetEventHistoryRowCount(w.ctx, vals[g])
		case gaugeEventSize:
			// Empty workflow name: the gauge is labelled per workflow but
			// pg_total_relation_size is whole-table, so there is no name to
			// give it. "" is the established unlabelled value here --
			// RecordDispatchLatency passes it for the same reason. Making
			// this per-workflow would mean a size query per definition,
			// which is the cost this estimator exists to avoid.
			w.Metrics.SetEventHistorySize(w.ctx, vals[g], "")
		case gaugeKeysTotal:
			w.Metrics.SetConcurrencyKeysTotal(w.ctx, vals[g])
		case gaugeKeysExpiring:
			w.Metrics.SetConcurrencyKeysExpiringSoon(w.ctx, vals[g])
		}
	}
	if crossIncomplete {
		w.logger.WarnContext(w.ctx, "metrics sweep: other tenants could not all be counted, so the totals that depend on them keep their previous value this pass",
			"worker_id", w.id, "published", published, "of", gaugeCount, "first_error", firstErr)
	}

	status := "ok"
	switch {
	case ownFailed > 0:
		status = "error"
	case crossIncomplete:
		status = "incomplete"
	}
	w.Metrics.RecordBackgroundLoop(w.ctx, "metrics_sweep", status)
	w.Metrics.SetBackgroundLoopDuration(w.ctx, "metrics_sweep", time.Since(sweepStart).Seconds())
}

func (w *Worker) compactionLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("compaction", w.compactionInterval)
	ticker := time.NewTicker(w.compactionInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("compaction").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("compaction")
			w.compactOnce()
		}
	}
}

// compactionCandidatesPerTick bounds how many workflows one store compacts in one
// tick. It is per STORE, so a pass over N tenants compacts up to N times this.
const compactionCandidatesPerTick = 10

// compactOnce is one tick of compactionLoop, extracted so a test can drive it
// without a ticker.
//
// GetCompactionCandidates and CompactWorkflowHistory scope themselves to their
// store's tenant, and the loop ran them through the worker's own store only, so a
// workflow of any other tenant never compacted however long its history grew
// (cleat#3572). The other tenants are compacted through their own stores, after
// the worker's own answered; the candidates found through a tenant's store are
// compacted through the SAME store, because compacting one through another
// tenant's would find nothing.
func (w *Worker) compactOnce() {
	compStart := time.Now()
	candidates, err := w.compactStoreOnce(w.storeTenantID, w.store)
	if err != nil {
		w.logger.ErrorContext(w.ctx, "compaction: error finding candidates", "worker_id", w.id, "error", err)
		w.Metrics.RecordBackgroundLoop(w.ctx, "compaction", "error")
		w.Metrics.SetBackgroundLoopDuration(w.ctx, "compaction", time.Since(compStart).Seconds())
		return
	}
	others := w.sweepOtherTenants("compaction", func(_ context.Context, tenantID string, st engine.WorkflowStore) (int64, error) {
		n, err := w.compactStoreOnce(tenantID, st)
		return int64(n), err
	})
	w.Metrics.RecordBackgroundLoop(w.ctx, "compaction", "ok")
	w.Metrics.SetBackgroundLoopDuration(w.ctx, "compaction", time.Since(compStart).Seconds())
	w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "compaction", int64(candidates)+others)
}

// compactStoreOnce finds one store's candidates and compacts each, returning how
// many it ATTEMPTED -- not how many it fetched, and not how many compacted. The
// caller publishes this as items processed, and a fetched-but-skipped run was not
// processed: with ten remembered runs the over-fetch returns twenty and attempts
// ten, and reporting twenty would say the loop did twice the work it did. A
// failure to compact one workflow is logged and does not stop the rest; only
// failing to FIND candidates is returned.
//
// cleat#3853: a run whose sealed compaction state this worker cannot open is
// remembered and left out of the batch for compactionSkipWindow. The candidate
// query cannot know which key the worker holds, so it offers such a run on every
// tick, and enough of them fill the batch and starve every other run. The
// over-fetch below is what lets the batch be filled from the runs BEHIND the
// remembered ones; it is capped (compactionSkipBatchCap), so the starvation is
// reduced rather than eliminated, and a capped pass in which every fetched
// candidate was skipped is counted separately as the signal that it happened.
//
// cleat#4318: a run whose compaction is refused for its own data
// (engine.ErrCompactionRefused) is remembered the same way, with the same window,
// so that it does not take an attempt slot on every tick either.
func (w *Worker) compactStoreOnce(tenant string, st engine.WorkflowStore) (int, error) {
	skips := w.compactionSkipSetFor()
	skips.prune()
	want := compactionCandidatesPerTick + skips.size(tenant)
	limit := want
	capped := want > compactionSkipBatchCap
	if capped {
		limit = compactionSkipBatchCap
	}
	candidates, err := st.GetCompactionCandidates(w.ctx, w.compactionThreshold, limit)
	if err != nil {
		return 0, err
	}
	attempts, skippedHere := 0, 0
	for _, wfID := range candidates {
		if attempts >= compactionCandidatesPerTick {
			break
		}
		if skips.skipped(tenant, wfID) {
			skippedHere++
			continue
		}
		attempts++
		if err := engine.CompactWorkflowHistory(w.ctx, st, wfID, w.compactionThreshold, w.Metrics); err != nil {
			// ONLY a decryption failure or a compaction refused for the run's own
			// data (engine.ErrCompactionRefused, cleat#4318) is remembered. A
			// connection failure or a stopped worker is transient, and remembering
			// it would park a healthy run for compactionSkipWindow. The whole error
			// is matched, never a message.
			switch {
			case errors.Is(err, engine.ErrPayloadDecryption):
				// A full key rotation fails at GetWorkflowByID and a mixed row at
				// LoadCompactionState, and both mean the same thing here.
				if skips.remember(tenant, wfID) {
					w.Metrics.RecordBackgroundLoop(w.ctx, "compaction", "sealed_skipped")
					w.logger.WarnContext(w.ctx, "compaction: this worker cannot open the run's compaction state; leaving it out of the batch until the key is available",
						"worker_id", w.id, "workflow_id", wfID, "tenant_id", tenant,
						"skipped_for", compactionSkipWindow.String(), "error", err)
				}
			case errors.Is(err, engine.ErrCompactionRefused):
				if skips.remember(tenant, wfID) {
					w.Metrics.RecordBackgroundLoop(w.ctx, "compaction", "refused_skipped")
					// Error, not Warn: a refusal means this build cannot represent an
					// event type it wrote, or the stored state and the rows disagree.
					// remember() limits it to one line per run per window. (The
					// rows/state mismatch can also fire once on a healthy run when
					// another worker compacts between the two reads; see
					// engine.ErrCompactionRefused.)
					//
					// The exception is a run at the compaction cap (cleat#5059): that is
					// correct behaviour, not a fault, and it recurs on every window for
					// the rest of the run, so at Error it would emit a line per full run
					// per worker per window. Info.
					level := slog.LevelError
					if errors.Is(err, engine.ErrCompactionAtCap) {
						level = slog.LevelInfo
					}
					w.logger.Log(w.ctx, level, "compaction: the run's history was refused for compaction; leaving it out of the batch for the skip window",
						"worker_id", w.id, "workflow_id", wfID, "tenant_id", tenant,
						"skipped_for", compactionSkipWindow.String(), "error", err)
				}
			default:
				w.logger.ErrorContext(w.ctx, "compaction error", "worker_id", w.id, "workflow_id", wfID, "error", err)
			}
		}
	}
	w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "compaction_skipped", int64(skips.sizeAll()))
	if capped && len(candidates) > 0 && skippedHere == len(candidates) {
		w.Metrics.RecordBackgroundLoop(w.ctx, "compaction", "skip_cap_hit")
	}
	return attempts, nil
}

func (w *Worker) memoryReloadLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("memory_reload", 5*time.Minute)
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("memory_reload").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("memory_reload")
			mrStart := time.Now()
			if err := w.memoryController.LoadEstimates(w.ctx, w.storeTenantID); err != nil {
				w.logger.ErrorContext(w.ctx, "memory reload error", "worker_id", w.id, "error", err)
				w.Metrics.RecordBackgroundLoop(w.ctx, "memory_reload", "error")
			} else {
				w.Metrics.RecordBackgroundLoop(w.ctx, "memory_reload", "ok")
			}
			w.Metrics.SetBackgroundLoopDuration(w.ctx, "memory_reload", time.Since(mrStart).Seconds())
		}
	}
}

// retentionLoop runs the independent retention sweeps on a shared
// 24-hour ticker: event-history retention (retentionDays, on by default --
// see --retention-days), completed-workflow retention
// (completedWorkflowRetentionDays, off by default -- see
// --completed-workflow-retention-days), dead-letter retention, and (cleat#4553)
// the change feed's sweep.
// READ: Flags are defaults and implicit ceilings; each tenant can opt an arm in
// when its flag is zero. The loop always runs so it discovers those values.
//
// Why the default differs between the two: --retention-days was written to
// delete event_history rows -- the step-by-step replay log of a workflow that
// has already reached a terminal state -- leaving the workflow's outcome
// (status, result, error, def_name) untouched in workflow_instances. That is
// a safe thing to default on, which is why it is on.
//
// THIS COMMENT USED TO SAY IT "NO LONGER DOES THAT" (cleat#1016), reasoning
// that finalize_workflow_status purges events at 'done' or 'failed' before
// this sweep ever looks. That was wrong about 'failed': finalize_workflow_status
// purges a 'done' workflow's events, but a 'failed' workflow's events go
// through store.FailWorkflow instead, which purges nothing -- so this sweep is
// what removes them, and it still does real, first-hand work on any deployment
// that fails workflows. See PostgresStore.DeleteExpiredEvents's doc comment in
// engine/db.go for the full correction (cleat#2038).
// --completed-workflow-retention-days deletes the workflow_instances row
// itself: the record that the workflow ever ran, what it returned, and why
// it failed, gone from ListWorkflows and the admin dashboard permanently.
// That is a materially more destructive default to ship silently-on, so it
// defaults to 0 (no default window) -- an operator or tenant opts in, choosing how
// long their own compliance/audit requirements need a workflow's outcome
// retrievable. Finding S2 is real (the table is unbounded by anything but
// lifetime workflow count) but "unbounded growth" and "silently deleting
// user-visible records by default" are different classes of problem, and
// only one of them is safe to default on.
func (w *Worker) retentionLoop(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int) {
	defer w.wg.Done()
	// READ: tenant values can enable any arm even when all flags are zero.
	interval := w.retentionInterval
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	w.healthTracker.setInterval("retention", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// SWEEP ONCE BEFORE THE FIRST TICK. Every other loop here is tick-first
	// and none of them pre-runs, which is the house style and is right for
	// them: the next-longest interval is memoryCleanupLoop's 10 minutes, so a
	// worker that dies before its first tick has barely started.
	//
	// Retention's period is 24 hours -- 144x that -- and a worker restarting
	// inside a day is ordinary rather than exceptional. Tick-first at this
	// interval means a deploy cadence under 24h disables retention entirely,
	// while --retention-days reports it as on and the health tracker reports
	// the loop as running. cleat#1002.
	//
	// Safe to run unconditionally because the sweep is idempotent and bounded
	// by its own cutoff: a second run within the same day deletes nothing the
	// first did not, so the cost of an unnecessary one is a query.
	w.healthTracker.recordRun("retention")
	w.runRetentionSweep(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays)

	for {
		select {
		case <-w.getLoopCtx("retention").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("retention")
			w.runRetentionSweep(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays)
		}
	}
}

// schemaCheckDeadline bounds schemaCheckLoop's Verify call. Longer than
// dbCallDeadline() on purpose: Verify issues several reads (the core
// tracking table, plugin.VerifyMigrations' own per-plugin checks), not the
// single bounded call that family of constants is sized for.
const schemaCheckDeadline = 10 * time.Second

// schemaCheckLoop periodically re-verifies the schema against this binary,
// the same check main() runs once at boot (cleat#2117) -- cleat#2264: a
// database restored from an older backup, or rolled back, while workers are
// already running is otherwise never noticed, because nothing after boot
// looks again. Feeds /readyz's schema_behind reason; does not affect
// /livez, because a schema mismatch is a reason to stop sending this worker
// traffic, not evidence the process itself is stuck.
//
// TICK-FIRST, not sweep-first, matching the loop registry's own house
// style (see retentionLoop's comment) -- unlike retention, there is nothing
// to gain from running at t=0: a worker that got this far already passed
// the startup check this loop re-runs.
func (w *Worker) schemaCheckLoop() {
	defer w.wg.Done()
	if w.schemaMigrator == nil {
		// Built without the full main() setup (most unit tests, and any
		// embedding that never configured one) -- nothing to check against.
		//
		// Registered with the health tracker HERE, not unconditionally at
		// startup, for the same reason versionGCLoop's identical guard is
		// (cleat#2004): initLoopCtxUnmonitored("schema_check") gives
		// launchLoop a context to start this goroutine with regardless, but
		// a Worker with no migrator must not be reported as a stale loop for
		// a check that was never going to run.
		return
	}
	interval := w.schemaCheckInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	w.healthTracker.registerLoop("schema_check")
	w.healthTracker.setInterval("schema_check", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("schema_check").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("schema_check")
			w.runSchemaCheck()
		}
	}
}

// runSchemaCheck is schemaCheckLoop's single tick, split out so a test can
// call it directly without waiting on a ticker.
func (w *Worker) runSchemaCheck() {
	ctx, cancel := context.WithTimeout(w.ctx, schemaCheckDeadline)
	defer cancel()

	err := verifySchema(ctx, w.schemaMigrator, cmp.Or(w.pluginSchemaDB, w.db), w.pluginDatabase, plugin.Dialect(w.dbDialect), w.plugList, w.schemaName,
		func(msg string, args ...any) {
			w.logger.WarnContext(context.Background(), msg, append([]any{"worker_id", w.id}, args...)...)
		})

	var behindErr *migration.SchemaBehindError
	var pluginBehindErr *plugin.PluginSchemaBehindError
	switch {
	case errors.As(err, &behindErr):
		w.schemaStateMu.Lock()
		w.schemaLastCheck = behindErr.State
		w.schemaLastErr = err
		w.schemaStateMu.Unlock()
		w.schemaBehind.Store(true)
		w.logger.ErrorContext(context.Background(), "readiness check: "+err.Error(), "worker_id", w.id)
	case errors.As(err, &pluginBehindErr):
		w.schemaStateMu.Lock()
		w.schemaLastErr = err
		w.schemaStateMu.Unlock()
		w.schemaBehind.Store(true)
		w.logger.ErrorContext(context.Background(), "readiness check: "+err.Error(), "worker_id", w.id)
	case err != nil:
		// Could not establish either way -- a connectivity blip, most likely,
		// already covered by /readyz's own database_unreachable reason via
		// dbReach. Leaving schemaBehind as it was avoids claiming a schema
		// finding this tick did not actually make.
		w.schemaStateMu.Lock()
		w.schemaLastErr = err
		w.schemaStateMu.Unlock()
		w.logger.WarnContext(context.Background(), "could not re-verify the schema version", "worker_id", w.id, "error", err)
	default:
		// Current. schemaLastCheck is left at whatever the last BEHIND
		// finding (if any) recorded -- verifySchema's happy path does not
		// hand back a SchemaState, and this tick is not worth a second
		// Verify call just to refresh an admin-route diagnostic nobody
		// gates on. schemaLastErr clearing is what matters: it is what
		// says the state below is current and good.
		w.schemaStateMu.Lock()
		w.schemaLastErr = nil
		w.schemaStateMu.Unlock()
		w.schemaBehind.Store(false)
	}
}

// schemaSnapshot is runSchemaCheck's cached verdict, read by healthReport() on
// every /readyz and /api/admin/health request without touching the database --
// the same "state already in memory" rule dbReach.snapshot() follows.
type schemaSnapshot struct {
	Behind bool
	Err    error
	State  migration.SchemaState
}

func (w *Worker) schemaSnapshot() schemaSnapshot {
	w.schemaStateMu.Lock()
	defer w.schemaStateMu.Unlock()
	return schemaSnapshot{
		Behind: w.schemaBehind.Load(),
		Err:    w.schemaLastErr,
		State:  w.schemaLastCheck,
	}
}

// versionGCLoop collects deprecated workflow-definition versions on a ticker.
// cleat#1315.
//
// OFF BY DEFAULT, and the reason is the same one --completed-workflow-retention-days
// gives for defaulting to 0: this deletes workflow DEFINITIONS permanently, and
// an in-flight instance whose version has been collected cannot find the WASM
// binary to replay against. The module cache is keyed by def_name:def_version,
// so the failure lands on a running workflow rather than at the point of
// deletion. That is materially more destructive than clearing compaction state,
// which is why --retention-days ships on and this does not.
//
// Until this loop existed GC ran only when a person invoked it, through
// `cleatctl versions gc` or POST /api/versions/gc, and its policy was
// engine.DefaultGCOptions() -- compiled in and unreachable from either surface.
//
// TICK-FIRST, NOT SWEEP-FIRST, which is the opposite of retentionLoop and
// deliberate. retentionLoop pre-runs because its 24-hour period means a deploy
// cadence under a day would disable it entirely (cleat#1002). That argument
// does not transfer: this sweep is opt-in, so an operator who set the flag
// chose the cadence, and a pre-run would make every worker restart delete
// definitions immediately -- turning a rolling deploy into a burst of
// destructive sweeps, on a knob whose whole point is that the operator controls
// when it fires.
func (w *Worker) versionGCLoop() {
	defer w.wg.Done()
	if w.versionGCInterval <= 0 {
		return
	}
	// Registered HERE, not by initLoopCtx at startup -- Run() calls
	// initLoopCtxUnmonitored("version_gc") so launchLoop always has a context
	// to start this goroutine with, but the health tracker only learns about
	// this loop once it has passed the check above and is actually going to
	// keep running. cleat#2004: registering unconditionally made a disabled
	// loop (the default) permanently stale six lines from now, in the health
	// tracker's eyes, without ever reaching this line.
	w.healthTracker.registerLoop("version_gc")
	w.healthTracker.setInterval("version_gc", w.versionGCInterval)
	ticker := time.NewTicker(w.versionGCInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("version_gc").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("version_gc")
			w.runVersionGCSweep()
		}
	}
}

// runVersionGCSweep runs one GC pass with the worker's configured policy.
// Split out of versionGCLoop so a test can call it without waiting on the
// ticker, the same seam runRetentionSweep provides for retention.
func (w *Worker) runVersionGCSweep() {
	opts := engine.DefaultGCOptions()
	if w.versionGCMinVersions > 0 {
		opts.MinVersionsToKeep = w.versionGCMinVersions
	}
	if w.versionGCMaxAge > 0 {
		opts.MaxVersionAge = w.versionGCMaxAge
	}
	result, err := engine.GarbageCollectVersions(w.ctx, w.store, opts)
	if err != nil {
		w.logger.ErrorContext(w.ctx, "version gc failed", "worker_id", w.id, "error", err)
		return
	}
	// Logged even at zero, because "the sweep ran and found nothing" and "the
	// sweep is disabled" are the two states an operator most needs to tell
	// apart -- the distinction cleat#1315's troubleshooting entry exists for.
	w.logger.InfoContext(w.ctx, "version gc swept",
		"worker_id", w.id,
		"versions_removed", result.VersionsRemoved,
		"versions_skipped", result.VersionsSkipped,
		"min_versions_to_keep", opts.MinVersionsToKeep,
		"max_version_age", opts.MaxVersionAge.String(),
	)
	w.runVersionGCSweepOfOtherTenants(opts)
}

// runVersionGCSweepOfOtherTenants runs the same collection through each other
// tenant's own store (cleat#3708). The three statements GarbageCollectVersions
// issues carry no tenant predicate -- row-level security is what scopes them -- so
// through the worker's own store alone every other tenant kept every old version
// for ever, with the flag on.
//
// What makes this safe to widen is the same thing that makes it narrow today: each
// pass runs as THAT tenant, so the definitions it can see, the active-instance
// counts that protect a version in use, and the rows it deletes are that tenant's.
// Through a role that bypasses the policy the own pass already spans every tenant,
// and these passes then re-read what is already gone and delete nothing, at the
// cost of one more scan per tenant per interval.
//
// A tenant whose pass lists or counts nothing is a pass that found nothing; one
// whose list or count FAILS is skipped for this interval, since GarbageCollect
// Versions refuses to delete on a count it could not take. Per-version purge
// failures are reported as that tenant's failure and do not stop the rest. Gated on
// --claim-across-tenants like the other cross-tenant loops, and a no-op for MySQL
// and a sharded store, neither of which can list tenants.
func (w *Worker) runVersionGCSweepOfOtherTenants(opts engine.GCOptions) {
	removed := w.sweepOtherTenants("version gc", func(ctx context.Context, _ string, st engine.WorkflowStore) (int64, error) {
		res, err := engine.GarbageCollectVersions(ctx, st, opts)
		if err != nil {
			return 0, err
		}
		if len(res.Errors) > 0 {
			return int64(res.VersionsRemoved), fmt.Errorf("%d version(s) could not be purged, first: %w", len(res.Errors), res.Errors[0])
		}
		return int64(res.VersionsRemoved), nil
	})
	if removed > 0 {
		w.logger.InfoContext(w.ctx, "version gc swept other tenants",
			"worker_id", w.id, "versions_removed", removed)
	}
}

// retentionSweepResult reports what one sweep did, per arm.
//
// Per arm and never summed. The four arms delete from different tables under
// different flags that default differently -- --retention-days is on at 30,
// the other two are off at 0 -- so one total would be a number that means four
// things, and an operator could not tell "nothing was old enough" from "that
// arm is disabled". runRetentionSweep's own comment already refuses to sum two
// of them for the same reason; this carries that out to the API.
type retentionSweepResult struct {
	EventsDeleted          int64 `json:"events_deleted"`
	CompactionStateCleared int64 `json:"compaction_state_cleared"`
	CompletedWorkflows     int64 `json:"completed_workflows_deleted"`
	DeadLetteredWorkflows  int64 `json:"dead_lettered_workflows_deleted"`

	// READ: Skipped names arms whose resolved window is off, so a
	// zero count is never ambiguous between "disabled" and "found nothing".
	Skipped []string `json:"skipped,omitempty"`
	// Errors names arms that failed. The sweep is best-effort per arm -- one
	// failing must not stop the others -- so an empty result with no errors
	// and no skips means the sweep ran and found nothing.
	Errors []string `json:"errors,omitempty"`

	// DryRun marks the counts above as a PREVIEW: nothing was deleted.
	//
	// Present and true only on a preview, so an existing caller parsing a real
	// sweep sees the field it always saw. A reader who ignores this field reads
	// a preview as a sweep that deleted things, which is the wrong direction to
	// be wrong in -- hence the field rather than a separate response shape,
	// which cleat#1457 chose so a preview and the sweep that follows it can be
	// diffed against each other.
	DryRun bool `json:"dry_run,omitempty"`
	// READ: Windows is the pre-run snapshot of resolved windows, independent of arm errors and deletion counts.
	Windows retentionWindows `json:"windows"`
}

// runRetentionSweepWindow is runRetentionSweep with the window supplied rather
// than derived from the day-granularity flags.
//
// WHY A WINDOW OVERRIDE EXISTS AT ALL, because a trigger without one would be
// inert. The flags are integer DAYS, so the smallest positive window the
// configuration can express is 24 hours -- and the sweep predicate is
// `completed_at < cutoff`. An endpoint that ran the configured sweep on demand
// would therefore match nothing for any run completed today, on every call,
// and report success while doing so. That is the shape this repository has
// spent a lot of effort on elsewhere: the operation reports success without
// doing the thing, and the report is the CORRECT report.
//
// READ: The override does not enable an arm whose resolved own-tenant window
// is off. Tenant values can enable a flag-0 arm; the request body cannot.
func (w *Worker) runRetentionSweepWindow(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int, window time.Duration, supplied ...retentionBoundsResult) retentionSweepResult {
	var res retentionSweepResult
	f := retentionFlags{retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays}
	var br retentionBoundsResult
	if len(supplied) > 0 {
		br = supplied[0]
	} else {
		br = w.readRetentionBounds(f)
	}
	windows := w.tenantRetentionWindows(w.ctx, w.store, f, br)
	sweptAt := time.Now()
	res.Windows = retentionManualWindows(windows, window, sweptAt)
	at := func(arm retentionArmWindow) time.Time {
		if window > 0 {
			return sweptAt.Add(-window)
		}
		return arm.cutoff(sweptAt)
	}
	noRecorderLogged := false
	if windows.Events.On {
		cutoff := at(windows.Events)
		before := len(res.Errors)
		if err := w.retentionArm(w.ctx, w.store, engine.RetentionArmEvents, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
			if n, err := w.store.DeleteExpiredEvents(w.ctx, cutoff); err != nil {
				res.Errors = append(res.Errors, "events: "+err.Error())
			} else {
				res.EventsDeleted = n
			}
			if n, err := w.store.ClearExpiredCompactionState(w.ctx, cutoff); err != nil {
				res.Errors = append(res.Errors, "compaction_state: "+err.Error())
			} else {
				res.CompactionStateCleared = n
			}
			if len(res.Errors) != before {
				return 0, nil, fmt.Errorf("retention arm failed")
			}
			return res.EventsDeleted, &res.CompactionStateCleared, nil
		}); err != nil && len(res.Errors) == before {
			res.Errors = append(res.Errors, "events record: "+err.Error())
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("events and compaction_state", "--retention-days", windows.Events))
	}
	if windows.Completed.On {
		cutoff := at(windows.Completed)
		before := len(res.Errors)
		if err := w.retentionArm(w.ctx, w.store, engine.RetentionArmCompleted, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
			if n, err := w.store.DeleteCompletedWorkflows(w.ctx, cutoff); err != nil {
				res.Errors = append(res.Errors, "completed_workflows: "+err.Error())
			} else {
				res.CompletedWorkflows = n
			}
			if len(res.Errors) != before {
				return 0, nil, fmt.Errorf("retention arm failed")
			}
			return res.CompletedWorkflows, nil, nil
		}); err != nil && len(res.Errors) == before {
			res.Errors = append(res.Errors, "completed record: "+err.Error())
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("completed_workflows", "--completed-workflow-retention-days", windows.Completed))
	}
	if windows.DeadLetter.On {
		cutoff := at(windows.DeadLetter)
		before := len(res.Errors)
		if err := w.retentionArm(w.ctx, w.store, engine.RetentionArmDeadLettered, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
			if n, err := w.store.DeleteDeadLetteredWorkflows(w.ctx, cutoff); err != nil {
				res.Errors = append(res.Errors, "dead_lettered: "+err.Error())
			} else {
				res.DeadLetteredWorkflows = n
			}
			if len(res.Errors) != before {
				return 0, nil, fmt.Errorf("retention arm failed")
			}
			return res.DeadLetteredWorkflows, nil, nil
		}); err != nil && len(res.Errors) == before {
			res.Errors = append(res.Errors, "dead_lettered record: "+err.Error())
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("dead_lettered", "--dead-letter-retention-days", windows.DeadLetter))
	}
	w.Metrics.SetRetentionLastRunTimestamp(w.ctx, time.Now().Unix())
	return res
}

// previewRetentionSweepWindow reports what runRetentionSweepWindow WOULD remove,
// without removing anything. cleat#1457.
//
// Retention is the least reversible of cleat's destructive operations and was
// the only one without a preview: cleatctl drop-tenant, revokeapikey, the
// version GC and --uninstall-dry-run all have one, and none of them deletes
// event history. The endpoint accepts an older_than override, so an operator can
// scope a sweep to any window -- which is exactly the case where the blast
// radius is worth seeing first, and exactly the case that had no way to see it.
//
// IT MIRRORS THE SWEEP ARM FOR ARM, INCLUDING THE SKIPS. A disabled arm is
// reported in Skipped here exactly as it is there, because a preview whose zero
// could mean either "disabled" or "nothing matched" reintroduces the ambiguity
// retentionSweepResult's own doc comment exists to prevent -- and it would do so
// in the report an operator reads BEFORE deciding whether to run the real thing.
//
// THE COUNTS ARE BEST EFFORT AND THE RESPONSE SAYS SO. They are read at one
// instant from a database other workers are writing to; by the time the sweep
// runs, workflows have completed and rows have aged past the cutoff. The number
// is the right size for catching a mistyped older_than, which is what this is
// for. It is not a promise about which rows a later sweep will delete, and an
// operator who diffs a preview against the sweep that follows it should expect
// them to differ by whatever the workload did in between.
func (w *Worker) previewRetentionSweepWindow(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int, window time.Duration, supplied ...retentionBoundsResult) retentionSweepResult {
	res := retentionSweepResult{DryRun: true}
	f := retentionFlags{retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays}
	var br retentionBoundsResult
	if len(supplied) > 0 {
		br = supplied[0]
	} else {
		br = w.readRetentionBounds(f)
	}
	windows := w.tenantRetentionWindows(w.ctx, w.store, f, br)
	previewedAt := time.Now()
	res.Windows = retentionManualWindows(windows, window, previewedAt)
	at := func(arm retentionArmWindow) time.Time {
		if window > 0 {
			return previewedAt.Add(-window)
		}
		return arm.cutoff(previewedAt)
	}
	if windows.Events.On {
		cutoff := at(windows.Events)
		if n, err := w.store.CountExpiredEvents(w.ctx, cutoff); err != nil {
			res.Errors = append(res.Errors, "events: "+err.Error())
		} else {
			res.EventsDeleted = n
		}
		if n, err := w.store.CountExpiredCompactionState(w.ctx, cutoff); err != nil {
			res.Errors = append(res.Errors, "compaction_state: "+err.Error())
		} else {
			res.CompactionStateCleared = n
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("events and compaction_state", "--retention-days", windows.Events))
	}
	if windows.Completed.On {
		if n, err := w.store.CountCompletedWorkflows(w.ctx, at(windows.Completed)); err != nil {
			res.Errors = append(res.Errors, "completed_workflows: "+err.Error())
		} else {
			res.CompletedWorkflows = n
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("completed_workflows", "--completed-workflow-retention-days", windows.Completed))
	}
	if windows.DeadLetter.On {
		if n, err := w.store.CountDeadLetteredWorkflows(w.ctx, at(windows.DeadLetter)); err != nil {
			res.Errors = append(res.Errors, "dead_lettered: "+err.Error())
		} else {
			res.DeadLetteredWorkflows = n
		}
	} else {
		res.Skipped = append(res.Skipped, retentionOffReason("dead_lettered", "--dead-letter-retention-days", windows.DeadLetter))
	}
	// Deliberately NOT SetRetentionLastRunTimestamp: nothing ran. A preview that
	// moved the last-run clock would make an operator checking a preview look
	// like a retention pass to every dashboard reading that metric.
	return res
}

// runRetentionSweep runs one iteration of both retention sweeps. Split out
// of retentionLoop so it is callable directly from a test without waiting on
// the loop's 24-hour ticker.
func (w *Worker) runRetentionSweep(retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int) {
	w.runRetentionSweepAt(time.Now(), retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays)
}

// runRetentionSweepAt is runRetentionSweep with the clock supplied, so a test can
// age every row without writing a timestamp into a table.
func (w *Worker) runRetentionSweepAt(sweptAt time.Time, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int) {
	f := retentionFlags{retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays}
	br := w.readRetentionBounds(f)
	windows := w.tenantRetentionWindows(w.ctx, w.store, f, br)
	// ownFailed is set when any arm failed against the worker's own store, which is
	// what keeps the sweep off the other tenants: see retentionOfOtherTenants.
	ownFailed := false
	noRecorderLogged := false
	// ONE clock reading for the whole sweep, taken by the caller as sweptAt. Each
	// arm used to call time.Now() itself, so the three cutoffs differed by
	// microseconds -- harmless in effect, but they describe one retention window
	// and a test asserting they agree should not have to tolerate a gap. Reading
	// the clock once removes the question rather than widening an assertion
	// around it.
	if windows.Events.On {
		cutoff := windows.Events.cutoff(sweptAt)
		_ = w.retentionArm(w.ctx, w.store, engine.RetentionArmEvents, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
			deleted, err := w.store.DeleteExpiredEvents(w.ctx, cutoff)
			if err != nil {
				ownFailed = true
				w.logger.ErrorContext(w.ctx, "retention: error deleting expired events", "worker_id", w.id, "error", err)
			} else if deleted > 0 {
				w.Metrics.RecordEventsDeleted(w.ctx, deleted)
				w.logger.InfoContext(w.ctx, "retention: deleted expired event rows", "worker_id", w.id, "count", deleted)
			}

			// The compaction-state half of the same cutoff, reported separately.
			//
			// It used to live inside DeleteExpiredEvents and its row count was thrown
			// away, so the sweep logged "deleted 0" on runs where it had cleared
			// thousands of workflow_instances rows -- and on a deployment where every
			// terminal workflow is 'done', that "0" was structurally guaranteed,
			// because finalize_workflow_status already purged those events. THIS IS
			// NOT TRUE OF 'failed' WORKFLOWS (cleat#1016's claim that the event half
			// "can never match" was wrong there -- see cleat#2038 and
			// engine/db.go's DeleteExpiredEvents doc comment). They are counted apart
			// rather than summed because they are different tables and different
			// operations; one counter reporting both would be a number that means two
			// things.
			cleared, clearErr := w.store.ClearExpiredCompactionState(w.ctx, cutoff)
			if clearErr != nil {
				ownFailed = true
				w.logger.ErrorContext(w.ctx, "retention: clear expired compaction state", "worker_id", w.id, "error", clearErr)
			} else if cleared > 0 {
				w.Metrics.RecordCompactionStateCleared(w.ctx, cleared)
				w.logger.InfoContext(w.ctx, "retention: cleared compaction state",
					"worker_id", w.id, "count", cleared, "older_than", cutoff)
			}

			return deleted, &cleared, errors.Join(err, clearErr)
		})
	}
	if windows.Completed.On {
		cutoff := windows.Completed.cutoff(sweptAt)
		_ = w.retentionArm(w.ctx, w.store, engine.RetentionArmCompleted, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {

			deleted, err := w.store.DeleteCompletedWorkflows(w.ctx, cutoff)
			if err != nil {
				ownFailed = true
				w.logger.ErrorContext(w.ctx, "retention: error deleting completed workflows", "worker_id", w.id, "error", err)
			} else if deleted > 0 {
				w.Metrics.RecordWorkflowsPurged(w.ctx, deleted)
				w.logger.InfoContext(w.ctx, "retention: deleted completed workflow rows", "worker_id", w.id, "count", deleted)
			}
			return deleted, nil, err
		})
	}

	// Dead-lettered workflows are deliberately excluded from the sweep above --
	// DeleteCompletedWorkflows covers 'done', 'failed' and 'terminated' and
	// says in its own doc that dead_lettered "has its own lifecycle and its own
	// deletion path". That path is DeleteDeadLetteredWorkflows, and until
	// cleat#1023 nothing called it: the method existed on all three stores,
	// cascaded correctly, and had no flag and no caller. The design said these
	// rows have their own lifecycle and then shipped no way to express one.
	//
	// Opt-in like its sibling, and for a stronger reason. Deleting a
	// dead-lettered workflow destroys exactly the record an operator kept it
	// for -- it is the run they most want to inspect -- so defaulting this on
	// would silently reverse a documented decision on every existing
	// deployment.
	if windows.DeadLetter.On {
		cutoff := windows.DeadLetter.cutoff(sweptAt)
		_ = w.retentionArm(w.ctx, w.store, engine.RetentionArmDeadLettered, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {

			deleted, err := w.store.DeleteDeadLetteredWorkflows(w.ctx, cutoff)
			if err != nil {
				ownFailed = true
				w.logger.ErrorContext(w.ctx, "retention: delete dead-lettered workflows", "worker_id", w.id, "error", err)
			} else if deleted > 0 {
				w.logger.InfoContext(w.ctx, "retention: deleted dead-lettered workflows",
					"worker_id", w.id, "count", deleted, "older_than", cutoff)
			}
			return deleted, nil, err
		})
	}
	// The change feed's own retention (cleat#4553): independent of the three flags above, and of whether any of them
	// failed. Its failure does NOT set ownFailed: that flag's one consumer is the gate in front of the other tenants'
	// pass, and a feed fault that keeps happening (a scan that times out, repeated deadlocks between workers) must not
	// also stop every other tenant's run retention. A failed sweep leaves feedOn false, which skips the other tenants'
	// feed arm and nothing else.
	feedOn := false
	if sw, ok := w.store.(engine.ChangeFeedSweeper); ok {
		r, err := sw.SweepChangeFeed(w.ctx)
		if err != nil {
			w.logger.ErrorContext(w.ctx, "retention: change feed sweep", "worker_id", w.id, "error", err)
		} else {
			feedOn = r.Enabled
			if r.RowsDeleted > 0 || r.HeadsDeleted > 0 {
				w.logger.InfoContext(w.ctx, "retention: swept the change feed", "worker_id", w.id,
					"rows", r.RowsDeleted, "heads", r.HeadsDeleted, "low_water_xid", r.LowWater.XID, "low_water_seq", r.LowWater.Seq, "bound", r.Bound)
			}
		}
	}
	// The other tenants, each through its own store (cleat#3572), after the
	// worker's own arms and only if none of them failed: a failure of THIS
	// worker's database stops the sweep here, and everything below is about other
	// tenants. The change feed's arm is not one of these: its failure skips only
	// the other tenants' feed sweep (feedOn is false), so a fault in the feed
	// cannot stop run retention.
	if !ownFailed {
		w.retentionOfOtherTenants(sweptAt, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays, feedOn, br)
	}
	w.Metrics.SetRetentionLastRunTimestamp(w.ctx, time.Now().Unix())
}

// retentionOfOtherTenants applies the same retention arms, with the same flags and
// individually resolved cutoffs, to every tenant other than the worker's own, each through that
// tenant's own store.
//
// The arms scope themselves to their store's tenant (an explicit tenant_id
// predicate, and row-level security besides), and the loop ran them through the
// worker's own store only. Every tenant but that one therefore kept its event
// history, its compaction state and, with the opt-in flags, its completed and
// dead-lettered runs without limit: --retention-days is ON BY DEFAULT, so on a
// worker serving other tenants the default was not being applied to them.
// Measured as cleat_app, cleat#3572.
//
// READ: Each tenant resolves its own policy against the worker flags and the
// database-wide bounds read once for this sweep.
//
// The arms are independent, as in the sweep for the worker's own store: one
// failing for a tenant does not stop that tenant's other arms or any other tenant.
// What was removed is counted across tenants into the same counters, with no
// per-tenant label.
//
// The change feed's arm (cleat#4553) is gated on sweepFeed, the feed's own switch, and
// not on the flags: its retention is change_feed_meta.retention, one value per
// database. It runs in this same pass, so a tick opens each tenant's store once.
func (w *Worker) retentionOfOtherTenants(sweptAt time.Time, retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays int, sweepFeed bool, supplied ...retentionBoundsResult) {
	f := retentionFlags{retentionDays, completedWorkflowRetentionDays, deadLetterRetentionDays}
	var br retentionBoundsResult
	if len(supplied) > 0 {
		br = supplied[0]
	} else {
		br = w.readRetentionBounds(f)
	}
	noRecorderLogged := false
	var events, cleared, completed, deadLettered, feedRows, feedHeads int64
	w.sweepOtherTenants("retention", func(ctx context.Context, tenantID string, st engine.WorkflowStore) (int64, error) {
		windows := w.tenantRetentionWindows(ctx, st, f, br, tenantID)
		var first error
		note := func(err error) {
			if err != nil && first == nil {
				first = err
			}
		}
		if windows.Events.On {
			cutoff := windows.Events.cutoff(sweptAt)
			note(w.retentionArm(ctx, st, engine.RetentionArmEvents, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
				n, err := st.DeleteExpiredEvents(ctx, cutoff)
				events += n
				c, clearErr := st.ClearExpiredCompactionState(ctx, cutoff)
				cleared += c
				return n, &c, errors.Join(err, clearErr)
			}))
		}
		if windows.Completed.On {
			cutoff := windows.Completed.cutoff(sweptAt)
			note(w.retentionArm(ctx, st, engine.RetentionArmCompleted, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
				n, err := st.DeleteCompletedWorkflows(ctx, cutoff)
				completed += n
				return n, nil, err
			}))
		}
		if windows.DeadLetter.On {
			cutoff := windows.DeadLetter.cutoff(sweptAt)
			note(w.retentionArm(ctx, st, engine.RetentionArmDeadLettered, cutoff, sweptAt, &noRecorderLogged, func() (int64, *int64, error) {
				n, err := st.DeleteDeadLetteredWorkflows(ctx, cutoff)
				deadLettered += n
				return n, nil, err
			}))
		}
		if sweepFeed {
			if sw, ok := st.(engine.ChangeFeedSweeper); ok {
				r, err := sw.SweepChangeFeed(ctx)
				feedRows += r.RowsDeleted
				feedHeads += r.HeadsDeleted
				note(err)
			}
		}
		return 0, first
	})
	if feedRows > 0 || feedHeads > 0 {
		w.logger.InfoContext(w.ctx, "retention: swept the change feed of other tenants", "worker_id", w.id, "rows", feedRows, "heads", feedHeads)
	}
	if events > 0 {
		w.Metrics.RecordEventsDeleted(w.ctx, events)
		w.logger.InfoContext(w.ctx, "retention: deleted expired event rows of other tenants", "worker_id", w.id, "count", events)
	}
	if cleared > 0 {
		w.Metrics.RecordCompactionStateCleared(w.ctx, cleared)
		w.logger.InfoContext(w.ctx, "retention: cleared compaction state of other tenants", "worker_id", w.id, "count", cleared)
	}
	if completed > 0 {
		w.Metrics.RecordWorkflowsPurged(w.ctx, completed)
		w.logger.InfoContext(w.ctx, "retention: deleted completed workflow rows of other tenants", "worker_id", w.id, "count", completed)
	}
	if deadLettered > 0 {
		w.logger.InfoContext(w.ctx, "retention: deleted dead-lettered workflows of other tenants", "worker_id", w.id, "count", deadLettered)
	}
}

func (w *Worker) memoryCleanupLoop(maxSamples int) {
	defer w.wg.Done()
	w.healthTracker.setInterval("memory_cleanup", 10*time.Minute)
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-w.getLoopCtx("memory_cleanup").Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("memory_cleanup")
			w.cleanupMemorySamplesOnce(maxSamples)
		}
	}
}

// cleanupMemorySamplesOnce is one tick of memoryCleanupLoop, extracted so a test
// can drive it without a ticker.
//
// RecordWorkflowMemory persists each sample to the store of the tenant the
// workflow belongs to (see memory_sample_is_persisted_to_the_workflows_tenant_test.go),
// and this loop trimmed only the worker's own tenant's, so every other tenant's
// workflow_memory_samples grew without bound (cleat#3572). The other tenants are
// trimmed through their own stores, after the worker's own answered.
func (w *Worker) cleanupMemorySamplesOnce(maxSamples int) {
	mcStart := time.Now()
	deleted, err := w.store.CleanupMemorySamples(w.ctx, maxSamples)
	if err != nil {
		w.logger.ErrorContext(w.ctx, "memory cleanup error", "worker_id", w.id, "error", err)
		w.Metrics.RecordBackgroundLoop(w.ctx, "memory_cleanup", "error")
		w.Metrics.SetBackgroundLoopDuration(w.ctx, "memory_cleanup", time.Since(mcStart).Seconds())
		return
	}
	deleted += w.sweepOtherTenants("memory cleanup", func(ctx context.Context, _ string, st engine.WorkflowStore) (int64, error) {
		return st.CleanupMemorySamples(ctx, maxSamples)
	})
	if deleted > 0 {
		w.logger.InfoContext(w.ctx, "memory cleanup: removed old samples", "worker_id", w.id, "count", deleted)
		w.Metrics.SetBackgroundLoopItemsProcessed(w.ctx, "memory_cleanup", deleted)
	}
	w.Metrics.RecordBackgroundLoop(w.ctx, "memory_cleanup", "ok")
	w.Metrics.SetBackgroundLoopDuration(w.ctx, "memory_cleanup", time.Since(mcStart).Seconds())
}

// updateDispatchLoop and dispatchPendingUpdates lived here until updates were
// implemented end to end. Both are gone, and it is worth recording why rather
// than only that.
//
// The loop was a 5-second ticker over w.inflight, which is populated only for
// the lifetime of ONE SEGMENT -- executeWorkflow stores the entry on claim and
// deletes it on return. Segments run in tens to hundreds of milliseconds, so
// the delivery condition was "the ticker happens to fire mid-segment", which is
// a fraction of a percent of wall-clock time for a busy workflow and exactly
// zero for one waiting on a sleep, a signal, a promise or a child. Measured on
// PostgreSQL: 5 runs, 0 dispatched (cleat#849).
//
// Even in the lucky case it delivered nothing, because it called
// Engine.DispatchUpdate, which needed an updateHandler that nothing ever
// configured -- so the request would have been completed with "no update
// handler configured for this engine" and the caller's promise REJECTED. A fix
// for the scheduling alone, verified by "the request is no longer pending",
// would have read as success while delivering nothing.
//
// That hook is gone too: WithUpdateHandler and Engine.DispatchUpdate were
// exported API with no caller outside their own tests, and keeping them meant
// keeping two names that read as the update path and are not.
//
// Updates are now delivered inside the segment, by the guest, at dispatch
// points -- see cleat.HostCallsImpl.DispatchUpdates and engine/updater.go.
// Nothing polls from outside the workflow any more, which is what lets the
// delivery be an event in the history and therefore replayable.

// loadWASM returns the raw WASM bytes for one tenant's workflow definition.
//
// # It takes the store rather than using w.store, and that is the whole point
//
// Every other read and write in executeWorkflow goes through execStore, the
// store resolved for the WORKFLOW's tenant. This call did not, and it was the
// only one that did not. That matters more here than it would almost anywhere
// else, because PostgresStore.LoadWASM's statement is
//
//	SELECT wasm_bytes FROM workflow_defs WHERE name = $1 AND version = $2
//
// with no tenant predicate at all (engine/store_deployment.go). Isolation is
// entirely row-level security, and the RLS tenant is a property of the store
// instance -- setRLSOnTx interpolates s.tenantID (engine/db.go) -- not of the
// context. So reading through the worker's own store filtered every other
// tenant's definition out, ErrNoRows became "wasm not found", and the run was
// failed terminally. Every workflow belonging to a tenant other than the
// worker's died that way, while its history, state and trace were being
// written correctly through the right store. cleat#1931.
//
// # cacheTenant is not always the workflow's tenant
//
// storeForTenant returns the worker's own store when the workflow's tenant is
// unset, so for those rows the bytes come from w.storeTenantID's store and
// must be cached under that id. Keying on the workflow's "" instead would
// file one worker's definitions under a name that means "whoever asked",
// which is the same collision in a smaller costume.
func (w *Worker) loadWASM(store engine.WorkflowStore, cacheTenant, defName string, defVersion int) ([]byte, error) {
	// THE TENANT IS IN THE KEY. Without it the two caches below answer a
	// lookup of ("orders", 1) with whichever tenant stored those bytes first,
	// and definition names are caller-chosen. Note the ordering hazard: the
	// caches are consulted BEFORE the store, so routing the store correctly
	// without also keying the caches would convert the failure above into a
	// silent cross-tenant execution -- strictly worse. Both halves are one
	// change for that reason.
	key := wasmCacheKey(cacheTenant, defName, defVersion)

	// Check in-memory cache first.
	//
	// THE ENTRY IS VALIDATED AGAINST THE STORE'S CONTENT, NOT ITS LENGTH
	// (cleat#3516). It was validated by length alone, so a replacement of the
	// same size was served stale for as long as the process lived, and the
	// deliberate replacement cleat#3497 allows (`--force`) did not take effect
	// on a worker that had loaded the version.
	//
	// The length stays as the check on every hit, because it is cheap (Postgres
	// answers it from the TOAST header). The digest costs a read of the whole
	// row, so it is asked for at most once per wasmRevalidateInterval per key.
	// That interval is the longest a same-length replacement can go unnoticed.
	memoryWasStale := false
	if cached, ok := w.wasmCache.get(key); ok {
		dbLen, err := store.GetWASMLength(w.ctx, defName, defVersion)
		switch {
		case err != nil:
			// The store cannot be asked, so serve what we have, as before.
			w.Metrics.RecordWasmCacheHit(w.ctx)
			return cached, nil
		case dbLen != int64(len(cached)):
			w.logger.InfoContext(w.ctx, "WASM cache stale, reloading", "worker_id", w.id, "key", key, "reason", "length")
			w.wasmCache.remove(key)
			memoryWasStale = true
		default:
			digest, checkedAt := w.wasmCache.verification(key)
			now := time.Now()
			if digest != "" && now.Sub(checkedAt) < wasmRevalidateInterval {
				w.Metrics.RecordWasmCacheHit(w.ctx)
				return cached, nil
			}
			stored, loaded, derr := w.storedWASMDigest(store, defName, defVersion)
			if derr != nil {
				w.Metrics.RecordWasmCacheHit(w.ctx)
				return cached, nil
			}
			if digest == "" {
				digest = engine.WASMDigest(cached)
			}
			if stored == digest {
				w.wasmCache.markChecked(key, digest, now)
				w.Metrics.RecordWasmCacheHit(w.ctx)
				return cached, nil
			}
			w.logger.InfoContext(w.ctx, "WASM cache stale, reloading", "worker_id", w.id, "key", key, "reason", "content")
			w.wasmCache.remove(key)
			memoryWasStale = true
			if loaded != nil {
				return w.adoptWASM(key, cacheTenant, defName, defVersion, loaded), nil
			}
		}
	}

	// Check disk cache before going to the database.
	//
	// The disk index maps (tenant, name, version) to the hash of the bytes
	// that were stored when it was written, so it survives a replacement and
	// answers with the old bytes. It is therefore checked against the store
	// before it is trusted. The check is a read of the whole row, once per
	// memory miss, which is the price of not downloading the bytes it would
	// replace. If the store cannot be asked, the disk bytes are served, as
	// they were before. It is skipped when the memory entry was just found
	// stale: the index still names the same old bytes, and asking again would
	// hash the row a second time to be told so.
	if w.wasmDiskCache != nil && !memoryWasStale {
		if cached := w.wasmDiskCache.LookupDef(cacheTenant, defName, defVersion); cached != nil {
			w.Metrics.RecordWasmCacheMiss(w.ctx)
			stored, loaded, derr := w.storedWASMDigest(store, defName, defVersion)
			switch {
			case derr != nil:
				w.wasmCache.put(key, cached)
				return cached, nil
			case stored == engine.WASMDigest(cached):
				w.wasmCache.putVerified(key, cached, stored, time.Now())
				return cached, nil
			case loaded != nil:
				return w.adoptWASM(key, cacheTenant, defName, defVersion, loaded), nil
			}
			w.logger.InfoContext(w.ctx, "WASM disk cache stale, reloading", "worker_id", w.id, "key", key)
		}
	}

	w.Metrics.RecordWasmCacheMiss(w.ctx)

	wasmBytes, err := store.LoadWASM(w.ctx, defName, defVersion)
	if err != nil {
		return nil, err
	}

	return w.adoptWASM(key, cacheTenant, defName, defVersion, wasmBytes), nil
}

// wasmRevalidateInterval is how often a cached definition is compared with the
// store by content. A variable so a test can set it to zero.
var wasmRevalidateInterval = 5 * time.Second

// storedWASMDigest returns the digest of the bytes the store holds for a
// definition. A store that can hash in the database does so; any other is asked
// for the bytes, which are returned too so a mismatch does not read them twice.
func (w *Worker) storedWASMDigest(store engine.WorkflowStore, defName string, defVersion int) (digest string, loaded []byte, err error) {
	if d, ok := store.(engine.WASMDigester); ok {
		digest, err = d.GetWASMDigest(w.ctx, defName, defVersion)
		return digest, nil, err
	}
	loaded, err = store.LoadWASM(w.ctx, defName, defVersion)
	if err != nil {
		return "", nil, err
	}
	return engine.WASMDigest(loaded), loaded, nil
}

// adoptWASM files bytes just read from the store in both caches, with the
// digest of what was read, and returns them.
func (w *Worker) adoptWASM(key, cacheTenant, defName string, defVersion int, wasmBytes []byte) []byte {
	// Store to disk cache for future restarts. StoreDef repoints the index at
	// these bytes, which is what makes a replacement outlive a restart.
	if w.wasmDiskCache != nil {
		w.wasmDiskCache.StoreDef(cacheTenant, defName, defVersion, wasmBytes)
	}
	w.wasmCache.putVerified(key, wasmBytes, engine.WASMDigest(wasmBytes), time.Now())
	return wasmBytes
}

func (w *Worker) waitForDB() {
	backoff := 500 * time.Millisecond
	for i := 0; i < 20; i++ {
		select {
		case <-w.ctx.Done():
			return
		default:
		}
		if w.ctx.Err() != nil {
			return
		}

		if _, err := w.store.ClaimWorkflow(w.ctx, ""); err == nil || !isConnectionError(err) {
			// DB is back (or claim returned no work, which means DB is reachable).
			w.logger.InfoContext(w.ctx, "DB connection re-established", "worker_id", w.id)
			return
		}

		w.logger.WarnContext(w.ctx, "DB reconnect attempt failed", "worker_id", w.id, "attempt", i+1, "delay", backoff)
		time.Sleep(backoff)
		backoff = time.Duration(math.Min(float64(backoff*2), 10e9))
	}
}

// recordTerminalFailure writes the terminal failure for wf and records the
// failure metrics -- but only if the fenced write actually applied.
//
// Every terminal store write is fenced on (assigned_to, generation). A lost
// fence is not an error: it means this worker stalled long enough to be
// reaped, another worker legitimately reclaimed the workflow, and the store
// correctly refused this worker's write. What was missing was any caller
// noticing. Two things went wrong as a result:
//
//   - the failure was invisible. Nothing logged it, so a worker losing every
//     race looked identical to one doing its job.
//   - RecordWorkflowFailed was emitted *before* the store call, so a workflow
//     the new owner goes on to complete successfully was still counted as
//     failed. The failure counter disagreed with the database.
//
// Metrics are therefore recorded after the write, conditional on it applying.
// The precedent is the two call sites that already handled ErrFenceLost (the
// ContinueAsNew and FinalizeWorkflowSegment paths): debug-log and return,
// having done nothing. See IMPROVEMENT-PLAN.md 1.2.
// failStrandedUpdates rejects every update request still pending against a
// workflow that has just reached a terminal status, and rejects the promise
// each one carries.
//
// A pending update is dispatched only while its workflow is mid-segment (see
// dispatchPendingUpdates and IMPROVEMENT-PLAN 3.238). Once the workflow is
// done, failed or terminated there is no future segment, so a request left
// pending at that moment can never be handled -- and the caller is holding the
// promise_id the API handed back with its 202, waiting on a promise nothing
// will ever settle. Rejecting it turns a permanent silent hang into an answer.
//
// Composed from GetPendingUpdateRequests + CompleteUpdateRequest +
// RejectPromise rather than added as a store method. All three are already on
// engine.WorkflowStore, so this needs no SQL and no per-dialect work -- the
// same reasoning as SendSignalAndWait becoming a composite in §3.220.
//
// Errors are logged and not returned. The workflow's terminal status is
// already committed; failing to tidy a stranded request must not change what
// happened to the workflow, and there is no caller here that could act on it.
func (w *Worker) failStrandedUpdates(wf *engine.WorkflowInstance, terminalStatus string) {
	ctx := context.Background()
	st, release := w.storeFor(wf)
	defer release()
	if st == nil {
		return
	}

	updates, err := st.GetPendingUpdateRequests(ctx, wf.ID)
	if err != nil {
		w.logger.ErrorContext(ctx, "error fetching pending updates to strand",
			"worker_id", w.id, "workflow_id", wf.ID, "error", err)
		return
	}
	if len(updates) == 0 {
		return
	}

	// cleat#4551 (READ from RejectPromise's signature and PromiseInfo, not run): the reason starts with a stable code and the terminal status,
	// `update_stranded status=<status>: `, then the prose, unchanged. A prefix
	// because a promise's rejection is one string (RejectPromise's errMsg,
	// PromiseInfo.ErrorMsg) and has no field for a code; engine/updater.go's
	// "the update ran but its outcome could not be stored: " is the precedent.
	reason := fmt.Sprintf("update_stranded status=%s: workflow %s reached terminal status %q with this update still pending, "+
		"so it can never be handled", terminalStatus, wf.ID, terminalStatus)

	// upd.RequestID, not upd.UpdateName. cleat#1416 made a name reusable, so a
	// workflow can strand SEVERAL requests sharing one -- and completing by
	// name would close all of them on the first iteration while rejecting only
	// the first promise, leaving the rest of these callers holding a promise
	// nothing settles. That is the failure this sweep exists to prevent, so it
	// would have been this loop reintroducing it.
	for _, upd := range updates {
		if cErr := st.CompleteUpdateRequest(ctx, wf.ID, upd.RequestID, "", reason); cErr != nil {
			w.logger.ErrorContext(ctx, "error failing stranded update",
				"worker_id", w.id, "workflow_id", wf.ID,
				"update_name", upd.UpdateName, "request_id", upd.RequestID, "error", cErr)
			continue
		}
		if upd.PromiseID == "" {
			continue
		}
		// RejectPromise is keyed by promise ID alone and reports not-found
		// rather than silently succeeding (#818). A promise already settled by
		// some other path is not overwritten (cleat#4662): it answers
		// ErrPromiseAlreadySettled, which is the expected no-op here and is not
		// logged as an error.
		if rErr := st.RejectPromise(ctx, upd.PromiseID, reason); rErr != nil && !errors.Is(rErr, engine.ErrPromiseAlreadySettled) {
			w.logger.ErrorContext(ctx, "error rejecting stranded update promise",
				"worker_id", w.id, "workflow_id", wf.ID, "update_name", upd.UpdateName,
				"promise_id", upd.PromiseID, "error", rErr)
		}
	}
	w.logger.InfoContext(ctx, "failed stranded update requests",
		"worker_id", w.id, "workflow_id", wf.ID, "terminal_status", terminalStatus, "count", len(updates))
}

// notifyTerminal performs the three side effects every settled workflow owes,
// regardless of which of the four terminal code paths produced the outcome:
// waking any parent awaiting this run, failing stranded update requests, and
// telling finalize observers (jobqueue, currently the only implementer of
// plugin.HasFinalizeObserver) the real status. cleat#1976.
//
// Before this, three of the four terminal paths reached only some of the
// three: the normal finalize path did all three but gated every one of them
// on `finalStatus == "done" || finalStatus == "failed"`, when finalStatus
// there is never "failed" -- so that half of every gate was dead. The
// terminal-failure path (recordTerminalFailureWithHistory) failed stranded
// updates but never woke the parent or notified observers, which is why
// jobqueue's abandonment sweep -- not ObserveFinalize -- was what eventually
// marked a failed run's job row, and marked it 'abandoned' rather than
// 'failed'. The panic path (releaseOrFail) did none of the three. Only
// finishDeferPhase did parent-wake and stranded-updates but never observers.
//
// finalStatus is passed straight to observers rather than narrowed to
// "done"/"failed": workflow_instances.status has five terminal values in
// production (engine/store_lifecycle.go's own census -- 'done', 'failed',
// 'dead_lettered', 'terminated', 'cancelled'), and an observer that only
// ever saw two of them could not tell a dead-lettered run from an ordinary
// failure, which is exactly the ambiguity jobqueue's own status column
// exists to remove. See jobqueue's ObserveFinalize for how it maps the
// other three.
func (w *Worker) notifyTerminal(wf *engine.WorkflowInstance, finalStatus string) {
	select {
	case w.parentWakeCh <- struct{}{}:
	default:
	}

	w.failStrandedUpdates(wf, finalStatus)

	for _, obs := range w.finalizeObservers {
		if obsErr := obs.ObserveFinalize(context.Background(), wf.ID, finalStatus); obsErr != nil {
			w.logger.ErrorContext(context.Background(), "finalize observer failed",
				"worker_id", w.id, "workflow_id", wf.ID, "plugin", obs.Info().Name, "error", obsErr)
		}
	}
}

// classifyTerminalErrorCode upgrades an unclassified terminal failure to
// retries_exhausted when the engine's own signal says that is what happened.
//
// Extracted so it can be tested as a rule rather than mirrored in a test file:
// a copy of a rule passes happily after the rule changes.
func classifyTerminalErrorCode(errorCode string, deadLettered bool) string {
	// "timeout" is replaced too, and "unknown" is not the only code that gets
	// it: the engine labels a workflow-deadline expiry timeout (cleat#3752), but a
	// run dead-lettered because its last call exhausted its retries was routed on
	// THAT, and the dead-letter queue is triaged by the reason it routed there.
	// The deadline is the terminal cause only when nothing more specific was
	// already recorded.
	if deadLettered && (errorCode == engine.ErrUnknown.String() || errorCode == engine.ErrTimeout.String()) {
		return engine.ErrRetriesExhausted.String()
	}
	return errorCode
}

// classifyTerminalFailure decides whether a terminal failure is dead-lettered and what error code it carries. One
// function for the immediate write (writeTerminalFailure) and the two-phase mark (markKilledRunForItsDefers), so a run
// that owes defers is classified exactly as one that does not.
func classifyTerminalFailure(errorCode string, eligibleForDLQ bool, history []engine.EventRecord) (string, bool) {
	deadLettered := eligibleForDLQ && endedOnAnExhaustedCall(history)
	return classifyTerminalErrorCode(errorCode, deadLettered), deadLettered
}

// markKilledRunForItsDefers routes a failed COMPONENT run that was killed with its defers still owed through a defer
// segment, and reports whether it did (cleat#4079). On true the caller writes nothing more: the run is 'terminating', its
// outcome and error are recorded, and it will be claimed again to run its cleanup on a fresh instance.
//
// Why it exists. A killed component instance is trapped and cannot be re-entered, and a fresh instance does not hold the
// closures, so the cleanup can only run by REPLAYING the run's history on a new instance and stopping at its last stoppable
// event (engine.WithStopAtLastStoppable), which is a defer segment. The two-phase transition already carries one: mark the
// outcome now, run the segment, then FinalizeDeferPhase applies the outcome.
//
// The outcome is classified here, once, by the same rule as an immediate failure (classifyTerminalFailure), so a killed run
// that exhausted a call and was then killed in a loop is still dead-lettered, and keeps its retention.
//
// It returns false, and the caller falls back to the immediate terminal write, when the engine says the run owes nothing, the
// store cannot mark a defer phase, or the mark failed for a reason other than a lost fence. In the last case the run still
// fails, as it did before; only the cleanup is lost, and the log says so.
func (w *Worker) markKilledRunForItsDefers(wf *engine.WorkflowInstance, eng *engine.Engine, errMsg, errorCode, errorOp string, history, resultHistory []engine.EventRecord, queryState map[string]string) bool {
	if eng == nil || !eng.KilledWithDefersOwed() || w.shuttingDown() {
		return false
	}
	st, release := w.storeFor(wf)
	defer release()
	ctx := context.Background()

	dps, ok := st.(engine.DeferPhaseFailureMarker)
	if !ok {
		w.logger.WarnContext(ctx, "a killed run owes defers but its store cannot mark a defer phase; failing it without the cleanup",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return false
	}

	errorCode, deadLettered := classifyTerminalFailure(errorCode, true, resultHistory)
	status := "failed"
	if deadLettered {
		status = "dead_lettered"
	}
	var held []engine.EventRecord
	if len(resultHistory) > len(history) {
		held = resultHistory[len(history):]
	}

	err := dps.MarkFailureForDeferPhase(ctx, wf.ID, w.id, wf.Generation, engine.DeferPhaseFailure{
		Status: status, ErrorMsg: errMsg, ErrorCode: errorCode, ErrorOp: errorOp, QueryState: queryState,
	}, held)
	if errors.Is(err, engine.ErrFenceLost) {
		w.logger.DebugContext(ctx, "killed run: fence lost, the run was reassigned to another worker",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return true
	}
	if err != nil {
		w.logger.ErrorContext(ctx, "could not mark a killed run for its defer phase; failing it without the cleanup",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		return false
	}
	w.logger.InfoContext(ctx, "a killed run owes defers; marked for a defer segment on a fresh instance",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "outcome", status, "events_written", len(held))
	return true
}

// writeTerminalFailure writes a workflow's terminal failure, to the dead-letter
// queue or to 'failed'.
//
// eligibleForDLQ is the CALLER's answer to "could this failure be a retry
// exhaustion at all", and it is a parameter rather than something decided here
// because the two callers differ on it absolutely rather than by degree. The
// panic path cannot be one: a recovered panic is a crash, not a call that ran
// out of attempts.
//
// queryState is what the failing replay itself published via SetQueryState,
// if any -- nil for the paths that never ran a replay (a panic recovery, or a
// failure before the segment started). It is passed to both FailWorkflow and
// MoveToDeadLetterQueue, the same way and for the same reason: each store's
// UPDATE writes query_state = COALESCE(<param>, query_state), so a nil here
// leaves the column exactly as the last successfully-finalized segment left
// it, and a non-nil map is what THIS segment published before it failed.
// Before cleat#2650, MoveToDeadLetterQueue's UPDATE never touched query_state
// at all, so the final failing replay's own publishes -- the ones no earlier
// successful segment had a chance to persist -- were silently discarded on
// the dead-letter path. See cleat#2520.
func (w *Worker) writeTerminalFailure(wf *engine.WorkflowInstance, errMsg, errorCode, errorOp string, eligibleForDLQ bool, history []engine.EventRecord, queryState map[string]string) (applied, deadLettered bool) {
	st, release := w.storeFor(wf)
	defer release()
	ctx := context.Background()

	// SHUTDOWN NEVER WRITES A FAILURE (cleat#2285). This is first, ahead of the pending-terminal branch below,
	// because that branch is a write too: a defer phase cut off by shutdown must be released, not finalized
	// without its cleanup. If the worker's lifetime is cancelled, whatever ended this
	// run (an aborted durable call, a flush that lost its context, a finalize that could not begin) is the
	// worker going away, not the workflow failing. Recording it would make it permanent: the run is terminal,
	// no other worker reclaims it, and a rolling deploy loses every run in flight. So the run is released for
	// another worker to replay from its durable history, which is the at-least-once contract a SIGKILL
	// already has.
	//
	// The wide rule, deliberately, not "recognise the shutdown error": what a cancelled context turns into is
	// whatever the layer underneath reports (`context canceled`, or a driver's own wording, `pq: canceling
	// statement due to user request (57014)` was measured), and a test that matched one spelling would fail the
	// run on the next. A genuine failure that happens to coincide with shutdown is released too, and fails
	// again, for real, on the worker that picks it up.
	if w.shuttingDown() {
		w.logger.InfoContext(ctx, "worker shutting down: releasing the run for another worker instead of recording a failure",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", errMsg)
		w.releaseWorkflow(wf)
		return false, false
	}

	// A claim carrying a pending terminal outcome cannot be failed, because
	// its outcome was decided before it was claimed: this execution is the
	// defer phase of a terminate, and writing 'failed' over it would turn a
	// terminate into a failure on the strength of the cleanup going wrong.
	//
	// The guard lives here rather than in executeWorkflow's error branch
	// because it has to cover the failure paths that run BEFORE the segment
	// does -- no store for the tenant, history that would not load, WASM that
	// would not load, a version check, and the panic recovery. Every one of
	// them reaches a terminal failure through this function, and every one of
	// them is a defer phase that could not run rather than a workflow that
	// failed.
	//
	// It applies the recorded outcome rather than merely refusing, so a
	// workflow whose defer phase cannot start terminates now instead of
	// sitting in 'terminating' until its deadline.
	if wf.PendingTerminalStatus != "" {
		w.logger.WarnContext(ctx, "a defer phase could not run; applying the recorded terminal outcome without its cleanup",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
			"status", wf.PendingTerminalStatus, "error", errMsg)
		w.finishDeferPhase(wf, st, nil, nil, time.Now())
		return false, false
	}

	// Dead-lettering is decided by facts the ENGINE recorded -- what the last
	// durable act was, and how the engine classified it -- with no reading of
	// the error text at all.
	//
	// It was `strings.Contains(errMsg, "retries exhausted")` until cleat#902,
	// which was not laziness: engine/durablecalls.go knows retries were
	// exhausted but hands the error to the GUEST, which returns a plain string
	// out of its entry point, so no typed error survives to here.
	// EventRecord.RetriesExhausted is the channel that does survive.
	//
	// #902 still compared the terminal text against the recorded event to tie
	// the failure to a specific call. cleat#979 is why that had to go: it made
	// retention depend on the workflow author wrapping with %w. See
	// endedOnAnExhaustedCall for what replaced it and what it cannot tell.
	// ...and the same fact classifies the failure, which it did not before:
	// error_code was ALWAYS "unknown" on this path. cleat#1009.
	//
	// The producer is the gap, not the storage or the projection. The caller
	// derives its code with `errors.As(err, &ce)` against a *engine.CleatError
	// (setup.go, the execution-error branch), and that never matches here for
	// the reason the comment above gives: the engine's typed error is handed to
	// the GUEST, which returns a plain string out of its entry point. So the
	// assertion succeeds, the code stays ErrUnknown, and an operator asking
	// "why did this stop retrying" gets "unknown" for the one case the engine
	// knows the answer to.
	//
	// Only when the caller has nothing. A code that was genuinely classified --
	// ErrPermanent from a version check, ErrCancelled -- is information this
	// signal does not have, and overwriting it would trade a real answer for a
	// narrower one.
	//
	// Gated on `deadLettered` rather than on endedOnAnExhaustedCall alone, so
	// the code and the status always agree: a run dead-lettered for exhaustion
	// reads retries_exhausted, and the panic path -- which passes
	// eligibleForDLQ=false because a recovered panic is a crash rather than a
	// call that ran out of attempts -- keeps its own code.
	// Both of the facts above, from the one function the two-phase mark also calls (classifyTerminalFailure), so a run that owes
	// defers is classified exactly as one that does not.
	errorCode, deadLettered = classifyTerminalFailure(errorCode, eligibleForDLQ, history)

	var err error
	if deadLettered {
		err = st.MoveToDeadLetterQueue(ctx, wf.ID, w.id, wf.Generation, errMsg, errorCode, errorOp, queryState)
	} else {
		err = st.FailWorkflow(ctx, wf.ID, w.id, wf.Generation, errMsg, errorCode, errorOp, queryState)
	}

	if errors.Is(err, engine.ErrFenceLost) {
		w.logger.DebugContext(ctx, "terminal failure: fence lost, workflow reassigned to another worker",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return false, deadLettered
	}
	if err != nil {
		w.logger.ErrorContext(ctx, "terminal failure write failed, workflow stays claimed until its lease expires",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		return false, deadLettered
	}
	return true, deadLettered
}

// recordTerminalFailure is writeTerminalFailure plus the failure metrics the
// dispatch paths record, emitted only when the write applied.
// endedOnAnExhaustedCall reports whether the last durable thing this workflow
// did was a call the ENGINE classified as having exhausted its retries.
//
// RetriesExhausted is the typed half: only engine/durablecalls.go sets it, and
// only where its `exhausted` bool is true, so no other kind of call failure can
// satisfy it.
//
// POSITION IS THE OTHER HALF, and it used to be a text comparison against the
// terminal error. That is cleat#979: the engine's error reaches the workflow as
// a plain string, so requiring the terminal message to contain it required the
// GUEST to relay it -- `fmt.Errorf("...: %w", err)` was dead-lettered and
// `fmt.Errorf("could not reach the billing provider")` was not, for two
// workflows differing by one line. Reporting a failure in domain terms is what
// good error handling looks like, so the workflows written most carefully were
// the ones losing retention, and nothing on any side showed why.
//
// What actually separates "died of the exhaustion" from "caught it, recovered,
// and failed later for an unrelated reason" is not phrasing -- it is whether
// the workflow WENT ON TO DO MORE DURABLE WORK. If it did, there is a later
// event and the exhausted call is not the last thing that happened. If it did
// not, the run's last durable act was a call that ran out of attempts, which is
// exactly what an operator would want to redrive.
//
// THE LIMIT, STATED RATHER THAN LEFT TO BE FOUND. A workflow that catches the
// exhaustion, does no further durable work, and then fails on pure computation
// for a genuinely unrelated reason is indistinguishable from one that died of
// the exhaustion -- there is no third signal, and reading the guest's words is
// the thing being removed. So it is decided rather than detected, and it is
// decided toward RETENTION: a workflow wrongly held for redrive costs an
// operator one dismissal; one wrongly dropped costs the work.
// TestTheLimitOfWhatPositionCanTell asserts that choice on purpose.
func endedOnAnExhaustedCall(history []engine.EventRecord) bool {
	// Trailing defer-phase events are skipped, because they are not the
	// workflow going on to do more work -- they are its cleanup, and the rule
	// above is about the former. cleat#1155.
	//
	// A defer body's host calls are durable calls, deliberately: "a defer that
	// cannot call the host cannot release the lock it took"
	// (engine/defer_phase.go). So they land in the history AFTER the call that
	// ended the run, and before EventRecord.InDeferPhase existed there was
	// nothing to tell them apart from the body's own. The effect was precise
	// and backwards: a workflow whose cleanup touched the host -- the cleanup
	// worth having, the one that releases something -- moved itself OUT of the
	// dead-letter queue by cleaning up, and retention then deleted it.
	//
	// Only trailing ones. A defer that ran, and was then followed by more body
	// work, means the workflow carried on; that is the case this rule already
	// judges correctly and it must keep judging it the same way.
	//
	// Events written before cleat#1155 carry no flag, so this loop stops
	// immediately and the answer is exactly what it was. A workflow in flight
	// across the upgrade keeps the behaviour it started with, which is the
	// same compatibility retries_exhausted itself relies on.
	i := len(history) - 1
	for i >= 0 && history[i].InDeferPhase {
		i--
	}
	if i < 0 {
		// Every event was a defer. There is no body act to judge, which is not
		// the same as a body act that was not an exhaustion -- but it is not
		// an exhaustion either, and inventing one here would dead-letter a
		// workflow on the strength of its cleanup alone.
		return false
	}
	return history[i].RetriesExhausted
}

// defaultUnservableBackoff is how long a run waits before another worker may
// claim it, after one released it as unservable here. cleat#1710.
//
// Short, because the common case is a rolling deploy where a capable sibling is
// already running and the delay is pure latency on work that could proceed. It
// is not zero, because that would let the releasing worker win the same run
// back immediately and spin.
const defaultUnservableBackoff = 5 * time.Second

// releaseForAnotherWorker returns a claimed run to the queue because THIS
// worker cannot serve it. It is the counterpart to recordTerminalFailure for a
// pre-flight check that fails on a WORKER-LOCAL fact. cleat#1710.
//
// # The discriminator is where the fact lives, not how serious it is
//
// A pre-flight check fails for one of two reasons, and they want opposite
// verdicts:
//
//   - RUN-INTRINSIC -- a malformed definition, an input that cannot be decoded,
//     a def row that is wrong on its own terms. Every worker in the pool would
//     reach the same conclusion, so terminating is correct and releasing would
//     circulate a run that can never run. recordTerminalFailure stays right for
//     these.
//   - WORKER-LOCAL -- this worker's loaded plugins, this worker's WASM binary.
//     Another worker may well satisfy it, so the run is not doomed; this worker
//     is merely the wrong one. Terminating destroys work a sibling could have
//     done.
//
// Both pre-flight checks below are the second kind, and both used to do the
// first. `w.plugList` is what this process linked in; `wfMeta` is read from the
// binary this process loaded. During a rolling deploy those are exactly the
// facts that differ between workers, which is why a version change was a
// drain-and-replace operation rather than a rolling one -- not by anyone's
// decision, but as a consequence of claiming being blind to a condition that
// execution then treats as fatal.
//
// # What happens when the satisfying worker never arrives
//
// Stated because the failure this replaces was at least visible, and an
// unbounded release would trade it for a livelock.
//
// The run does not circulate hot. ReleaseWorkflow writes next_wake_at on the
// ROW, so the backoff applied here throttles the whole pool rather than just
// this worker: a run that nobody can serve costs one claim-and-release per
// backoff interval across the entire cluster, not one per worker. It stays
// 'ready', it keeps its history, and it is visible to ListWorkflows and to this
// log line, which names the unmet requirement.
//
// That is deliberately a QUIESCENT STUCK STATE rather than a terminal one, for the rollout window. A run nothing can serve today is served
// the moment a capable worker is deployed, which is the ordinary end of a rolling deploy; killing it at some attempt threshold would make
// the rollout window destroy exactly the work it is trying to preserve. The same argument, in the same direction, is already written down
// for ReclaimCount in engine/store_types.go: the count exists so an operator can SEE a loop, and is deliberately not a bound.
//
// Until cleat#4857 a plugin_check release was unbounded and added no counter. A run that NO worker in the pool could serve then cycled for
// ever, with only a per-worker, in-memory, throttled WARN to say so. Since cleat#4857 a plugin_check release is counted in the same UPDATE
// that releases the run (engine.PluginCheckReleaser), the claim reads the count back, and a claim that still finds a plugin missing after
// engine.MaxConsecutivePluginCheckReleases of them fails the run, naming every unmet dependency (plugin_check_bound.go). N is sized for the
// rollout window, about five minutes at the default backoff. The bound counts CLAIMS and nothing routes a claim by plugin, so it assumes
// the workers that have the plugin are not a small minority of the pool that claims; (1-f)^N is the chance N claims in a row all miss when a
// fraction f of them can serve the run (DERIVED, not measured). The run it fails ends `failed` and RetryWorkflow does not bring it back.
//
// plugin_check and capability_check are bounded, each by its own stored count. version_check, history_decrypt and compaction_state_decrypt
// stay unbounded, and a release for any other reason leaves both counts alone.
func (w *Worker) releaseForAnotherWorker(wf *engine.WorkflowInstance, reason, op string) {
	ctx := context.Background()
	if w.Metrics != nil {
		w.Metrics.RecordWorkflowRelease(ctx, op)
	}
	level := slog.LevelDebug
	if w.shouldWarnUnservable(wf.ID, op, time.Now()) {
		level = slog.LevelWarn
	}
	w.logger.Log(ctx, level,
		"this worker cannot serve this workflow; returning it to the queue for one that can",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"def_name", wf.DefName, "def_version", wf.DefVersion,
		"check", op, "reason", reason)

	if op == opPluginCheck {
		w.returnToQueueWith(wf, 0, func(ctx context.Context, st engine.WorkflowStore, until time.Time) error {
			return w.releaseCountingPluginCheck(ctx, wf, reason, st, until)
		})
		return
	}
	if op == opCapabilityCheck {
		w.returnToQueueWith(wf, 0, func(ctx context.Context, st engine.WorkflowStore, until time.Time) error {
			return w.releaseCountingCapabilityCheck(ctx, wf, reason, st, until)
		})
		return
	}
	w.returnToQueueAfterBackoff(wf)
}

// preflightCapabilityCheck is the claim-time backstop behind the deploy admission check (cleat#4946 slice 3c; design §9.9 item 3). It
// re-derives the run's required call.* ids from the module THIS worker loaded, checks them against THIS worker's own served set
// (w.servedCallIDs), and releases the run for a worker that serves them. It returns true when it handled the run (released or failed
// it) and the caller must stop.
//
// The cache is per blob, keyed exactly as loadWASM keyed the bytes the caller holds, so a require-set derivation happens once per
// distinct module rather than once per claim.
//
// An unmeasured required set skips the check entirely (design §9.10): the claim path re-derives exactly the set the deploy check saw, so
// the same reason applies here, and a component, a truncated module or an artefact newer than this worker's ABI is admitted and runs as
// today (a component is exempt from claim-time derivation). The counter is still cleared on that path: a claim that served the run -- judged or not
// -- is the strongest reset signal, and keeping the reset unconditional with respect to the check matches the plugin reset above it.
//
// w.servedCallIDs is deliberately NOT guarded against nil: a nil set behaves as an empty one, so a construction path that forgets the
// field fails loudly (every run is released) rather than silently disabling the backstop -- the "mechanism exists and is wired to
// nothing" class.
func (w *Worker) preflightCapabilityCheck(wf *engine.WorkflowInstance, startedAt time.Time, wasmBytes []byte, execStore engine.WorkflowStore) bool {
	ids, unmeasuredReason := w.wasmCache.requiredCallIDs(wasmCacheKey(w.cacheTenantFor(wf.TenantID), wf.DefName, wf.DefVersion), wasmBytes)
	if unmeasuredReason == "" {
		var missing []string
		for _, id := range ids {
			if !w.servedCallIDs[id] {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			if capabilityCheckExhausted(wf.CapabilityCheckReleases) {
				// cleat#4946: one of the two bounded exceptions to cleat#1710 (the other is plugin_check, cleat#4857). See capability_check_bound.go.
				w.failRunForCapabilityCheckExhausted(wf, startedAt, *wf.CapabilityCheckReleases, missing)
			} else {
				w.releaseForAnotherWorker(wf, "required capabilities this worker does not serve: "+strings.Join(missing, ", "), "capability_check")
			}
			return true
		}
	}
	// Pass, nothing required, or an unmeasured set: reset the count, skipping the write when the claim already read a 0.
	if n := wf.CapabilityCheckReleases; n == nil || *n != 0 {
		w.clearCapabilityCheckReleases(wf, execStore)
	}
	return false
}

// releaseForLimitsUnavailable returns a run to the queue because the engine
// could not read its limits (engine.ErrLimitsUnavailable, cleat#3565), with the
// same backoff an unservable run gets. The two differ in what they say: that
// run needs a worker that can serve it, and this one needs the database to
// answer a query, so the message must not send an operator looking for a
// missing worker.
//
// ERROR, rate-limited per run: every release of this kind is an execution that
// was refused rather than run under a bound it did not choose, and a
// deployment whose settings table stays unreadable stops running work here --
// which has to be visible.
func (w *Worker) releaseForLimitsUnavailable(wf *engine.WorkflowInstance, cause error) {
	ctx := context.Background()
	const op = "limits_unavailable"
	if w.Metrics != nil {
		w.Metrics.RecordWorkflowRelease(ctx, op)
	}
	level := slog.LevelDebug
	if w.shouldWarnUnservable(wf.ID, op, time.Now()) {
		level = slog.LevelError
	}
	w.logger.Log(ctx, level,
		"could not read this workflow's limits; returning it to the queue rather than running it under the worker's own",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"def_name", wf.DefName, "def_version", wf.DefVersion, "error", cause)
	w.returnToQueueAfterBackoff(wf)
}

// releaseForComponentCompileRefused returns a run to the queue because the precompile child that would have compiled its component or core module was killed, almost certainly by the container's
// memory limit, or (a core module only) ran past --component-precompile-timeout (engine.ErrComponentCompileRefused). The guest never ran, so there is no outcome to record; the run is released, not failed, and it may be served by a worker with more
// memory. It is released for the refusal's retry-after, which is also how long THIS worker refuses to start another child for that component or module.
//
// ERROR, rate-limited per run, and counted on cleat_workflow_releases_total{check="component_compile_refused"} with the memory limit, the compile mode and the reason (child_killed; low_headroom for an in-process compile the container had no memory left for; timeout for a core module whose child ran past --component-precompile-timeout) as labels: a deployment
// whose limit is too small for its component stops running that workflow here, and has to be able to see it.
func (w *Worker) releaseForComponentCompileRefused(wf *engine.WorkflowInstance, cause error) {
	ctx := context.Background()
	const op = "component_compile_refused"
	var ref *engine.ComponentCompileRefusedError
	retryAfter := time.Duration(0)
	attrs := []attribute.KeyValue{}
	if errors.As(cause, &ref) {
		retryAfter = ref.RetryAfter
		// STRINGS: the text exposition renders a label value with AsString, which is empty for an int or bool attribute.
		attrs = append(attrs, attribute.String("memory_limit_mib", strconv.FormatUint(ref.MemoryLimitBytes>>20, 10)),
			attribute.String("parallel_compilation", strconv.FormatBool(ref.ParallelCompilation)),
			attribute.String("reason", ref.ReasonLabel()))
	}
	if w.Metrics != nil {
		w.Metrics.RecordWorkflowRelease(ctx, op, attrs...)
	}
	level := slog.LevelDebug
	if w.shouldWarnUnservable(wf.ID, op, time.Now()) {
		level = slog.LevelError
	}
	// A component keeps its message verbatim; a core module names itself, and a timeout names the flag that bounded it.
	msg := "could not compile this workflow's component for want of memory; returning it to the queue rather than failing it"
	if ref != nil && ref.CoreModule {
		msg = "could not compile this workflow's core module for want of memory; returning it to the queue rather than failing it"
		if ref.Reason == engine.ComponentCompileRefusedTimeout {
			msg = "could not compile this workflow's core module within --component-precompile-timeout; returning it to the queue rather than failing it"
		}
	}
	w.logger.Log(ctx, level, msg,
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"def_name", wf.DefName, "def_version", wf.DefVersion, "retry_after", retryAfter.Round(time.Second), "error", cause)
	w.returnToQueueAfter(wf, retryAfter)
}

// returnToQueueAfterBackoff is the release both of the above end in: next_wake_at
// goes forward by the unservable backoff, so a run nothing can serve right now
// costs one claim-and-release per interval across the pool rather than a spin.
func (w *Worker) returnToQueueAfterBackoff(wf *engine.WorkflowInstance) {
	w.returnToQueueAfter(wf, 0)
}

// returnToQueueAfter releases wf with next_wake_at forward by the LONGER of the unservable backoff and at: a caller that knows how long a retry is pointless for says so, and the
// shared backoff is the floor so nothing releases with none.
func (w *Worker) returnToQueueAfter(wf *engine.WorkflowInstance, at time.Duration) {
	w.returnToQueueWith(wf, at, func(ctx context.Context, st engine.WorkflowStore, until time.Time) error {
		return st.ReleaseWorkflow(ctx, wf.ID, w.id, wf.Generation, until)
	})
}

// returnToQueueWith is returnToQueueAfter with the release itself supplied by the caller, so that the release reasons that are counted
// (plugin_check, cleat#4857, and capability_check, cleat#4946) can use a store call that adds to their stored count in the same UPDATE. The
// backoff, the lost-fence DEBUG and the "stays claimed" WARN are the same for every release.
func (w *Worker) returnToQueueWith(wf *engine.WorkflowInstance, at time.Duration, release func(ctx context.Context, st engine.WorkflowStore, until time.Time) error) {
	ctx := context.Background()
	st, done := w.storeFor(wf)
	defer done()
	backoff := w.unservableBackoff
	if backoff <= 0 {
		backoff = defaultUnservableBackoff
	}
	if at > backoff {
		backoff = at
	}
	err := release(ctx, st, time.Now().Add(backoff))
	if errors.Is(err, engine.ErrFenceLost) {
		// Another worker already has it, which is the outcome this function
		// exists to produce. Not a failure.
		w.logger.DebugContext(ctx, "release for another worker: fence already lost",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return
	}
	if err != nil {
		// The run stays claimed until its lease expires, and then the reaper
		// returns it -- slower than this release, but the same destination. It
		// is NOT terminated, which is the property that matters.
		w.logger.WarnContext(ctx,
			"could not return this workflow to the queue; it stays claimed until its lease expires",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
}

// unservableWarnEvery is how often one (workflow, check) pair is logged at WARN
// by releaseForAnotherWorker; the releases in between log at DEBUG.
const unservableWarnEvery = 5 * time.Minute

// shouldWarnUnservable reports whether this release should log at WARN: true
// the first time a (workflow, check) pair is seen and again once
// unservableWarnEvery has passed. Stale entries are swept opportunistically so
// the map does not outlive the runs it describes.
func (w *Worker) shouldWarnUnservable(workflowID, check string, now time.Time) bool {
	key := workflowID + "\x00" + check
	if v, ok := w.unservableWarned.Load(key); ok {
		if last, _ := v.(time.Time); now.Sub(last) < unservableWarnEvery {
			return false
		}
	}
	w.unservableWarned.Store(key, now)
	w.unservableWarned.Range(func(k, v any) bool {
		if last, _ := v.(time.Time); now.Sub(last) > 4*unservableWarnEvery {
			w.unservableWarned.Delete(k)
		}
		return true
	})
	return true
}

// recordTerminalFailure is the no-history form, for the failure paths that run
// BEFORE any segment does -- no store for the tenant, history that would not
// load, WASM that would not load. None of them can be a retry exhaustion,
// because none of them ran a durable call, so passing no history says exactly
// that rather than losing information.
//
// This list used to include "a version check". It does not any more, and the
// distinction is cleat#1710: the version and plugin pre-flight checks fail on
// facts local to THIS worker, so they release the run for a worker that can
// serve it rather than destroying it -- the plugin check for up to
// engine.MaxConsecutivePluginCheckReleases consecutive releases, after which
// the run is failed naming the unmet plugins (cleat#4857, plugin_check_bound.go).
// See releaseForAnotherWorker above for which side of that line a new
// pre-flight check belongs on.
func (w *Worker) recordTerminalFailure(wf *engine.WorkflowInstance, startedAt time.Time, errMsg, errorCode, errorOp string) {
	w.recordTerminalFailureWithHistory(wf, startedAt, errMsg, errorCode, errorOp, nil, nil)
}

// recordTerminalFailureWithHistory is the form used where a segment actually
// executed, so its history can answer whether a retry exhaustion is what ended
// the workflow.
//
// queryState is that same segment's replay result -- see writeTerminalFailure's
// doc comment for how it reaches whichever of FailWorkflow or
// MoveToDeadLetterQueue actually applies.
func (w *Worker) recordTerminalFailureWithHistory(wf *engine.WorkflowInstance, startedAt time.Time, errMsg, errorCode, errorOp string, history []engine.EventRecord, queryState map[string]string) {
	applied, deadLettered := w.writeTerminalFailure(wf, errMsg, errorCode, errorOp, true, history, queryState)
	if !applied {
		return
	}
	// "dead_lettered", not "failed", when the retry-exhaustion classifier
	// said so -- notifyTerminal passes this straight to finalize observers,
	// and jobqueue's ObserveFinalize records it as its own distinct status
	// rather than folding it into an ordinary failure. cleat#1976.
	status := "failed"
	if deadLettered {
		status = "dead_lettered"
	}
	w.notifyTerminal(wf, status)
	ctx := context.Background()
	w.Metrics.RecordWorkflowFailed(ctx, wf.DefName, "")
	w.Metrics.RecordWorkflowDuration(ctx, time.Since(startedAt), wf.DefName, "failed", "")
	if deadLettered {
		w.Metrics.RecordWorkflowsDeadLettered(ctx)
	}
}

// finishDeferPhase applies the terminal outcome that this workflow's first
// phase recorded, after its defer segment has run. IMPROVEMENT-PLAN 3.75
// step 2.
//
// It takes no status and no error. That is the property the whole two-phase
// transition rests on: the outcome was written to the row before this segment
// was claimed, and FinalizeDeferPhase reads it from there, so nothing that
// happens in the defer phase -- a trap, a timeout, a body that suspends, a
// worker that is fenced out -- can turn a terminate into a completion or a
// failure into a different failure. The segment's job is to run the cleanup and
// get out of the way.
//
// The events it appends are real, though, and they are the reason this is not
// just an UPDATE: a defer body's host calls are durable calls, and their event
// rows have to land in the same transaction as the terminal write.
func (w *Worker) finishDeferPhase(wf *engine.WorkflowInstance, execStore engine.WorkflowStore, history, resultHistory []engine.EventRecord, startedAt time.Time) {
	ctx := context.Background()

	dps, ok := execStore.(engine.DeferPhaseStore)
	if !ok {
		// Unreachable through any store that could have marked the phase --
		// TerminateWorkflow and the DeferPhaseStore pair are implemented
		// together, and engine asserts that at compile time. Said out loud
		// rather than ignored, because the failure it describes is a workflow
		// stuck in 'terminating' with nothing able to move it.
		w.logger.ErrorContext(ctx, "store cannot finalize a defer phase; this workflow stays in 'terminating' until its deadline",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return
	}

	var newEvents []engine.EventRecord
	if len(resultHistory) > len(history) {
		newEvents = resultHistory[len(history):]
	}

	err := dps.FinalizeDeferPhase(ctx, wf.ID, w.id, wf.Generation, newEvents)
	if errors.Is(err, engine.ErrFenceLost) {
		// Normal rather than exceptional here, and it has one more cause than
		// elsewhere: as well as the ordinary "reaped and reclaimed", the
		// reaper's ExpireDeferPhases takes a phase away from a worker still
		// grinding on it by bumping the generation. Either way the outcome has
		// been applied by whoever holds it now.
		w.logger.DebugContext(ctx, "defer phase: fence lost, the terminal outcome was applied by another owner",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return
	}
	if err != nil {
		// No recordTerminalFailure: this workflow's outcome is already
		// decided and writing a different one over it is the one thing this
		// path must not do. Leaving it in 'terminating' is correct and
		// bounded -- the deadline sweep applies the recorded outcome.
		w.logger.ErrorContext(ctx, "finalizing a defer phase failed; it stays in 'terminating' until its deadline",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		return
	}

	// The recorded outcome is now applied, so this workflow is terminal: wake
	// any parent awaiting it, fail any update still pending against it, and
	// tell finalize observers the real outcome -- previously the one thing
	// this path never did, so a job dispatched through a workflow that was
	// cancelled or force-terminated (both routed here, per
	// engine.WorkflowStore's TerminateWorkflow/CancelWorkflow doc comments)
	// never got a write-back and was only ever recovered by the abandonment
	// sweep, marked 'abandoned' rather than its real outcome. cleat#1976.
	w.notifyTerminal(wf, wf.PendingTerminalStatus)

	// A failure applied through the two-phase path is counted the way the immediate write counts it
	// (recordTerminalFailureWithHistory), which it never reached. That was invisible while only a terminate, a cancel and a
	// child of a terminating parent came through here; a killed component run (cleat#4079) is the first ordinary failure,
	// and without this it would drop out of the failed and dead-lettered counts. Side effect: a 'failed' outcome from a
	// force-fail or a terminating parent is counted now too, where it was not.
	if wf.PendingTerminalStatus == "failed" || wf.PendingTerminalStatus == "dead_lettered" {
		w.Metrics.RecordWorkflowFailed(ctx, wf.DefName, "")
		if wf.PendingTerminalStatus == "dead_lettered" {
			w.Metrics.RecordWorkflowsDeadLettered(ctx)
		}
	}
	w.Metrics.RecordWorkflowDuration(ctx, time.Since(startedAt), wf.DefName, wf.PendingTerminalStatus, "")
	w.logger.InfoContext(ctx, "defer phase complete; terminal outcome applied",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"status", wf.PendingTerminalStatus, "defer_events", len(newEvents))
}

// releaseWorkflow returns wf to the ready pool, treating a lost fence as the
// no-op it is: another worker owns the workflow, so there is nothing to
// release. See recordTerminalFailure for why this is not an error.
func (w *Worker) releaseWorkflow(wf *engine.WorkflowInstance) {
	st, release := w.storeFor(wf)
	defer release()
	ctx := context.Background()
	err := st.ReleaseWorkflow(ctx, wf.ID, w.id, wf.Generation, wf.NextWakeAt)
	if errors.Is(err, engine.ErrFenceLost) {
		w.logger.DebugContext(ctx, "release: fence lost, workflow reassigned to another worker",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return
	}
	if err != nil {
		w.logger.WarnContext(ctx, "release failed, workflow stays claimed until its lease expires",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
}

func (w *Worker) releaseOrFail(wf *engine.WorkflowInstance, errMsg string) {
	if errMsg == "" {
		w.releaseWorkflow(wf)
		return
	}
	// Deliberately not recordTerminalFailure: this path has no start time to
	// report a duration from.
	//
	// eligibleForDLQ is false and the code is no longer blank. The only caller
	// is the panic recovery in executeWorkflow, so errMsg here is always
	// "panic: <value>" -- and a panic is not a retry exhaustion. Until this
	// argument existed the routing was decided by whether the panic VALUE
	// happened to contain the words "retries exhausted", which is an accident
	// either way it lands. eligibleForDLQ=false short-circuits deadLettered to
	// always false, so there is nothing left to distinguish here.
	//
	// Until cleat#1976 this was the only one of the four terminal paths that
	// woke no parent, failed no stranded update, notified no finalize
	// observer, and recorded no workflows_failed_total: a workflow that
	// panicked left its parent waiting out its full timer, and its job (if
	// jobqueue-dispatched) recoverable only by the abandonment sweep, marked
	// 'abandoned' rather than 'failed'.
	applied, _ := w.writeTerminalFailure(wf, errMsg, engine.ErrUnknown.String(), "panic", false, nil, nil)
	if !applied {
		return
	}
	w.notifyTerminal(wf, "failed")
	w.Metrics.RecordWorkflowFailed(context.Background(), wf.DefName, "")
}

// dbServiceCaller implements engine.ServiceCaller for the worker.

// watchdogLoop periodically checks the health of all background loops.
// If a loop has not run within its expected interval, it is considered
// stale and gets restarted.
func (w *Worker) watchdogLoop() {
	defer w.wg.Done()
	w.healthTracker.setInterval("watchdog", w.healthCheckInterval)
	ticker := time.NewTicker(w.healthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-w.ctx.Done():
			return
		case <-ticker.C:
			w.healthTracker.recordRun("watchdog")

			stale := w.healthTracker.staleLoops()

			// Poison-pill: if the vast majority of loops are stale at once,
			// the worker is likely hung (GC storm, OS stall, etc.). Exit
			// cleanly and let external infrastructure restart the process.
			total := w.healthTracker.registeredCount()
			if len(stale) > 0 && total >= 3 && len(stale) >= (total*4/5) {
				w.logger.ErrorContext(w.ctx, "CRITICAL: loops stale, exiting for external restart", "worker_id", w.id, "stale", len(stale), "total", total)
				w.cancel()
				return
			}

			for _, name := range stale {
				if name == "watchdog" {
					// The watchdog cannot restart itself. A stale watchdog
					// entry indicates healthTracker state corruption.
					w.logger.WarnContext(w.ctx, "watchdog self-reported as stale", "worker_id", w.id)
					continue
				}
				w.logger.WarnContext(w.ctx, "watchdog: loop is stale, restarting", "worker_id", w.id, "loop", name)
				w.restartLoop(name)
			}

			// Report health metrics.
			lastRun, panicked, restarts := w.healthTracker.snapshot()
			for name, t := range lastRun {
				w.Metrics.SetBackgroundLoopLastRun(w.ctx, name, float64(t.Unix()))
			}
			for name, count := range restarts {
				w.Metrics.RecordBackgroundLoopRestart(w.ctx, name, int64(count))
			}
			for name := range panicked {
				_ = name // available for future alerting
			}
		}
	}
}

// restartLoop re-launches a background loop by name using the loopFuncs registry.
// restartLoop cancels the running loop (if any), waits for it to exit, then
// launches a replacement goroutine using a fresh per-loop context. This
// prevents goroutine leaks and double execution when the watchdog detects a
// stale loop.
func (w *Worker) restartLoop(name string) {
	w.loopMu.Lock()
	fn, ok := w.loopFuncs[name]
	var prev *loopContext
	if p, pok := w.loopCtxMap[name]; pok {
		prev = p
	}
	w.loopMu.Unlock()

	if !ok {
		w.logger.WarnContext(w.ctx, "watchdog: no restart function registered", "worker_id", w.id, "loop", name)
		return
	}

	// Re-check staleness atomically to avoid killing a loop that recovered
	// between the staleLoops() snapshot and this call (TOCTOU fix).
	if !w.healthTracker.isStale(name) {
		w.logger.InfoContext(w.ctx, "watchdog: loop recovered before restart", "worker_id", w.id, "loop", name)
		return
	}
	w.healthTracker.recordRestart(name)

	// Cancel the old loop context (if one exists) and wait for the old goroutine
	// to acknowledge cancellation via its done channel. Do this outside the lock
	// because the wait can take up to 5 seconds.
	if prev != nil {
		prev.cancel()
		select {
		case <-prev.done:
			// old goroutine exited cleanly
		case <-time.After(5 * time.Second):
			w.logger.WarnContext(w.ctx, "WATCHDOG: loop did not exit within 5s of cancellation", "worker_id", w.id, "loop", name)
		}
	}

	// Create a fresh per-loop context and done channel.
	ctx, cancel := context.WithCancel(w.ctx)
	done := make(chan struct{})
	w.loopMu.Lock()
	w.loopCtxMap[name] = &loopContext{ctx: ctx, cancel: cancel, done: done}
	w.loopMu.Unlock()

	w.wg.Add(1)
	go func() {
		defer close(done)
		defer cancel()
		w.withPanicRecovery(name, fn)()
	}()
	w.logger.InfoContext(w.ctx, "watchdog: restarted loop", "worker_id", w.id, "loop", name)
}

// The catch-up bound is now per-schedule (workflow_schedules.catch_up_limit,
// engine.DefaultCatchUpLimit when unset), which is what the package-level
// maxCatchUpFirings constant used to be. See engine.DefaultCatchUpLimit for
// why the default is what it is.

// scheduleAdvance computes the next firing instant after `scheduled`, and
// reports how many owed firings were DROPPED to stop the schedule falling
// further behind than maxCatchUpFirings.
//
// Advancing from `scheduled` rather than from `now` is the whole point: it is
// what lets a firing missed during an outage be delivered rather than silently
// forgotten. NextCronTimeIn(expr, now, loc) -- what this used to do -- jumps
// straight to the next future instant and loses every instant in between with
// nothing recording that it did.
//
// THE NORMAL BEHIND-CASE DROPS NOTHING. A schedule that is behind advances by
// exactly ONE interval, and the poll loop delivers the backlog one instant per
// tick until it catches up. That is what at-least-once means here, and it is
// why the second return value is 0 in every case except the bounded one.
//
// Only when the backlog exceeds maxCatchUpFirings does it give up, jump to the
// next future instant, and report a floor on how many it abandoned. The count
// is a floor rather than the exact number because establishing the exact number
// means walking the entire backlog, which for a per-minute schedule down for a
// week is 10,080 steps to produce a figure only used for a log line.
func scheduleAdvance(expr string, scheduled time.Time, loc *time.Location, now time.Time, catchUpLimit int) (next time.Time, droppedAtLeast int) {
	next = engine.NextCronTimeIn(expr, scheduled, loc)
	if !next.Before(now) {
		// Caught up: the next owed instant has not happened yet.
		return next, 0
	}

	// Behind. Find out by how much, but stop counting once past the bound --
	// the only thing the exact number beyond it would change is a log line.
	count := 0
	probe := next
	for count <= catchUpLimit && probe.Before(now) {
		advanced := engine.NextCronTimeIn(expr, probe, loc)
		if !advanced.After(probe) {
			// Defensive: an expression whose "next" does not advance would
			// spin here forever. NextCronTimeIn's daily fallback always
			// advances, so this is unreachable rather than expected -- but an
			// infinite loop inside a background daemon is not a failure mode
			// worth leaving to a proof.
			break
		}
		probe = advanced
		count++
	}

	if count > catchUpLimit {
		// Too far behind to walk out of. Resume in the future so the schedule
		// starts firing on time again instead of staying permanently behind
		// and re-entering this path on every tick.
		return engine.NextCronTimeIn(expr, now, loc), count
	}

	// Within the bound: step one interval and drop nothing.
	return next, 0
}

// cacheTenantFor names the tenant whose store storeForTenant will hand back
// for tenantID, which is what any cache over that store has to be keyed on.
// It has to track storeForTenant's own first condition; a second copy of that
// rule is why this is a function rather than an expression at the call site.
func (w *Worker) cacheTenantFor(tenantID string) string {
	if w.storeFactory == nil || tenantID == "" || tenantID == w.storeTenantID {
		return w.storeTenantID
	}
	return tenantID
}

// storeForTenant returns the store execution should write through for a
// workflow belonging to tenantID, and the release the caller must call when it
// is finished with it.
//
// With no factory configured there is nothing to route with, so the caller
// gets the worker's own store and executeWorkflow's scope check refuses
// anything outside it. That is the pre-routing behaviour, kept deliberately
// rather than silently degrading to "write it under whatever tenant we have".
//
// # RELEASE IS NOT OPTIONAL, AND IT IS NOT A POOL SHUTDOWN
//
// On MySQL and SQL Server the factory keeps a connection pool per tenant, and
// cleat#1928 gave those pools a reaper so a worker no longer holds one for
// every tenant it has ever served. The closer OpenStore returns is the lease
// that reaper honours: a pool with an outstanding lease is never evicted,
// however idle it looks. Skipping the release pins the pool forever -- which
// looks exactly like the leak the reaper was added to fix, with more code.
// Calling it early closes nothing; it says this caller is done.
//
// # Why there is no cache here any more
//
// There used to be a sync.Map of tenant -> store, on the grounds that OpenStore
// was expensive on the per-tenant-pool dialects. It is not: the pool is cached
// inside the factory, so a warm tenant's OpenStore is a struct allocation on
// every dialect. What the cache actually did was hold a store -- and therefore
// a pool -- for the life of the process, which is precisely what made the pools
// unreapable. Removing it leaves one lifetime instead of two.
//
// The one path where OpenStore was NOT free was PostgreSQL with a non-public
// schema, which issued CREATE SCHEMA IF NOT EXISTS per call; that is now
// latched after the first success. See engine.PostgresStoreFactory.OpenStore.
func (w *Worker) storeForTenant(tenantID string) (engine.WorkflowStore, func(), error) {
	if w.storeFactory == nil || tenantID == "" || tenantID == w.storeTenantID {
		// The worker's own store holds a lease for the life of the process,
		// taken where it was opened in main. Nothing to release here.
		return w.store, func() {}, nil
	}
	st, closer, err := w.storeFactory.OpenStore(w.ctx, tenantID, w.taskQueues...)
	if err != nil {
		return nil, func() {}, err
	}
	return st, func() { _ = closer.Close() }, nil
}

// storeFor is storeForTenant for the paths that cannot report an error: the
// terminal-failure and release helpers, which run when something has already
// gone wrong.
//
// executeWorkflow resolves the same tenant before any of them can run and
// fails the workflow if it cannot, so by the time one of these is reached the
// lookup is a cache hit. Falling back to w.store if that ever stops being true
// is the lesser evil -- a workflow stuck in `running` forever with no record
// of why is worse than a failure row under the wrong tenant, and the log line
// says which happened.
func (w *Worker) storeFor(wf *engine.WorkflowInstance) (engine.WorkflowStore, func()) {
	st, release, err := w.storeForTenant(wf.TenantID)
	if err != nil {
		w.logger.ErrorContext(context.Background(), "no tenant store on a failure path; falling back to the worker store",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
		return w.store, func() {}
	}
	return st, release
}

// reportCrossTenantCapability logs, once at startup, which mode this worker is
// actually in.
//
// Both cross-tenant paths degrade rather than fail: a missing grant narrows the
// worker instead of stopping it, which is the right default and is what the
// per-loop warnings say when they fire. What that leaves is an operator who set
// --claim-across-tenants, saw nothing, and cannot tell "it is working" from "it
// will tell me on the first tick, in a line that has already scrolled past".
//
// So this states the outcome in both directions, before either loop runs.
//
// It is a report and not a gate. Refusing to start would contradict the
// degradation the rest of this feature is built on, and would turn a revoked
// GRANT into an outage for the worker's own tenant, which was never affected.
//
// It does not check BYPASSRLS. That belonged to the widened admin.claim_workflows
// query #1926 retired, along with engine.PostgresStore.CheckCrossTenantCapability,
// which this comment named until the function it pointed at stopped existing.
func (w *Worker) reportCrossTenantCapability() {
	if !w.claimAcrossTenants {
		return
	}

	// ONE MECHANISM, so one answer. This used to report on two: the widened
	// query behind admin.claim_workflows, whose availability was a property of
	// the 023/024 grants, and the rotation, whose availability is a property
	// of this worker. The widened query is retired, so the grant questions are
	// gone with it -- including the warning about a missing 024, which on
	// managed PostgreSQL fired on every healthy worker forever and pointed at
	// a migration nobody there can apply.
	if err := w.rotatingClaimAvailability(); err != nil {
		w.logger.WarnContext(w.ctx,
			"claim-across-tenants is set but this worker cannot serve other tenants; "+
				"it will claim and fire cron for its own tenant only",
			"worker_id", w.id, "tenant_id", w.storeTenantID, "reason", err)
		return
	}
	// BOTH loops, said separately because they are bounded differently: the
	// claim serves a share of tenants per tick, the schedule read serves every
	// tenant every tick. See dueSchedulesByTenant for why that asymmetry is
	// deliberate.
	w.logger.InfoContext(w.ctx,
		"cross-tenant workflow claim is available by tenant rotation; no database grant is required",
		"worker_id", w.id, "tenant_id", w.storeTenantID,
		"tenants_per_tick", w.claimTenantsPerTick)
	w.logger.InfoContext(w.ctx,
		"cross-tenant due-schedule read is available by tenant rotation; no database grant is required",
		"worker_id", w.id, "tenant_id", w.storeTenantID)
}

// rotatingClaimAvailability reports whether this worker can serve tenants
// other than its own, with the same reasons claimRotating would give.
//
// Separate from claimRotating so that startup can answer the question without
// claiming anything, which is the difference between "it will tell you on its
// first tick" and "it told you before the loops began".
func (w *Worker) rotatingClaimAvailability() error {
	if w.storeFactory == nil {
		return fmt.Errorf("%w: no store factory to open per-tenant stores with", errRotatingClaimUnavailable)
	}
	if _, ok := w.store.(engine.TenantLister); !ok {
		return fmt.Errorf("%w: this store cannot enumerate tenants", errRotatingClaimUnavailable)
	}
	return nil
}

// dueSchedules reads the schedules that are ready to fire.
//
// With claimAcrossTenants set it reads every tenant's due schedules, one tenant
// at a time through a store scoped to that tenant (dueSchedulesByTenant) -- the
// half that makes a non-default tenant's cron actually fire. The claim lets the
// dispatch loop pick up another tenant's workflow; without this, nothing ever
// enqueues one for it to claim, because the loop that would fire the schedule
// cannot see the schedule.
//
// Each read happens under that tenant's own RLS context, so no tenant's
// schedules are ever visible to another's, and scheduleLoop resolves
// storeForTenant(sch.TenantID) before its first store call and runs the whole
// firing through that.
//
// A worker that cannot rotate -- no store factory, or a store that cannot
// enumerate tenants (MySQL, a sharded worker) -- warns once and falls back to
// its own tenant's schedules, the pre-existing behaviour, rather than failing
// the loop. This used to be a provisioning question (two migrations, two
// grants, either of which could be missing); it is now a property of the
// worker, so the answer is the same on every deployment of that shape.
func (w *Worker) dueSchedules() ([]engine.Schedule, error) {
	if w.claimAcrossTenants {
		// The per-tenant read is tried FIRST, and is the only mechanism, for
		// the same reason the rotating claim is: it needs no database-side
		// grant, so managed PostgreSQL -- where BYPASSRLS is ungrantable --
		// fires every tenant's cron like any other.
		//
		schedules, err := w.dueSchedulesByTenant()
		if !errors.Is(err, errRotatingClaimUnavailable) {
			return schedules, err
		}
		w.rotatingSchedulesUnavailableOnce.Do(func() {
			w.logger.WarnContext(w.ctx,
				"claim-across-tenants is set but this worker cannot read due schedules per "+
					"tenant; only this worker's own tenant's cron will fire",
				"worker_id", w.id, "tenant_id", w.storeTenantID, "reason", err)
		})
	}
	return w.store.GetDueSchedules(w.ctx)
}

// claimGeneral claims the next batch of runnable work.
//
// With claimAcrossTenants set it claims across tenants by rotation
// (claimRotating): one enumeration of the tenant list per tick, then up to
// --claim-tenants-per-tick distinct tenants, each with one first-round claim
// and at most one extra claim. Each claim and execution uses a store scoped to
// its own tenant (see storeForTenant).
//
// A worker that cannot rotate -- no store factory, or a store that cannot
// enumerate tenants -- falls back rather than failing (errRotatingClaimUnavailable,
// cmd/cleat-worker/rotating_claim.go). The flag says what the operator wants;
// the store says what the dialect and the deployment's grants can actually
// do, and those can disagree on a mixed fleet.
func (w *Worker) claimGeneral(limit int) ([]*engine.WorkflowInstance, error) {
	// Every claim path returns through here -- rotating, the fallback after
	// errRotatingClaimUnavailable, and the scoped claim -- so one deferred
	// record covers all three. It covers the ERROR returns too, deliberately: a
	// claim that is slow because the database is struggling is exactly the
	// latency an operator wants to see, and excluding it would make the metric
	// look healthiest at the moment it matters most.
	//
	// The name argument is empty because a batch claim has no single workflow.
	// RecordDispatchLatency already passes "" for the same reason. cleat#1317.
	claimStart := time.Now()
	defer func() { w.Metrics.RecordClaimLatency(w.ctx, time.Since(claimStart), "") }()

	if w.claimAcrossTenants {
		// The rotating claim is tried FIRST, and is the default, because it
		// needs no database-side grant: it enumerates tenants from
		// admin.tenants -- which carries no RLS -- and then claims within each
		// through that tenant's own store. Every deployment gets cross-tenant
		// dispatch and a fair share per tenant, instead of whoever has the
		// oldest backlog.
		//
		wfs, err := w.claimRotating(limit)
		if !errors.Is(err, errRotatingClaimUnavailable) {
			return wfs, err
		}
		// The rotation is unavailable as a STATIC property of this worker --
		// no store factory, or a store that cannot enumerate tenants -- so
		// this is one line, not one per tick. Claiming this worker's own
		// tenant is the honest fallback: it is what the worker can actually
		// do, and stopping instead would turn a narrowed worker into a dead
		// one.
		w.rotatingUnavailableOnce.Do(func() {
			w.logger.WarnContext(w.ctx,
				"claim-across-tenants is set but this worker cannot rotate; "+
					"claiming only this worker's own tenant",
				"worker_id", w.id, "tenant_id", w.storeTenantID, "reason", err)
		})
	}
	return w.store.ClaimWorkflows(w.ctx, w.id, limit)
}

// pluginDepProblems returns one text per unmet dependency, in plugin-name order, so that the error a run fails with (cleat#4857) names
// EVERY missing plugin and does so the same way on every call. the inline check it replaced returned the first problem it met, and map
// iteration order is random, so which one it named varied between runs. The two texts are unchanged. Extracted so that it can be tested at all:
// the behaviour it encodes had no test, which is how cleat#1260 survived.
func pluginDepProblems(workerPlugins, deps map[string]string) []string {
	names := make([]string, 0, len(deps))
	for name := range deps {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []string
	for _, pluginName := range names {
		requiredVersion := deps[pluginName]
		workerVersion, ok := workerPlugins[pluginName]
		if !ok {
			problems = append(problems, fmt.Sprintf(
				"missing plugin: workflow requires plugin %q version %s but it is not installed in this worker. Available plugins: %v",
				pluginName, requiredVersion, pluginNames(workerPlugins)))
			continue
		}
		// A CONSTRAINT, not a version, and this used to compare the two with
		// `!=`. cleat/version.go documents plugin_deps as "a JSON object
		// mapping plugin names to semver constraints" and gives
		// {"llm": ">=1.2.0", "blobstore": "~2.0.0"} as the example -- so the
		// documented form compared ">=1.2.0" against "1.3.0", found them
		// unequal, and failed the workflow with ErrPermanent. Seven of the
		// eight forms a workflow can write were rejected on a worker that
		// satisfied them; the only one that worked was a bare literal equal to
		// the installed version, which needs no constraint vocabulary at all.
		// cleat#1260.
		if !engine.VersionSatisfies(workerVersion, requiredVersion) {
			problems = append(problems, fmt.Sprintf(
				"plugin version mismatch: workflow requires plugin %q %s but worker has version %s",
				pluginName, requiredVersion, workerVersion))
		}
	}
	return problems
}

// checkHostBindingConfigured refuses a worker that was told to enforce host
// binding on a deployment that has configured no hostnames.
//
// WHY REFUSE RATHER THAN WARN. With --require-host-match set and
// tenant_domains empty, every authenticated request is answered 404 --
// correctly, by the middleware's own rule, since no host belongs to anyone.
// The operator sees a worker that starts cleanly and rejects all traffic, which
// reads as "cleat is broken" rather than "this is misconfigured".
//
// checkConnectionBudget is the precedent and the same argument: a budget the
// fixed pools cannot honour is refused at boot, because it cannot be honoured
// under any traffic. So is cleat#1581 in the negative -- the rate limiter warns
// and downgrades, and an operator who asked for a cluster-wide limit gets a
// per-process one with nothing but a log line to say so.
//
// It checks only that SOMETHING is configured. Whether the RIGHT hostnames are
// configured is not a question a worker can answer at boot.
func checkHostBindingConfigured(ctx context.Context, store *auth.TenantStore) error {
	n, err := store.CountTenantDomains(ctx)
	if err != nil {
		return fmt.Errorf("could not read tenant_domains: %w "+
			"(the table arrives in migration 080; run migrations before enabling this)", err)
	}
	if n == 0 {
		return fmt.Errorf("tenant_domains is empty, so every authenticated request would be " +
			"refused; register at least one hostname, or unset --require-host-match")
	}
	return nil
}

// secretKeyChecker is the part of *engine.SecretStore that checkSecretsUsable
// reads, named so a test can make the read fail. That is not hypothetical: the
// failure this check must not swallow is a read that errors (cleat#2123).
type secretKeyChecker interface {
	HasMasterKey() bool
	CountSecrets(ctx context.Context) (int, error)
	CheckKeyRing(ctx context.Context) (engine.SecretKeyCheck, error)
}

// checkSecretsUsable refuses a worker that would fail on first use.
//
// TWO WAYS A WORKER CAN FAIL ON ITS FIRST SECRET, and both are refusals at boot:
//
//  1. NO KEY, AND SECRETS EXIST. A deployment holding secrets and started
//     without CLEAT_SECRET_MASTER_KEY can do everything except the one thing the
//     secrets were for. The failure arrives later, from inside a plugin call, as
//     a workflow error with no obvious connection to a missing environment
//     variable -- on whichever workflow needs a credential first, which may be
//     hours after the deploy that dropped the variable.
//
//  2. A KEY RING THAT LACKS A VERSION STILL IN THE TABLE (cleat#1991). This is
//     the state specs/CleatKeyRotation.tla's S1 forbids -- a serving worker
//     holding a row it cannot open -- and the boot check is the mechanism that
//     keeps a NEW worker out of it: without it, retiring the old key while rows
//     still carry its version starts a worker that fails on the first
//     resolution. The model finds it in four states (BootCheck = FALSE). The
//     refusal names the missing version and how many rows carry it, because
//     those are what an operator needs to put the right key back.
//
// Rows still on a PREVIOUS key that the ring can open are not a refusal, since
// they work; they are a warning, because they are what has to be resealed
// before that key can be removed.
//
// A READ THAT ERRORS REFUSES, in both cases and with no override (cleat#2123).
// The rule here used to be "a count that errors is not fatal, because the table
// arrives in migration 080", which was true of the place the check ran -- BEFORE
// the migrations -- and is why the check never noticed that its read could not
// see the rows on PostgreSQL (it raised) or SQL Server (it returned 0): the error
// was read as "cannot tell" and the caller went on as though there were nothing
// to protect. A check that swallows the failure of its own measurement reports
// the same thing as a check that ran and found nothing.
//
// The call therefore sits AFTER the migrations (cmd/cleat-worker/main.go), where
// the table exists by construction, so an error here is a real inability to
// establish the answer.
func checkSecretsUsable(ctx context.Context, store secretKeyChecker, warn func(string)) error {
	if store == nil {
		return nil
	}
	if !store.HasMasterKey() {
		n, err := store.CountSecrets(ctx)
		if err != nil {
			return fmt.Errorf("CLEAT_SECRET_MASTER_KEY is not set and this worker could not "+
				"establish whether the database holds secrets: %w; refusing to start rather "+
				"than assume it holds none. Set the key, or fix the database access this read needs", err)
		}
		if n > 0 {
			return refuseSecrets(fmt.Errorf("%d secret(s) are stored and CLEAT_SECRET_MASTER_KEY is not set, "+
				"so every workflow that references one would fail at the plugin call; "+
				"set it, or remove the secrets", n))
		}
		return nil
	}

	chk, err := store.CheckKeyRing(ctx)
	if err != nil {
		return fmt.Errorf("this worker could not establish whether its secret keys can open every "+
			"stored secret: %w; refusing to start rather than assume they can", err)
	}
	if len(chk.Unopenable) > 0 {
		versions := make([]int, 0, len(chk.Unopenable))
		for v := range chk.Unopenable {
			versions = append(versions, v)
		}
		sort.Ints(versions)
		parts := make([]string, 0, len(versions))
		for _, v := range versions {
			parts = append(parts, fmt.Sprintf("%d secret(s) under key_version %d", chk.Unopenable[v], v))
		}
		return refuseSecrets(fmt.Errorf("%s, and no configured master key carries that version (configured: %v): "+
			"every workflow that references one would fail at the plugin call. Add the key that has "+
			"that version as CLEAT_SECRET_MASTER_KEY or CLEAT_SECRET_MASTER_KEY_PREVIOUS (with its "+
			"_VERSION), or do not remove it until `cleatctl reseal-secrets` has moved every row off it",
			strings.Join(parts, ", "), chk.Configured))
	}
	if warn != nil {
		versions := make([]int, 0, len(chk.OnPrevious))
		for v := range chk.OnPrevious {
			versions = append(versions, v)
		}
		sort.Ints(versions)
		for _, v := range versions {
			warn(fmt.Sprintf("%d secret(s) are still sealed under the previous key (key_version %d); they "+
				"resolve, but run `cleatctl reseal-secrets` before removing that key from the ring",
				chk.OnPrevious[v], v))
		}
	}
	return nil
}

// secretsRefusal marks a check failure that is a DEFINITE answer -- this worker
// cannot open something that is stored -- as opposed to a read that failed and
// leaves the question open. At startup both refuse; a worker that is already
// serving stops only on the first, because a database that cannot be read is
// failing everything else too and a stopped worker is not evidence of safety.
type secretsRefusal struct{ err error }

func (e *secretsRefusal) Error() string { return e.err.Error() }
func (e *secretsRefusal) Unwrap() error { return e.err }

func refuseSecrets(err error) error { return &secretsRefusal{err: err} }

// registerWithKeyCheck publishes this worker's key set and runs the secrets
// check as one span under the shared secret-key gate (engine.RegisterUnderKeyGate).
// It is the ONE place that pairs the two, used at startup and again after a
// lapse, because the model's obligation is that they are never separated.
func registerWithKeyCheck(ctx context.Context, registry *engine.WorkerRegistry, store *engine.SecretStore,
	reg engine.WorkerRegistration, warn func(string)) error {
	reg.SecretKeyVersions = store.KeyVersions()
	var checker secretKeyChecker
	if store != nil {
		checker = store
	}
	return registry.RegisterUnderKeyGate(ctx, reg, func(cctx context.Context) error {
		return checkSecretsUsable(cctx, checker, warn)
	})
}

// deploymentSecretGetter is the read-only slice of *engine.DeploymentSecretStore
// checkRequiredDeploymentSecrets needs, narrowed so the check can be exercised
// against a fake rather than a real database.
type deploymentSecretGetter interface {
	GetDeploymentSecret(ctx context.Context, name string) (string, error)
}

// checkRequiredDeploymentSecrets refuses to start if any already-healthy
// plugin's required deployment secret (plugin.HasRequiredDeploymentSecrets,
// cleat#1992 part 1) is missing or unreadable -- so an enabled plugin that
// cannot reach its own credential is caught once, at boot, instead of every
// call it serves failing individually.
//
// Runs AFTER the plugin Init loop, on lp.Healthy alone: a plugin Init left
// unhealthy (ErrNotConfigured or a real Init failure) is already excluded,
// so this never marks anything unhealthy that Init did not already refuse to
// start -- it only adds a reason to stop for a plugin Init had already
// accepted.
func checkRequiredDeploymentSecrets(ctx context.Context, plugins []*plugin.LoadedPlugin, config []byte, store deploymentSecretGetter) error {
	for _, lp := range plugins {
		if lp == nil || !lp.Healthy {
			continue
		}
		hrds, ok := lp.Plugin.(plugin.HasRequiredDeploymentSecrets)
		if !ok {
			continue
		}
		names, err := hrds.RequiredDeploymentSecrets(config)
		if err != nil {
			return fmt.Errorf("%s: determining required deployment secrets: %w", lp.Plugin.Info().Name, err)
		}
		for _, name := range names {
			if _, gErr := store.GetDeploymentSecret(ctx, name); gErr != nil {
				if hint, ok := lp.Plugin.(plugin.HasDeploymentSecretRemedyHint); ok {
					return fmt.Errorf("%s: required deployment secret %q: %w (%s)",
						lp.Plugin.Info().Name, name, gErr, hint.DeploymentSecretRemedyHint())
				}
				return fmt.Errorf("%s: required deployment secret %q: %w", lp.Plugin.Info().Name, name, gErr)
			}
		}
	}
	return nil
}

// continuationVersion decides which workflow version the run that follows a continue_as_new starts on.
//
// requested is the suspension's NewVersion: continue_as_new_versioned asks for a version, the plain form leaves
// it 0, and 0 means "stay on the version this run is on". Until cleat#4041 the worker read wf.DefVersion
// unconditionally, so the request was recorded, replayed and compacted and then ignored: a chain asked to move to
// version 2 ended on version 1 and completed normally, with no error anywhere.
//
// A version that cannot serve the next run is REFUSED, loudly and naming the version (refusal != ""). It never
// falls back to the current version: a long-lived chain that asked to migrate and silently did not is exactly the
// defect this fixes. ValidateVersion is false for an undeployed version and for a deprecated one, the same
// refusal the start route gives. The caller checks before ContinueAsNew so that nothing is written: that call
// appends the segment's events and completes the old run in one transaction, and a refusal has to leave all of
// it undone rather than half done.
//
// err is a failed READ of the definition, which says nothing about the version; the caller releases the run so a
// later claim replays the segment and asks again.
func continuationVersion(ctx context.Context, st interface {
	ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error)
}, wf *engine.WorkflowInstance, requested int) (version int, refusal string, err error) {
	if requested == 0 || requested == wf.DefVersion {
		return wf.DefVersion, "", nil
	}
	ok, err := st.ValidateVersion(ctx, wf.DefName, requested)
	if err != nil {
		return 0, "", err
	}
	if !ok {
		return 0, fmt.Sprintf("continue_as_new: version %d of %q was requested for the next run but is not deployed (or is deprecated); the run is failed rather than continued on version %d", requested, wf.DefName, wf.DefVersion), nil
	}
	return requested, "", nil
}

// heldMarkerFor returns the MarkHeld (mark true) or ClearHeld (mark false) function of a resident handle, or nil when this worker does not use the fast path or the run's store cannot
// mark a run held. It is called for both halves at once, so they are nil together.
func heldMarkerFor(w *Worker, store engine.WorkflowStore, wf *engine.WorkflowInstance, mark bool) func(ctx context.Context) error {
	if w.heldReclaim() <= 0 {
		return nil
	}
	m, ok := store.(engine.HeldRunMarker)
	if !ok {
		return nil
	}
	if mark {
		return func(ctx context.Context) error { return m.MarkRunHeld(ctx, wf.ID, w.id, wf.Generation) }
	}
	return func(ctx context.Context) error { return m.ClearRunHeld(ctx, wf.ID, w.id, wf.Generation) }
}

// errHeldWakeRefused is what the wake gate returns to send a woken run back (it suspends, one replay) instead of resuming it.
var errHeldWakeRefused = errors.New("held run's wake refused")

// heldSlots is how the worker counts the in-flight runs that are not executing (cleat#4684). Every run in w.inflight is in exactly one state:
//
//   - held: its hold was admitted and has not ended; it is not executing and does not count against --concurrency;
//   - waiting: its hold ended with a wake and it is blocked at the wake gate; it counts as executing for CLAIMS (so the claim loop cannot take the slot it waits for)
//     but not in the gate's own predicate (C waiters with no running run would otherwise block one another);
//   - running: anything else.
//
// claiming is the number of slots the claim loop has reserved between its count and its w.inflight.Store calls. w.inflight keeps every held run: the heartbeat, the
// drain and ResidentSet.Drain/EvictAll all depend on that.
//
// Wake gate predicate, under mu: refuse (the run suspends) if the cap is 0 (the memory hard limit, where held runs are evicted too) or the worker is draining;
// otherwise admit when running + claiming < cap.
//
// No deadlock: a waiter leaves by being admitted, refused, or its context ending. Running runs leave by finishing, suspending or entering a hold
// (deregisterExecution and holdAdmittedFor signal), the claim pass ends by endClaim/setClaiming (signals), and none of them waits on a waiter. Waiters are not counted
// in running, so with no running run and no claim in flight the first waiter to evaluate passes. A lost signal costs at most the poll interval (the gate's timer).
//
// The zero value is ready to use.
type heldSlots struct {
	mu       sync.Mutex
	held     int           // guarded by mu
	waiting  int           // guarded by mu
	claiming int           // guarded by mu
	changed  chan struct{} // guarded by mu; closed and dropped by signal(), made lazily
}

// signal wakes every waiter at the gate so it re-evaluates.
func (h *heldSlots) signal() {
	h.mu.Lock()
	if h.changed != nil {
		close(h.changed)
		h.changed = nil
	}
	h.mu.Unlock()
}

// waitChanLocked returns the channel the next signal closes. The caller holds mu.
func (h *heldSlots) waitChanLocked() <-chan struct{} {
	if h.changed == nil {
		h.changed = make(chan struct{})
	}
	return h.changed
}

// setClaiming only LOWERS the reservation, so an over-reservation can only be conservative. It signals only when the value fell, so the backstop at the top of the
// dispatch loop does not wake waiters on every pass.
func (h *heldSlots) setClaiming(n int) {
	h.mu.Lock()
	lowered := n < h.claiming
	if lowered {
		h.claiming = n
	}
	h.mu.Unlock()
	if lowered {
		h.signal()
	}
}

// endClaim releases the whole reservation.
func (h *heldSlots) endClaim() { h.setClaiming(0) }

// reserveClaim is how many runs this pass may claim, at most max. It reserves them against the wake gate until the claimed runs are in w.inflight, so a held run woken
// during the store round trip cannot take a slot the claim is about to fill.
func (w *Worker) reserveClaim(max int) int {
	h := &w.heldSlots
	h.mu.Lock()
	defer h.mu.Unlock()
	// A WAITING run is not held, so it keeps its slot here: a claim cannot take the slot a woken run is waiting for.
	executing := w.inflightCount() - h.held
	if executing < 0 {
		executing = 0
	}
	free := w.memoryController.DynamicConcurrency() - executing - h.claiming
	if free <= 0 {
		return 0
	}
	if free > max {
		free = max
	}
	h.claiming = free
	return free
}

// slotsInUse is the runs occupying a concurrency slot: in flight minus held, the same executing count reserveClaim subtracts from the cap. A run waiting at the
// wake gate counts, as it does for claims (it is NOT the gate's own running, which also leaves waiters out); a held run does not; a claim in flight is not a run
// yet. It takes h.mu: never call it with h.mu held. Exported as cleat_concurrency_slots_in_use (cleat#4665).
func (w *Worker) slotsInUse() int {
	h := &w.heldSlots
	h.mu.Lock()
	defer h.mu.Unlock()
	n := w.inflightCount() - h.held
	if n < 0 {
		n = 0
	}
	return n
}

// holdAdmittedFor returns the HoldAdmitted hook for one run: its hold was admitted, and until holdEndedFor's hook it stops counting against --concurrency. The run
// keeps its w.inflight entry (the heartbeat and the drain need it).
func (w *Worker) holdAdmittedFor(wf *engine.WorkflowInstance) func() {
	return func() {
		// Anything that can fail is done BEFORE the count is raised, so a panic here cannot leave it raised.
		w.logger.Debug("held run released its executing slot", "workflow_id", wf.ID)
		h := &w.heldSlots
		h.mu.Lock()
		h.held++
		h.mu.Unlock()
		h.signal() // a waiter may now fit: one fewer running
		select {   // the claim loop may now claim (the same send as deregisterExecution)
		case w.slotFreedCh <- struct{}{}:
		default:
		}
	}
}

// holdEndedFor returns the HoldEnded hook for one run. woke=false (sent back, cancelled, recheck failed): the run counts as executing again at once and the hook returns
// nil. woke=true: the run counts as executing for claims at once and blocks until running+claiming < cap; it returns nil to resume, or an error to suspend (the context
// ended, the worker is draining, or the cap is 0).
func (w *Worker) holdEndedFor(wf *engine.WorkflowInstance) func(ctx context.Context, woke bool) error {
	return func(ctx context.Context, woke bool) error {
		h := &w.heldSlots
		h.mu.Lock()
		if !woke {
			h.held--
			h.mu.Unlock()
			h.signal()
			return nil
		}
		// held-- and waiting++ in ONE critical section: split, the gate could see waiting rise before held falls and two runs would take one slot.
		h.held--
		h.waiting++
		ceiling := w.pollInterval
		if ceiling <= 0 {
			ceiling = time.Second
		}
		timer := time.NewTimer(ceiling)
		defer timer.Stop()
		for {
			capNow := w.memoryController.DynamicConcurrency()
			if capNow <= 0 || w.draining.Load() {
				h.waiting--
				h.mu.Unlock()
				h.signal()
				reason := "memory hard limit"
				if w.draining.Load() {
					reason = "draining"
				}
				w.logger.Debug("woken held run sent back", "workflow_id", wf.ID, "reason", reason)
				return fmt.Errorf("%w: %s", errHeldWakeRefused, reason)
			}
			running := w.inflightCount() - h.held - h.waiting
			if running < 0 {
				running = 0
			}
			if running+h.claiming < capNow {
				h.waiting--
				h.mu.Unlock()
				return nil
			}
			ch := h.waitChanLocked()
			h.mu.Unlock()
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(ceiling)
			var err error
			select {
			case <-ch:
			case <-timer.C:
			case <-ctx.Done():
				err = ctx.Err()
			case <-w.ctx.Done():
				err = w.ctx.Err()
			}
			h.mu.Lock()
			if err != nil {
				h.waiting--
				h.mu.Unlock()
				h.signal()
				return err
			}
		}
	}
}

func warnSortableStateIsolation(ctx context.Context, logger *slog.Logger, targets []shardMigrationTarget) {
	var elevated []string
	for _, target := range targets {
		var isolation string
		if err := target.db.QueryRowContext(ctx, `SHOW default_transaction_isolation`).Scan(&isolation); err != nil {
			logger.WarnContext(ctx, "could not read default_transaction_isolation", "shard", target.name, "error", err)
			continue
		}
		if isolation == "repeatable read" || isolation == "serializable" {
			elevated = append(elevated, cmp.Or(target.name, "worker")+"="+isolation)
		}
	}
	if len(elevated) > 0 {
		logger.WarnContext(ctx, "elevated default_transaction_isolation: unpinned writes projecting sortable state keys will fail with SQLSTATE 55000",
			"pools", elevated)
	}
}
