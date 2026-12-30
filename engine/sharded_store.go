package engine

import (
	"context"
	"crypto/sha256"
	"errors"
	// "database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// ShardConfig is a single database shard configuration loaded from JSON.
type ShardConfig struct {
	Name    string   `json:"name"`
	ConnStr string   `json:"conn_str"`
	Schema  string   `json:"schema,omitempty"` // PostgreSQL schema name; "public" if empty
	Tenants []string `json:"tenants,omitempty"`
}

var errNoRows = fmt.Errorf("no rows")

// Shard wraps a WorkflowStore for a single database shard.
type Shard struct {
	Config ShardConfig
	Store  WorkflowStore
	Close  func() error
}

// ShardedStore implements WorkflowStore across multiple PostgreSQL shards.
//
// Each shard hosts a full copy of the schema but owns a subset of the total
// workflow data.  ClaimWorkflow polls every shard (to discover runnable work
// across the fleet).  Most other operations use a consistent hash of the
// workflow ID to route to the owning shard.  Global operations (schedules,
// reaping, listing) fan out to every shard and merge results.
//
// batchFlushSupported (engine.go) passes *ShardedStore today, correctly: it
// does not implement perStepEventFlusher, and every shard is opened via
// PostgresStoreFactory / sql.Open("postgres", ...), so the batch writer's
// PostgreSQL-dialect SQL is safe against any of them. That is an accident of
// what sharding currently supports, not something this type declares -- if
// sharding ever admits a non-PostgreSQL shard dialect, ShardedStore is the
// one production type batchFlushSupported would then classify wrongly, and
// it would need to implement perStepEventFlusher itself (or route per-shard)
// to stay correct. cleat#2358.
type ShardedStore struct {
	shards []*Shard
	mu     sync.RWMutex

	// claimCursor rotates the shard a claim starts from. Claims walk shards in
	// order and stop once the budget is spent, so a fixed starting point would
	// drain shard 0 first and starve the tail under sustained load.
	claimCursor atomic.Uint64

	// defLockWait bounds how long a def deploy queues for the cross-shard deploy lock
	// (workflow_def_fanout_lock.go). Zero means defaultDefFanOutLockWait; a test sets a short one.
	defLockWait time.Duration
}

// SetMetrics hands the metrics instance to every PostgreSQL shard store that
// does not have one. The shard stores are opened before the worker builds its
// metrics, so without this every store-level counter (decryption errors among
// them) is a silent no-op on the sharded path. cleat#2311.
func (s *ShardedStore) SetMetrics(m *prometheus.Metrics) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sh := range s.shards {
		if ps, ok := sh.Store.(*PostgresStore); ok && ps.Metrics == nil {
			ps.Metrics = m
		}
	}
}

// MarkPayloadEncryptionEnabled implements PayloadEncryptionState by marking
// EVERY shard, not just one. A worker configured with a key ring can route
// any workflow to any shard (routing is a hash of the workflow ID, see
// getShard), so every shard this worker can reach must carry the marker --
// not only whichever shard a particular workflow happens to hash to.
func (s *ShardedStore) MarkPayloadEncryptionEnabled(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sh := range s.shards {
		pes, ok := sh.Store.(PayloadEncryptionState)
		if !ok {
			return fmt.Errorf("mark payload encryption enabled: shard %q store %T does not support it", sh.Config.Name, sh.Store)
		}
		if err := pes.MarkPayloadEncryptionEnabled(ctx); err != nil {
			return fmt.Errorf("mark payload encryption enabled: shard %q: %w", sh.Config.Name, err)
		}
	}
	return nil
}

// PayloadEncryptionEverEnabled implements PayloadEncryptionState by reporting
// true if ANY shard was ever marked. A keyless worker can read from any
// shard (ClaimWorkflow polls every one), so one sealed shard is enough to
// refuse the whole worker -- this stops at the first shard that answers yes
// rather than checking the rest.
func (s *ShardedStore) PayloadEncryptionEverEnabled(ctx context.Context) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sh := range s.shards {
		pes, ok := sh.Store.(PayloadEncryptionState)
		if !ok {
			return false, fmt.Errorf("check payload encryption ever enabled: shard %q store %T does not support it", sh.Config.Name, sh.Store)
		}
		enabled, err := pes.PayloadEncryptionEverEnabled(ctx)
		if err != nil {
			return false, fmt.Errorf("check payload encryption ever enabled: shard %q: %w", sh.Config.Name, err)
		}
		if enabled {
			return true, nil
		}
	}
	return false, nil
}

var _ PayloadEncryptionState = (*ShardedStore)(nil)

// IsTenantSuspended implements TenantSuspensionReader by reporting true if ANY shard says the tenant
// is suspended (cleat#3596).
//
// Both start paths decide whether to refuse a suspended tenant with a type assertion on the store they
// hold. This type used to implement nothing of the kind, so the assertion failed and the check was
// skipped without a word: on a sharded deployment a suspended tenant could still start work.
//
// WHY "ANY": a shard is a database or a schema in a shared one, and nothing here knows which of them
// carries a given tenant's row (routing is by workflow key, not tenant). Where shards are separate
// databases each has its own admin.tenants, and asking one would make the answer depend on which; where
// they share one, every shard answers alike. Reading the flag off all of them and refusing on a single
// yes is right in both cases.
// A tenant with no row on any shard is not suspended, matching the single-store reading.
//
// AN UNREADABLE FLAG IS NOT A CLEAR ONE. A shard that errors, or whose store neither answers nor declares
// NoTenantSuspensionMarker, makes this an error rather than "not suspended" (a shard that DOES declare it
// has no flag to read and counts as not suspended); the start paths turn an error into a refusal. It stops at the
// first shard that answers yes, so a sibling's failure after that point is not consulted.
func (s *ShardedStore) IsTenantSuspended(ctx context.Context, tenantID string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sh := range s.shards {
		suspended, err := TenantSuspended(ctx, sh.Store, tenantID)
		if err != nil {
			return false, fmt.Errorf("is tenant suspended: shard %q: %w", sh.Config.Name, err)
		}
		if suspended {
			return true, nil
		}
	}
	return false, nil
}

var _ TenantSuspensionReader = (*ShardedStore)(nil)

// NewShardedStore creates a ShardedStore from pre-constructed WorkflowStore
// instances (one per shard). Each store is already initialized and migrated.
// The stores slice must be non-empty and have the same length as configs.
// closers are called when the ShardedStore is closed; one per store.
func NewShardedStore(configs []ShardConfig, stores []WorkflowStore, closers []func() error) (*ShardedStore, error) {
	if len(configs) == 0 {
		return nil, fmt.Errorf("sharded store: at least one shard config is required")
	}
	if len(configs) != len(stores) {
		return nil, fmt.Errorf("sharded store: %d configs but %d stores", len(configs), len(stores))
	}
	if len(stores) != len(closers) {
		return nil, fmt.Errorf("sharded store: %d stores but %d closers", len(stores), len(closers))
	}

	shards := make([]*Shard, len(configs))
	for i, cfg := range configs {
		shards[i] = &Shard{
			Config: cfg,
			Store:  stores[i],
			Close:  closers[i],
		}
	}

	return &ShardedStore{shards: shards}, nil
}

// Close closes all shard stores.
func (s *ShardedStore) Close() {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, shard := range s.shards {
		if shard.Close != nil {
			shard.Close()
		}
	}
}

// Shards returns the underlying shard list (for inspection / metrics).
func (s *ShardedStore) Shards() []*Shard {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Shard, len(s.shards))
	copy(out, s.shards)
	return out
}

// WithTenant returns a shallow copy of ShardedStore whose every shard's
// underlying store is re-scoped to tenantID via that store's own WithTenant.
// EVERY shard, not just the one StartNewRun eventually routes to: a
// fan-out method like ListVersions merges results from every shard, and a
// shard hosting the destination tenant's own workflow_defs row is invisible
// to a session scoped to a different tenant -- RLS included -- so scoping
// only the routed-to shard would leave the others silently answering about
// the wrong tenant (cleat#2187).
//
// Mirrors PostgresStore.WithTenant: a cheap, no-I/O view for the duration of
// one call, not a new set of connections. Sharding is Postgres-only today
// (shardedStoreFactory only ever builds *PostgresStore shards), so a shard
// whose store is some other concrete type is left unscoped rather than
// guessed at.
//
// The returned ShardedStore does not own the underlying pools -- its Close
// is a no-op (each scoped Shard carries no Close func); only the
// ShardedStore this was derived from closes the real connections.
func (s *ShardedStore) WithTenant(tenantID string) *ShardedStore {
	s.mu.RLock()
	defer s.mu.RUnlock()
	scoped := make([]*Shard, len(s.shards))
	for i, shard := range s.shards {
		store := shard.Store
		if ps, ok := store.(*PostgresStore); ok {
			store = ps.WithTenant(tenantID)
		}
		scoped[i] = &Shard{Config: shard.Config, Store: store}
	}
	return &ShardedStore{shards: scoped}
}

// stripChildSuffix returns the root ancestor UUID portion of a workflow ID.
// Child IDs have the form "rootUUID.c{step}" — stripping from ".c" onward
// yields the root ancestor. Regular UUIDs without ".c" are returned unchanged.
func stripChildSuffix(key string) string {
	if idx := strings.Index(key, ".c"); idx >= 0 {
		return key[:idx]
	}
	return key
}

// getShard returns the shard responsible for the given workflow key using
// consistent hashing. Child workflow IDs are stripped to their root ancestor
// so the entire workflow family lands on the same shard.
func (s *ShardedStore) getShard(key string) *Shard {
	key = stripChildSuffix(key)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.shards) == 0 {
		return nil
	}
	h := sha256.Sum256([]byte(key))
	idx := binary.BigEndian.Uint64(h[:8]) % uint64(len(s.shards))
	return s.shards[idx]
}

// shardHoldingRun and onHolder route a verb addressed to a run by ITS OWN id to the shard that HOLDS the run (cleat#4500).
//
// getShard hashes the addressed id, and that is right for every run a client can name from the start: a run, its children, and the FIRST run of a chain, whose id is what the chain's shard is
// chosen by. It is wrong for the SUCCESSOR of a continue-as-new addressed by its own id: a continue inserts the successor on the shard of the run it continues, and the successor's id
// hashes wherever it hashes, so about half of two-shard chains put it on a shard that has no such row. Measured over two real PostgreSQL databases (cleat#4381): a signal, a terminate and
// CancelWorkflowReceipt returned `workflow not found`, and the cooperative cancel returned SUCCESS and changed nothing on either shard.
//
// onHolder keeps the hashed shard as the first and usual answer, so the common call costs what it did: the verb runs there, and only an ErrWorkflowNotFound sends it looking, over the other
// shards, for one that has the row. A verb that was refused for being not found wrote nothing, so running it again where the row is repeats nothing. If no shard has the row the ORIGINAL
// refusal is returned, so a run that does not exist reads exactly as before.
func (s *ShardedStore) onHolder(ctx context.Context, op, id string, fn func(shard *Shard) error) error {
	shard := s.getShard(id)
	if shard == nil {
		return fmt.Errorf("%s: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG", op)
	}
	err := fn(shard)
	if !errors.Is(err, ErrWorkflowNotFound) {
		return err
	}
	holder, herr := s.otherShardHolding(ctx, id, shard)
	if herr != nil {
		// Not the original not-found: a client treats that as final, and a shard that could not answer has not said it has no such run (cleat-review2, GAP on the first version).
		return fmt.Errorf("%s: %s was not found on shard %q and another shard could not be read: %w", op, id, shard.Config.Name, herr)
	}
	if holder == nil {
		return err
	}
	return fn(holder)
}

// otherShardHolding returns the first shard other than not that has a row for id, or nil if none does. An error reading a shard is returned, not skipped: a shard that cannot answer is
// not a shard that has no such row.
func (s *ShardedStore) otherShardHolding(ctx context.Context, id string, not *Shard) (*Shard, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, sh := range shards {
		if sh == not {
			continue
		}
		wf, err := sh.Store.GetWorkflowByID(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("shard %q: look for the run %s: %w", sh.Config.Name, id, err)
		}
		if wf != nil {
			return sh, nil
		}
	}
	return nil, nil
}

// shardHoldingRun is onHolder's lookup for a verb whose store used to answer a missing row with SUCCESS, which was the cooperative cancel until cleat#4503: it asks the hashed shard first, then the others, and
// returns ErrWorkflowNotFound if none holds the run. It was written for the days a cancel that matched nothing was reported as one that worked; the stores now refuse it themselves, and the lookup stays because it also finds the shard that holds the run.
func (s *ShardedStore) shardHoldingRun(ctx context.Context, op, id string) (*Shard, error) {
	shard := s.getShard(id)
	if shard == nil {
		return nil, fmt.Errorf("%s: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG", op)
	}
	wf, err := shard.Store.GetWorkflowByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%s: shard %q: look for the run %s: %w", op, shard.Config.Name, id, err)
	}
	if wf != nil {
		return shard, nil
	}
	holder, err := s.otherShardHolding(ctx, id, shard)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if holder == nil {
		return nil, ErrWorkflowNotFound
	}
	return holder, nil
}

// ShardNames satisfies MultiShard, so a caller that needs a per-shard
// decision (cleat#2006's stall detection: one shard's stall must not pause
// reclaiming on a healthy sibling) can enumerate shards rather than treating
// ReapStaleInstances's own aggregate as one unit.
func (s *ShardedStore) ShardNames() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, len(s.shards))
	for i, shard := range s.shards {
		names[i] = shard.Config.Name
	}
	return names
}

// ShardStore satisfies MultiShard: the WorkflowStore for one named shard.
func (s *ShardedStore) ShardStore(name string) (WorkflowStore, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, shard := range s.shards {
		if shard.Config.Name == name {
			return shard.Store, true
		}
	}
	return nil, false
}

// tryEachShard calls fn on every shard in order.  It returns as soon as fn
// returns done=true (carrying fn's error back).  If no shard claims the
// workflow and the last error is non-nil, it is returned.
func (s *ShardedStore) tryEachShard(fn func(WorkflowStore) (done bool, err error)) error {
	var lastErr error
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		done, err := fn(shard.Store)
		if done {
			return err
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return errNoRows
}

// forEachShard calls fn on every shard and accumulates errors.
func (s *ShardedStore) forEachShard(fn func(WorkflowStore) error) error {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		if err := fn(shard.Store); err != nil {
			return err
		}
	}
	return nil
}

// PingDB satisfies DBPinger by pinging every shard and returning the first
// error. Fail-if-any-shard-unreachable, deliberately: a worker that cannot
// prove ALL of its shards are reachable has no basis to trust a stale
// heartbeat_at on any of them as evidence of a dead holder rather than an
// outage on the shard it happens to live on.
//
// A shard whose underlying store doesn't implement DBPinger fails the same
// way, rather than being silently skipped: every real backend (Postgres,
// MySQL, MSSQL) implements DBPinger, so this only fires against a test
// double that doesn't -- and the caller of PingDB (reapingIsSafe, via
// heartbeatAndFenceInFlight's idle-worker branch) treats an error exactly
// like an unreachable database: no basis to widen the reaper's gate.
// Returning nil here for that case would have been the GAP3 fail-open bug
// this comment replaces: a shard that can neither confirm nor deny its own
// reachability is not evidence of "reachable."
func (s *ShardedStore) PingDB(ctx context.Context) error {
	return s.forEachShard(func(store WorkflowStore) error {
		pinger, ok := store.(DBPinger)
		if !ok {
			return fmt.Errorf("shard store %T does not implement DBPinger", store)
		}
		return pinger.PingDB(ctx)
	})
}

// ---------------------------------------------------------------------------
// WorkflowStore implementation
// ---------------------------------------------------------------------------

// ClaimWorkflow polls every shard and returns the first runnable workflow
// found.  This is the primary dispatch path so we fan-out across all shards.
func (s *ShardedStore) ClaimWorkflow(ctx context.Context, workerID string) (*WorkflowInstance, error) {
	wfs, err := s.ClaimWorkflows(ctx, workerID, 1)
	if err != nil {
		return nil, err
	}
	if len(wfs) == 0 {
		return nil, nil
	}
	return wfs[0], nil
}

// CountRunnableWorkflows sums every shard, because ClaimWorkflows walks every
// shard. A count from one shard would answer a different question than the
// claim asks and would under-report whenever the runnable work is elsewhere.
//
// A shard that errors is skipped rather than failing the whole count: this
// feeds a diagnostic log line, and refusing to report anything because one
// shard is unreachable is worse than reporting what the others say. The caller
// treats the number as a floor.
func (s *ShardedStore) CountRunnableWorkflows(ctx context.Context) (int, error) {
	total := 0
	for _, sh := range s.shards {
		n, err := sh.Store.CountRunnableWorkflows(ctx)
		if err != nil {
			continue
		}
		total += n
	}
	return total, nil
}

// ClaimWorkflows claims up to limit runnable workflows across all shards.
// Iterates through shards collecting workflows until limit is reached or shards exhausted.
func (s *ShardedStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	return s.claimAcrossShards(ctx, workerID, limit, "claim_workflows",
		func(sh *Shard, budget int) ([]*WorkflowInstance, error) {
			return sh.Store.ClaimWorkflows(ctx, workerID, budget)
		})
}

// claimAcrossShards walks shards in order, spending a decreasing budget, and
// stops as soon as the budget is exhausted.
//
// It used to fan out to every shard concurrently with the *full* limit and then
// truncate the merged slice. The return value respected the limit, which is why
// nothing noticed -- but the rows beyond it had already been updated to
// status='running' with assigned_to set to this worker, in their own shards, in
// committed transactions. Truncating a slice does not release them: they were
// claimed by a worker that would never execute them and stayed that way until
// the lease or heartbeat reaper took them back. With S shards and limit L, one
// poll could strand (S-1)*L workflows. See IMPROVEMENT-PLAN 2.17.
//
// Sequential is not the cost it looks like. When work is available the first
// shard usually fills the budget and the loop stops after one round-trip --
// fewer than the fan-out made. The serial walk only happens when shards are
// empty, which is exactly when claim latency does not matter.
func (s *ShardedStore) claimAcrossShards(ctx context.Context, workerID string, limit int, op string,
	claim func(sh *Shard, budget int) ([]*WorkflowInstance, error)) ([]*WorkflowInstance, error) {

	if limit <= 0 {
		return nil, nil
	}

	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	if len(shards) == 0 {
		return nil, nil
	}

	start := int(s.claimCursor.Add(1)-1) % len(shards)

	var all []*WorkflowInstance
	for i := 0; i < len(shards); i++ {
		budget := limit - len(all)
		if budget <= 0 {
			break
		}
		sh := shards[(start+i)%len(shards)]
		wfs, err := claim(sh, budget)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", sh.Config.Name, err)
		}
		// A shard that returns more than it was asked for has already
		// committed those rows, so this cannot be silently truncated: it is a
		// bug in that store, and the whole point of 2.17 was that the excess
		// is invisible from the return value.
		if len(wfs) > budget {
			return nil, fmt.Errorf("%s: shard %q returned %d workflows for a budget of %d; "+
				"the excess is already claimed in that shard and will be stranded",
				op, sh.Config.Name, len(wfs), budget)
		}
		all = append(all, wfs...)
	}

	if len(all) == 0 {
		return nil, nil
	}
	return all, nil
}

// ClaimStickyWorkflows claims up to limit sticky workflow instances across all shards.
// Sticky workflows use idx_instances_sticky for low-contention claiming.
// Iterates through shards collecting workflows until limit is reached or shards exhausted.
func (s *ShardedStore) ClaimStickyWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	return s.claimAcrossShards(ctx, workerID, limit, "claim_sticky_workflows",
		func(sh *Shard, budget int) ([]*WorkflowInstance, error) {
			return sh.Store.ClaimStickyWorkflows(ctx, workerID, budget)
		})
}

// LoadEventHistory routes by workflow ID.
func (s *ShardedStore) LoadEventHistory(ctx context.Context, workflowID string) ([]EventRecord, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("load_event_history: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.LoadEventHistory(ctx, workflowID)
}

// AppendEventHistory routes by workflow ID.
func (s *ShardedStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("append_event_history: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.AppendEventHistory(ctx, workflowID, rec)
}

// AppendEventHistoryBatch routes by workflow ID.
func (s *ShardedStore) AppendEventHistoryBatch(ctx context.Context, workflowID string, recs []EventRecord) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("append_event_history_batch: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.AppendEventHistoryBatch(ctx, workflowID, recs)
}

// LoadWASM reads the definition's bytes, trying the designated shard first and then the rest.
// Definitions are replicated to every shard (sharded_store_defs.go), so any shard can answer; the
// designated one is first so the answer agrees with what a deploy wrote there.
func (s *ShardedStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	var lastErr error
	shards, _ := s.defShards(defName)
	for _, shard := range shards {
		wasm, err := shard.Store.LoadWASM(ctx, defName, defVersion)
		if err == nil {
			return wasm, nil
		}
		// A library member whose bytes do not match their digest (cleat#3630) is a finding about the data,
		// not a miss: another shard's "not found" must not replace it, and another shard's intact copy must
		// not quietly stand in for the one that is damaged. It is returned as the shard found it.
		if errors.Is(err, ErrLibraryMemberDigestMismatch) {
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

// GetWASMLength returns the byte length of the stored WASM binary, designated shard first (see LoadWASM).
func (s *ShardedStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	var lastErr error
	shards, _ := s.defShards(defName)
	for _, shard := range shards {
		length, err := shard.Store.GetWASMLength(ctx, defName, defVersion)
		if err == nil {
			return length, nil
		}
		lastErr = err
	}
	return 0, lastErr
}

// ListVersions merges the version lists of every shard. Definitions are replicated to every shard, so
// the union is normally each shard's own list; it is a union rather than one shard's list so a version
// that only a partly-applied deploy reached is still visible, and re-deploying it repairs the rest.
func (s *ShardedStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	// Merge version lists from all shards (deduped).
	seen := make(map[int]bool)
	var allVersions []int
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		versions, err := shard.Store.ListVersions(ctx, defName)
		if err != nil {
			return nil, err
		}
		for _, v := range versions {
			if !seen[v] {
				seen[v] = true
				allVersions = append(allVersions, v)
			}
		}
	}
	if len(allVersions) == 0 {
		return nil, fmt.Errorf("workflow def %s not found on any shard", defName)
	}
	return allVersions, nil
}

// Heartbeat routes by workflow ID.
func (s *ShardedStore) Heartbeat(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return false, fmt.Errorf("heartbeat: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.Heartbeat(ctx, workflowID, workerID, generation)
}

// PublishQueryState goes to the shard that owns the run, as Heartbeat does.
func (s *ShardedStore) PublishQueryState(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	shard := s.getShard(runID)
	if shard == nil {
		return fmt.Errorf("publish query state: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.PublishQueryState(ctx, runID, workerID, generation, queryState)
}

// HeartbeatBatchFenced groups runs by shard -- routed by WorkflowID, as every
// per-ID method here is -- and issues one batched, fenced heartbeat call per
// shard rather than one call per run. cleat#2008.
func (s *ShardedStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
	byShard := make(map[*Shard][]GenerationKey)
	var unrouted []string
	for _, r := range runs {
		shard := s.getShard(r.WorkflowID)
		if shard == nil {
			unrouted = append(unrouted, r.WorkflowID)
			continue
		}
		byShard[shard] = append(byShard[shard], r)
	}

	// A run with no shard cannot be told anything -- it counts as lost,
	// the same as a fenced-out one, because either way this worker cannot
	// vouch for it.
	lost := unrouted
	var errs []string
	for shard, shardRuns := range byShard {
		shardLost, err := shard.Store.HeartbeatBatchFenced(ctx, workerID, shardRuns)
		if err != nil {
			errs = append(errs, fmt.Sprintf("shard %q: %v", shard.Config.Name, err))
			continue
		}
		lost = append(lost, shardLost...)
	}
	if len(errs) > 0 {
		return lost, fmt.Errorf("HeartbeatBatchFenced errors: %s", strings.Join(errs, "; "))
	}
	return lost, nil
}

// LoadEventHistoryPaginated routes by workflow ID.
func (s *ShardedStore) LoadEventHistoryPaginated(ctx context.Context, workflowID string, offset, limit int) ([]EventRecord, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.LoadEventHistoryPaginated(ctx, workflowID, offset, limit)
}

// CountEventHistory routes by workflow ID.
func (s *ShardedStore) CountEventHistory(ctx context.Context, workflowID string) (int, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return 0, fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.CountEventHistory(ctx, workflowID)
}

// IsHistorySwept routes by workflow ID. cleat#2038.
func (s *ShardedStore) IsHistorySwept(ctx context.Context, workflowID string) (bool, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return false, fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.IsHistorySwept(ctx, workflowID)
}

// VerifyWorkflowEvents routes by workflow ID.
func (s *ShardedStore) VerifyWorkflowEvents(ctx context.Context, workflowID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.VerifyWorkflowEvents(ctx, workflowID)
}

// MoveToDeadLetterQueue routes by workflow ID.
func (s *ShardedStore) MoveToDeadLetterQueue(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.MoveToDeadLetterQueue(ctx, workflowID, workerID, generation, errMsg, errorCode, errorOp, queryState)
}

// RetryWorkflow routes by workflow ID.
func (s *ShardedStore) RetryWorkflow(ctx context.Context, workflowID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("no shard available for workflow %s", workflowID)
	}
	return shard.Store.RetryWorkflow(ctx, workflowID)
}

// CompleteWorkflow routes by workflow ID.
func (s *ShardedStore) CompleteWorkflow(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("complete_workflow: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CompleteWorkflow(ctx, workflowID, workerID, generation, result, queryState)
}

// FailWorkflow routes by workflow ID.
func (s *ShardedStore) FailWorkflow(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("fail_workflow: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.FailWorkflow(ctx, workflowID, workerID, generation, errorMsg, errorCode, errorOp, queryState)
}

// ReleaseWorkflow routes by workflow ID.
func (s *ShardedStore) ReleaseWorkflow(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("release_workflow: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ReleaseWorkflow(ctx, workflowID, workerID, generation, nextWakeAt)
}

// ContinueAsNew routes by current run ID so that both the new-run insert and
// the old-run completion land on the same shard.
func (s *ShardedStore) ContinueAsNew(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	shard := s.getShard(currentRunID)
	if shard == nil {
		return "", fmt.Errorf("continue_as_new: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ContinueAsNew(ctx, currentRunID, workerID, generation, defName, defVersion, newInput, newEvents, result, queryState, priority)
}

// FinalizeWorkflowSegment routes by workflow ID.
func (s *ShardedStore) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	shard := s.getShard(runID)
	if shard == nil {
		return fmt.Errorf("finalize_workflow_segment: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

// RequestCancellation routes by workflow ID.
func (s *ShardedStore) RequestCancellation(ctx context.Context, workflowID, reason string) error {
	// The shard that holds the run is found FIRST (cleat#4500), because the hashed shard need not hold it. A store used to answer a cancel that matched no row with success (cleat#4503), which is why this lookup
	// also had to refuse a run no shard holds; a run no shard holds is ErrWorkflowNotFound.
	shard, err := s.shardHoldingRun(ctx, "request_cancellation", workflowID)
	if err != nil {
		return err
	}
	return shard.Store.RequestCancellation(ctx, workflowID, reason)
}

// CheckCancellation routes by workflow ID.
func (s *ShardedStore) CheckCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return false, "", fmt.Errorf("check_cancellation: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CheckCancellation(ctx, workflowID)
}

// DeliverSignal routes by workflow ID.
func (s *ShardedStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	err := s.onHolder(ctx, "deliver_signal", workflowID, func(shard *Shard) error {
		return shard.Store.DeliverSignal(ctx, workflowID, signalName, payload)
	})
	// A refusal for a continued run names the end of its chain, and a chain crosses shards routinely, so the shard's own (shard-local) answer is replaced by the cross-shard one (cleat#4340).
	return withContinuedTo(ctx, err, s.successorAcrossShards)
}

// DeliverSignalReceipt routes by workflow ID like its siblings and says where the signal went (cleat#4340). A run's chain is on the shard that holds the run, because a continue inserts the
// successor on the shard of the run it continues, so forwarding works for a signal addressed to ANY run that shard holds. A successor addressed by ITS OWN id used to be refused, because getShard hashes that
// id, which names a shard that need not hold the run; onHolder finds the shard that does (cleat#4500).
func (s *ShardedStore) DeliverSignalReceipt(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (SignalReceipt, error) {
	var r SignalReceipt
	err := s.onHolder(ctx, "deliver_signal", workflowID, func(shard *Shard) error {
		var err error
		r, err = deliverSignalReceiptOnShard(ctx, shard, workflowID, signalName, payload, idempotencyKey)
		return err
	})
	return r, withContinuedTo(ctx, err, s.successorAcrossShards)
}

// deliverSignalReceiptOnShard is DeliverSignalReceipt's body on one shard: SignalReceiptStore, else SignalIdempotencyStore for a keyed delivery, else DeliverSignal.
// DeliverSignalReceipt and DeliverSignalReceiptWithCaller's fallback both call it, so the two cannot drift.
func deliverSignalReceiptOnShard(ctx context.Context, shard *Shard, workflowID, signalName, payload, idempotencyKey string) (SignalReceipt, error) {
	if rs, ok := shard.Store.(SignalReceiptStore); ok {
		return rs.DeliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey)
	}
	if idempotencyKey != "" {
		si, ok := shard.Store.(SignalIdempotencyStore)
		if !ok {
			return SignalReceipt{}, fmt.Errorf("shard %q: %T cannot absorb a duplicate signal", shard.Config.Name, shard.Store)
		}
		replay, err := si.DeliverSignalIdempotent(ctx, workflowID, signalName, payload, idempotencyKey)
		return SignalReceipt{DeliveredTo: workflowID, Replay: replay}, err
	}
	return SignalReceipt{DeliveredTo: workflowID}, shard.Store.DeliverSignal(ctx, workflowID, signalName, payload)
}

// DeliverSignalReceiptWithCaller routes as DeliverSignalReceipt does: onHolder (cleat#4500: a successor addressed by its own id is found on the shard that holds it), then withContinuedTo with
// successorAcrossShards (cleat#4340). A shard whose store records callers gets the caller; otherwise it runs exactly DeliverSignalReceipt's own body (deliverSignalReceiptOnShard) and records no caller.
func (s *ShardedStore) DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	var r SignalReceipt
	err := s.onHolder(ctx, "deliver_signal", workflowID, func(shard *Shard) error {
		var err error
		if cs, ok := shard.Store.(CallerRecordingStore); ok {
			r, err = cs.DeliverSignalReceiptWithCaller(ctx, workflowID, signalName, payload, idempotencyKey, caller)
			return err
		}
		r, err = deliverSignalReceiptOnShard(ctx, shard, workflowID, signalName, payload, idempotencyKey)
		return err
	})
	return r, withContinuedTo(ctx, err, s.successorAcrossShards)
}

// DeliverSignalIdempotent routes to the shard owning the workflow, like its
// non-idempotent sibling.
//
// The token is therefore scoped to that shard's idempotency_keys, which is
// correct for the same reason the routing is: a signal names one workflow, and
// one workflow lives on one shard. A key cannot be presented for two different
// workflows and mean the same thing.
func (s *ShardedStore) DeliverSignalIdempotent(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (bool, error) {
	var replay bool
	err := s.onHolder(ctx, "deliver_signal", workflowID, func(shard *Shard) error {
		si, ok := shard.Store.(SignalIdempotencyStore)
		if !ok {
			return fmt.Errorf("shard %q: %T cannot absorb a duplicate signal", shard.Config.Name, shard.Store)
		}
		var err error
		replay, err = si.DeliverSignalIdempotent(ctx, workflowID, signalName, payload, idempotencyKey)
		return err
	})
	return replay, withContinuedTo(ctx, err, s.successorAcrossShards)
}

// ConsumeSignal routes by workflow ID.
//
// This is the reason ConsumeSignal takes a workflowID it does not strictly
// need to identify the row: an id alone cannot be routed to a shard.
func (s *ShardedStore) ConsumeSignal(ctx context.Context, workflowID string, id int64) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("consume_signal: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ConsumeSignal(ctx, workflowID, id)
}

// shardedRunIDShape is the only id ShardedStore admits from a caller: the shape it
// mints itself (uuid.New().String(), or <root>.c<step>.<12 hex> for a child).
// The merge in ListWorkflows compares ids as bytes (workflowListOrderLess), and each
// shard orders them by its id column's collation; for this shape those agree on
// every dialect (cleat#4656). A free-form id does not: case-insensitive MySQL and
// SQL Server collations order some pairs differently from bytes, and a keyset page
// then drops or repeats a run at the seam between shards.
var shardedRunIDShape = regexp.MustCompile(
	`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(\.c[0-9]+\.[0-9a-f]{12})?$`)

// errRunIDNotShardable is what a refused supplied id returns. It is unexported on
// purpose: callers fix it by passing "" and reading the generated id back, not by
// branching on the error.
var errRunIDNotShardable = errors.New(
	"run id is not one ShardedStore can order across shards: want a lowercase canonical UUID, or <uuid>.c<step>.<12 lowercase hex>; pass \"\" to have one generated")

// checkSuppliedRunID refuses a caller-supplied id outside shardedRunIDShape. "" is
// admitted: the caller is asking for a generated id, which always conforms.
func checkSuppliedRunID(op, id string) error {
	if id == "" || shardedRunIDShape.MatchString(id) {
		return nil
	}
	return fmt.Errorf("%s: %w (got %q)", op, errRunIDNotShardable, id)
}

// StartNewRun generates a UUID and routes by it, so the workflow lands on a
// shard determined by its own ID (not its definition name). This ensures all
// subsequent operations (LoadEventHistory, child workflows, signals, etc.)
// route to the same shard.
func (s *ShardedStore) StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int) (string, bool, error) {
	if err := checkSuppliedRunID("start_new_run", runID); err != nil {
		return "", false, err
	}
	if runID == "" {
		runID = uuid.New().String()
	}
	if tenantID == "" {
		tenantID = DefaultTenantUUID
	}
	shard := s.getShard(runID)
	if shard == nil {
		return "", false, fmt.Errorf("start_new_run: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.StartNewRun(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority)
}

// StartNewRunWithConcurrencyKey routes like StartNewRun -- by RUN id, not by
// key -- because the row it writes is the run's, and the run has to live on the
// shard that will claim it.
//
// That differs from AcquireConcurrencyKey, which routes by KEY so that every
// contender for a key meets on one shard. Both are right and the difference is
// load-bearing: the key row and the run row are on different shards whenever
// the two hashes disagree, which is the normal case. It works because the claim
// predicate correlates on the run's own tenant and key hash, and the claim path
// acquires on the same shard it claims from -- so nothing here ever has to read
// a key row belonging to another shard.
//
// Falls back to the plain StartNewRun when the shard's store cannot record a
// key. Silently dropping the key would be worse than not offering the feature:
// the run would start and never be deferred, which is the bug cleat#1186 is
// about. So a shard that cannot do it returns an error rather than a run.
func (s *ShardedStore) StartNewRunWithConcurrencyKey(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int, concurrencyKey string) (string, bool, error) {
	return s.StartNewRunWithOptions(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority, StartOptions{ConcurrencyKey: concurrencyKey})
}

// StartNewRunWithOptions routes like StartNewRun -- by RUN id -- and refuses
// rather than silently dropping what it cannot record. See StartOptions.
func (s *ShardedStore) StartNewRunWithOptions(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int, opts StartOptions) (string, bool, error) {
	if err := opts.Validate(); err != nil {
		return "", false, err
	}
	if err := checkSuppliedRunID("start_new_run", runID); err != nil {
		return "", false, err
	}
	if runID == "" {
		runID = uuid.New().String()
	}
	if tenantID == "" {
		tenantID = DefaultTenantUUID
	}
	shard := s.getShard(runID)
	if shard == nil {
		return "", false, fmt.Errorf("start_new_run: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	if opts == (StartOptions{}) {
		return shard.Store.StartNewRun(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority)
	}
	starter, ok := shard.Store.(interface {
		StartNewRunWithOptions(context.Context, string, string, int, json.RawMessage, string, string, int, StartOptions) (string, bool, error)
	})
	if !ok {
		// Refuse rather than drop. A silently discarded concurrency key starts
		// a run that is never deferred; a silently discarded limit starts one
		// that runs to its TENANT's bound instead of the tighter one asked for.
		// Both are worse than an error, because both look like success.
		return "", false, fmt.Errorf("start_new_run: shard %q cannot record per-run start options, so the run would silently ignore them", shard.Config.Name)
	}
	return starter.StartNewRunWithOptions(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority, opts)
}

// StartChildWorkflow places the child on the same shard as the parent.
// defVersion is passed through to the underlying store for version resolution.
func (s *ShardedStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	shard := s.getShard(parentID)
	if shard == nil {
		return "", fmt.Errorf("start_child_workflow: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.StartChildWorkflow(ctx, parentID, defName, inputJSON, defVersion, parentClosePolicy, priority)
}

// StartChildWorkflowAtomic routes by the root ancestor UUID (stripping .c suffix)
// so the child lands on the same shard as its family. Generates a shard-aligned
// ".c{step}.{rand}" child ID if childID is empty. The random suffix guarantees
// uniqueness across generations (a parent and its child can both be at step 5).
func (s *ShardedStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
	if err := checkSuppliedRunID("start_child_workflow_atomic", childID); err != nil {
		return "", err
	}
	if childID == "" {
		rootID := stripChildSuffix(parentID)
		// 12 hex chars from the UUID (48 bits) guarantees uniqueness within
		// the max 1000 children per parent (birthday bound P < 10^-9).
		randSuffix := strings.ReplaceAll(uuid.New().String(), "-", "")[:12]
		childID = fmt.Sprintf("%s.c%d.%s", rootID, event.Step, randSuffix)
	}
	shard := s.getShard(childID)
	if shard == nil {
		return "", fmt.Errorf("start_child_workflow_atomic: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.StartChildWorkflowAtomic(ctx, childID, parentID, defName, inputJSON, defVersion, parentClosePolicy, event, priority)
}

// GetChildResult routes by child run ID.
func (s *ShardedStore) GetChildResult(ctx context.Context, runID string) (ChildOutcome, error) {
	// Resolve the chain ACROSS shards before routing, not after. The concrete
	// stores resolve it too (cleat#955), but only within themselves -- and a
	// continue-as-new chain crosses shards routinely, because every
	// continuation gets a fresh id and getShard hashes the id. Routing on the
	// id the parent holds sends the question to the shard with run 1, whose
	// local walk sees no successor and answers with run 1's empty result: the
	// original defect, reappearing on exactly the deployment the per-store fix
	// looks like it covers.
	//
	// And ask again AFTER the read (cleat#4069), across shards for the same reason: the shard's own
	// GetChildResult follows its own successors, but a successor on ANOTHER shard is invisible to it,
	// so the chain can move to a different shard between this walk and that shard's read.
	return readChildOutcomeFollowingTheChain(ctx, runID, s.successorAcrossShards, func(ctx context.Context, terminal string) (ChildOutcome, error) {
		shard := s.getShard(terminal)
		if shard == nil {
			return ChildOutcome{}, fmt.Errorf("get_child_result: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
		}
		return shard.Store.GetChildResult(ctx, terminal)
	})
}

// ReapStaleInstances runs on every shard and returns the total reclaimed count.
func (s *ShardedStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	total := 0
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		// PER SHARD, not divided across them: each shard is its own database
		// with its own stall, and a shard that is fine should not have its
		// recovery slowed because a sibling is not. The worst case is
		// limit*len(shards) in one tick, which is the bound this is for.
		n, err := shard.Store.ReapStaleInstances(ctx, timeout, limit)
		if err != nil {
			return total, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// GetQueryState routes by workflow ID.
func (s *ShardedStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return "", fmt.Errorf("get_query_state: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetQueryState(ctx, workflowID, key)
}

// ListQueryState routes to the shard that owns the run, exactly as
// GetQueryState does. Published state lives on the instance row, so there is
// nothing to merge across shards.
func (s *ShardedStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("list_query_state: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ListQueryState(ctx, workflowID)
}

// ListWorkflows merges results from all shards.
func (s *ShardedStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	if filter.OrderState != "" {
		return s.listByState(ctx, filter)
	}

	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	limit := clampWorkflowListLimit(filter.Limit)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	cursors := make([]*shardListCursor, len(shards))
	for i, shard := range shards {
		cursors[i] = &shardListCursor{
			name:   shard.Config.Name,
			store:  shard.Store,
			filter: filter,
		}
	}

	// Declared nil rather than make([]WorkflowInstance, 0, limit): every store
	// in this package returns a nil slice for an empty listing, and nil and
	// empty are not interchangeable at the API boundary -- one marshals to
	// `null` and the other to `[]`. Preallocating changed that, and
	// TestListWorkflows_MaxLimit caught it. Whether `[]` is the better JSON
	// answer is a real question and not this change's to settle.
	var out []WorkflowInstance
	for taken := 0; taken < offset+limit; taken++ {
		best := -1
		var bestRow *WorkflowInstance
		for i, c := range cursors {
			row, err := c.peek(ctx)
			if err != nil {
				return nil, fmt.Errorf("shard %q: %w", c.name, err)
			}
			if row == nil {
				continue
			}
			if bestRow == nil || workflowListOrderLess(row, bestRow, filter.OrderAsc) {
				best, bestRow = i, row
			}
		}
		if best < 0 {
			break // every shard exhausted
		}
		if taken >= offset {
			out = append(out, *bestRow)
		}
		cursors[best].advance()
	}
	return out, nil
}

// workflowListOrderLess reports whether a sorts before b under the listing's
// order: `created_at DESC, id DESC`, or ASC for both when asc is set.
//
// It has to agree with workflowListOrder exactly. A merge whose comparison
// disagrees with the per-shard ORDER BY does not produce a differently-ordered
// result -- it produces a WRONG one, because it will take a row from one shard
// believing the others have nothing earlier when they do, and that row is then
// lost from the page rather than misplaced.
//
// It compares ids as BYTES, while each shard compares them under its id column's
// collation (case- and accent-insensitive on MySQL and SQL Server, and not byte
// order on PostgreSQL under a locale such as en_US.utf8). The two agree only
// because ShardedStore admits no supplied id outside shardedRunIDShape (see
// checkSuppliedRunID, cleat#4656): lowercase hex and digits at fixed positions
// order the same under every collation in play. Before that guard a supplied id
// such as "B..." beside "a..." was ordered differently by the merge and by a
// MySQL shard, and a run was lost at the seam. Widening that shape, or adding
// another creation path that takes an id, breaks this merge. The agreement holds
// for rows written through the sharded layer; rows written beneath it (per-shard
// stores via Shards()/ShardStore) or before the guard are outside it.
func workflowListOrderLess(a, b *WorkflowInstance, asc bool) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if asc {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.CreatedAt.After(b.CreatedAt)
	}
	if asc {
		return a.ID < b.ID
	}
	return a.ID > b.ID
}

// shardListChunk is how many rows one shard is asked for at a time.
//
// It is the store's own ceiling (clampWorkflowListLimit), so asking for more
// would be silently reduced to this anyway -- which is the trap the chunking
// exists to avoid. Fetching offset+limit in one call looks simpler and is
// wrong for any page past the first thousand rows: the shard returns 1000, the
// merge believes the shard is exhausted, and the tail of the result is missing
// with nothing reporting it.
const shardListChunk = 1000

// shardListCursor reads one shard's rows in order, a chunk at a time.
//
// Chunking rather than fetching offset+limit up front bounds what is held in
// memory to shards*chunk + limit, independent of how deep the page is. That
// matters because Offset is unbounded at the API, and the sharded path buffers
// in Go where the single-store path does not: an offset a single store answers
// with a slow OFFSET scan would otherwise be answered here by materialising the
// same number of rows per shard.
//
// The per-shard Offset it accumulates is a genuine offset WITHIN one shard,
// which is sound -- each shard's own order is total. That is precisely what the
// caller's Offset was not when it was handed to every shard unchanged
// (cleat#1197): an offset over a distributed set is not the sum of itself.
type shardListCursor struct {
	name   string
	store  WorkflowStore
	filter WorkflowFilter

	buf  []WorkflowInstance
	pos  int
	off  int
	done bool
}

// peek returns the cursor's current row, or nil when the shard is exhausted.
func (c *shardListCursor) peek(ctx context.Context) (*WorkflowInstance, error) {
	for c.pos >= len(c.buf) {
		if c.done {
			return nil, nil
		}
		f := c.filter
		f.Limit = shardListChunk
		f.Offset = c.off
		// A listing that carries a keyset position (filter.After) never asks a shard for a second chunk: the
		// position excludes an offset (ErrListCursorWithOffset), so the merge takes at most clampWorkflowListLimit
		// rows, which is shardListChunk, and every shard's first chunk already holds as many as the merge can
		// take. If that ever stopped being true the shard's own refusal would say so, loudly, rather than this
		// walking a position it cannot name.
		rows, err := c.store.ListWorkflows(ctx, f)
		if err != nil {
			return nil, err
		}
		// Advance by what came back rather than by the chunk size: a shard that
		// returns a short page has no more rows, and stepping past the gap
		// would skip whatever arrives there later.
		c.off += len(rows)
		c.buf, c.pos = rows, 0
		if len(rows) < shardListChunk {
			c.done = true
		}
	}
	return &c.buf[c.pos], nil
}

func (c *shardListCursor) advance() { c.pos++ }

// CountWorkflows sums the per-shard counts.
//
// Summing IS the right answer for a count, and the asymmetry with the listing
// above is worth keeping written down: a count is decomposable across shards
// because every row lives on exactly one of them, so the counts partition
// cleanly with no ordering question. ORDERED PAGING IS NOT decomposable, which
// is why ListWorkflows needs a merge and this needs a loop. It is also why the
// listing was wrong for as long as it was -- the shape that is correct here
// reads as if it ought to be correct there (cleat#1197).
func (s *ShardedStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	total := 0
	for _, shard := range shards {
		n, err := shard.Store.CountWorkflows(ctx, filter)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// GetWorkflowByID tries each shard (workflow could be on any shard).
func (s *ShardedStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	// Fast path: try the hashed shard first.
	shard := s.getShard(id)
	if shard != nil {
		wf, err := shard.Store.GetWorkflowByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if wf != nil {
			return wf, nil
		}
	}
	// Fallback: scan remaining shards.
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, other := range shards {
		if other == shard {
			continue
		}
		wf, err := other.Store.GetWorkflowByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if wf != nil {
			return wf, nil
		}
	}
	return nil, nil
}

// GetTerminalRun follows a ContinueAsNew chain forward from id. See
// WorkflowStore.
//
// Delegated per hop rather than to one shard, because a chain is NOT
// shard-local: every continuation gets a fresh id, and getShard hashes the id,
// so successive runs of one chain routinely land on different shards. Walking
// inside a single shard's GetTerminalRun would stop at the first hop that
// moved, and report an intermediate run as terminal -- a wrong answer rather
// than an error, which is the failure mode worth avoiding here.
//
// So the walk stays at this level and each successor lookup is a fan-out, the
// same way GetWorkflowByID already scans shards for one id.
//
// The fan-out asks runSuccessorFinder, NOT GetTerminalRun. That is the fix for
// the bug this design was already meant to avoid and did not: a per-shard
// GetTerminalRun reads its head first and returns nil when the shard does not
// hold the id, so the shard holding the SUCCESSOR -- which by definition does
// not hold its predecessor -- returned nil before ever consulting
// continued_from. Every cross-shard hop was invisible, and the walk stopped at
// the first one, reporting an intermediate run as terminal. Exactly the wrong
// answer the comment above says the design exists to prevent, which is why
// TestShardedGetTerminalRunCrossesAShardBoundary is written against mocks that
// answer only for ids they hold.
func (s *ShardedStore) GetTerminalRun(ctx context.Context, id string) (*WorkflowInstance, error) {
	return walkToTerminalRun(ctx, id, s.successorAcrossShards, s.GetWorkflowByID)
}

// successorAcrossShards asks every shard which run continued from cur.
//
// A chain is not shard-local: every continuation gets a fresh id and getShard
// hashes the id, so run N and run N+1 routinely live on different shards. Only
// one shard can hold the successor, and which one is not predictable from cur,
// so this asks all of them.
func (s *ShardedStore) successorAcrossShards(ctx context.Context, cur string) (string, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, sh := range shards {
		finder, ok := sh.Store.(runSuccessorFinder)
		if !ok {
			// Loudly, not silently. A shard that cannot answer the successor
			// question makes every chain crossing into it invisible, and the
			// symptom is a plausible id rather than an error -- the failure
			// mode this whole mechanism is about.
			return "", fmt.Errorf("sharded chain walk: shard %q (%T) cannot look up "+
				"continue-as-new successors, so a chain crossing it would silently "+
				"appear to end", sh.Config.Name, sh.Store)
		}
		next, err := finder.successorOfRun(ctx, cur)
		if err != nil {
			return "", err
		}
		if next != "" {
			return next, nil
		}
	}
	return "", nil
}

// CreateSchedule registers a schedule on every shard.
func (s *ShardedStore) CreateSchedule(ctx context.Context, sch Schedule) error {
	return s.forEachShard(func(store WorkflowStore) error {
		return store.CreateSchedule(ctx, sch)
	})
}

// ListSchedules merges schedules from all shards (deduped by name).
func (s *ShardedStore) ListSchedules(ctx context.Context) ([]Schedule, error) {
	seen := make(map[string]bool)
	var all []Schedule
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		schedules, err := shard.Store.ListSchedules(ctx)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		for _, sch := range schedules {
			if !seen[sch.Name] {
				seen[sch.Name] = true
				all = append(all, sch)
			}
		}
	}
	return all, nil
}

// DeleteSchedule removes a schedule from every shard.
func (s *ShardedStore) DeleteSchedule(ctx context.Context, name string) error {
	return s.forEachShard(func(store WorkflowStore) error {
		return store.DeleteSchedule(ctx, name)
	})
}

// SetScheduleEnabled updates a schedule on every shard.
func (s *ShardedStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	return s.forEachShard(func(store WorkflowStore) error {
		return store.SetScheduleEnabled(ctx, name, enabled)
	})
}

// GetDueSchedules collects due schedules from every shard (deduped by name).
func (s *ShardedStore) GetDueSchedules(ctx context.Context) ([]Schedule, error) {
	seen := make(map[string]bool)
	var all []Schedule
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		schedules, err := shard.Store.GetDueSchedules(ctx)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		for _, sch := range schedules {
			if !seen[sch.Name] {
				seen[sch.Name] = true
				all = append(all, sch)
			}
		}
	}
	return all, nil
}

// LoadWorkflowMaxMemoryMB reads only the designated definition shard. A
// partially replicated deploy can leave an older request on another shard.
func (s *ShardedStore) LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error) {
	shard := s.getShard(defName)
	if shard == nil {
		return 0, fmt.Errorf("load workflow memory limit: no designated shard for %q", defName)
	}
	reader, ok := shard.Store.(WorkflowMemoryLimitReader)
	if !ok {
		return 0, fmt.Errorf("load workflow memory limit: designated shard for %q has no memory limit reader", defName)
	}
	return reader.LoadWorkflowMaxMemoryMB(ctx, defName, defVersion)
}

// LoadWorkflowConfig tries the designated shard first, then the rest (defs are replicated; see LoadWASM).
func (s *ShardedStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	var lastErr error
	shards, _ := s.defShards(defName)
	for _, shard := range shards {
		maxHistory, err := shard.Store.LoadWorkflowConfig(ctx, defName, defVersion)
		if err == nil {
			return maxHistory, nil
		}
		lastErr = err
	}
	return 0, lastErr
}

// LoadDAGSpec tries the designated shard first, then the rest (defs are replicated; see LoadWASM).
func (s *ShardedStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	var lastErr error
	shards, _ := s.defShards(defName)
	for _, shard := range shards {
		spec, err := shard.Store.LoadDAGSpec(ctx, defName, defVersion)
		if err == nil {
			return spec, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// TraceWorkflow routes by workflow ID.
func (s *ShardedStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("trace_workflow: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.TraceWorkflow(ctx, workflowID, traceID)
}

// GetCompactionCandidates runs on every shard and merges results.
func (s *ShardedStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	seen := make(map[string]bool)
	var all []string
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		ids, err := shard.Store.GetCompactionCandidates(ctx, threshold, limit)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				all = append(all, id)
			}
		}
	}
	if len(all) > limit && limit > 0 {
		all = all[:limit]
	}
	return all, nil
}

// LoadCompactionState routes by workflow ID.
func (s *ShardedStore) LoadCompactionState(ctx context.Context, workflowID string) (*CompactionState, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("load_compaction_state: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.LoadCompactionState(ctx, workflowID)
}

// CompactHistory routes by workflow ID.
func (s *ShardedStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("compact_history: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CompactHistory(ctx, workflowID, compactionState, compactionStep, keepStep)
}

// ---------------------------------------------------------------------------
// SignalStore compatibility
// ---------------------------------------------------------------------------

// PollSignal satisfies the SignalStore interface.  It routes by workflow ID.
func (s *ShardedStore) PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return SignalDelivery{}, false, fmt.Errorf("poll_signal: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.PollSignal(ctx, workflowID, signalName)
}

// PollCancellation satisfies the SignalStore interface.  It routes by workflow ID.
func (s *ShardedStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return false, "", fmt.Errorf("poll_cancellation: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.PollCancellation(ctx, workflowID)
}

// GetAllowedSignalCallers routes by workflow ID.
func (s *ShardedStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("get_allowed_signal_callers: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetAllowedSignalCallers(ctx, workflowID)
}

// PickVersionByRouting checks A/B routing rules for the given workflow name.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	shard := s.getShard(workflowName)
	if shard == nil {
		return 0, nil
	}
	return shard.Store.PickVersionByRouting(ctx, workflowName)
}

// ResolveVersionByTag resolves a tag to a workflow definition version.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	shard := s.getShard(workflowName)
	if shard == nil {
		return 0, nil
	}
	return shard.Store.ResolveVersionByTag(ctx, workflowName, tag)
}

// SetWorkflowTag assigns a tag to a specific version.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	shard := s.getShard(workflowName)
	if shard == nil {
		return fmt.Errorf("set_workflow_tag: no shard available")
	}
	return shard.Store.SetWorkflowTag(ctx, workflowName, version, tag)
}

// RemoveWorkflowTag deletes a tag assignment.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	shard := s.getShard(workflowName)
	if shard == nil {
		return fmt.Errorf("remove_workflow_tag: no shard available")
	}
	return shard.Store.RemoveWorkflowTag(ctx, workflowName, tag)
}

// GetWorkflowTag returns the version for a given tag.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	shard := s.getShard(workflowName)
	if shard == nil {
		return 0, fmt.Errorf("get_workflow_tag: no shard available")
	}
	return shard.Store.GetWorkflowTag(ctx, workflowName, tag)
}

// GetWorkflowTags returns all tag -> version mappings for a workflow.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	shard := s.getShard(workflowName)
	if shard == nil {
		return nil, fmt.Errorf("get_workflow_tags: no shard available")
	}
	return shard.Store.GetWorkflowTags(ctx, workflowName)
}

// SetRoutingRule creates a routing rule for a workflow version.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	shard := s.getShard(workflowName)
	if shard == nil {
		return fmt.Errorf("set_routing_rule: no shard available")
	}
	return shard.Store.SetRoutingRule(ctx, workflowName, targetVersion, weight)
}

// RemoveRoutingRule deletes a routing rule by ID, scoped to workflowName.
//
// This used to fan out to every shard (#948, then #946's second half), because
// the caller had an id but not the key the row was placed under: rule ids are
// database-assigned UUIDs with no relationship to the workflow name, so
// getShard(ruleID) was the wrong shard almost every time, and later, once
// every dialect checked rows-affected, n-1 shards legitimately reporting
// ErrRoutingRuleNotFound had to be walked through rather than treated as
// failure.
//
// cleat#3168 gives this method the same workflowName its siblings
// (SetRoutingRule, GetRoutingRules) already route by, which removes the
// reason for any of that: the shard holding a rule is now known in advance,
// the same way it always was for setting or listing one.
func (s *ShardedStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	shard := s.getShard(workflowName)
	if shard == nil {
		return fmt.Errorf("remove_routing_rule: no shard available")
	}
	return shard.Store.RemoveRoutingRule(ctx, workflowName, ruleID)
}

// GetRoutingRules returns all routing rules for a workflow.
// Delegates to the shard determined by the workflow name.
func (s *ShardedStore) GetRoutingRules(ctx context.Context, workflowName string) ([]RoutingRule, error) {
	shard := s.getShard(workflowName)
	if shard == nil {
		return nil, fmt.Errorf("get_routing_rules: no shard available")
	}
	return shard.Store.GetRoutingRules(ctx, workflowName)
}

// CreatePromise routes by workflow ID.
func (s *ShardedStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("create_promise: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CreatePromise(ctx, workflowID, promiseName, promiseID)
}

// ResolvePromise fans out: a settler has no workflow ID to route by.
//
// Every other promise call routes by workflow ID, but settling is done by
// something that holds only the promise ID -- that is the whole point of a
// promise -- so there is nothing to hash. The shard holding the row is found
// by asking each in turn, as ReapStaleInstances does.
//
// ErrPromiseNotFound from a shard means "not here", so it continues; any other
// error is real and stops. If no shard has it, the ErrPromiseNotFound is the
// honest answer and is returned.
func (s *ShardedStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	return s.settleAcrossShards(ctx, "resolve_promise", func(st WorkflowStore) error {
		return st.ResolvePromise(ctx, promiseID, result)
	})
}

// RejectPromise fans out, as ResolvePromise does and for the same reason.
func (s *ShardedStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	return s.settleAcrossShards(ctx, "reject_promise", func(st WorkflowStore) error {
		return st.RejectPromise(ctx, promiseID, errMsg)
	})
}

// settleAcrossShards applies settle to each shard until one reports something
// other than ErrPromiseNotFound.
func (s *ShardedStore) settleAcrossShards(ctx context.Context, op string, settle func(WorkflowStore) error) error {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	if len(shards) == 0 {
		return fmt.Errorf("%s: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG", op)
	}
	for _, shard := range shards {
		err := settle(shard.Store)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrPromiseNotFound) {
			return fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
	}
	return ErrPromiseNotFound
}

// GetPromise routes by workflow ID.
func (s *ShardedStore) GetPromise(ctx context.Context, workflowID, promiseID string) (string, string, string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return "", "", "", fmt.Errorf("get_promise: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetPromise(ctx, workflowID, promiseID)
}

// ListPromises routes by workflow ID.
func (s *ShardedStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("list_promises: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ListPromises(ctx, workflowID)
}

// ---------------------------------------------------------------------------
// Quota methods
// ---------------------------------------------------------------------------

// GetChildCount routes by parent workflow ID.
func (s *ShardedStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	shard := s.getShard(parentWorkflowID)
	if shard == nil {
		return 0, fmt.Errorf("get_child_count: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetChildCount(ctx, parentWorkflowID)
}

// OriginalChildRunIDs routes to the shard holding the parent, exactly as
// GetChildCount does: children live on their parent's shard.
func (s *ShardedStore) OriginalChildRunIDs(ctx context.Context, parentWorkflowID string) ([]string, error) {
	shard := s.getShard(parentWorkflowID)
	if shard == nil {
		return nil, fmt.Errorf("original_child_run_ids: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.OriginalChildRunIDs(ctx, parentWorkflowID)
}

// GetConcurrencyKeyCount routes by workflow ID.
func (s *ShardedStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return 0, fmt.Errorf("get_concurrency_key_count: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetConcurrencyKeyCount(ctx, workflowID)
}

// GetEventCount returns the event_count for a workflow instance.
func (s *ShardedStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return 0, fmt.Errorf("get_event_count: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetEventCount(ctx, workflowID)
}

// AcquireConcurrencyKey routes by key text hash for consistent sharding.
func (s *ShardedStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	shard := s.getShard(key)
	if shard == nil {
		return false, fmt.Errorf("acquire_concurrency_key: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.AcquireConcurrencyKey(ctx, key, workflowID, ttl)
}

// GetConcurrencyKeyHolder routes by key text hash, the same way the acquire
// above does -- so the holder is read from the shard that refused the acquire,
// which is the only one that can have it.
//
// Present so a sharded deployment gets the same refusal message as a
// single-store one (cleat#1172). Without it the HTTP layer's optional
// interface assertion fails, and sharded installs quietly keep the older 409
// that names only the key the caller supplied -- a difference nobody would
// think to look for, because nothing errors.
func (s *ShardedStore) GetConcurrencyKeyHolder(ctx context.Context, key string) (ConcurrencyKeyHolder, error) {
	shard := s.getShard(key)
	if shard == nil {
		return ConcurrencyKeyHolder{}, fmt.Errorf("get_concurrency_key_holder: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	holder, ok := shard.Store.(interface {
		GetConcurrencyKeyHolder(context.Context, string) (ConcurrencyKeyHolder, error)
	})
	if !ok {
		// A shard backed by a store that cannot answer. Not an error: the
		// caller treats an unheld key and an unanswerable one alike, and the
		// refusal still stands.
		return ConcurrencyKeyHolder{}, nil
	}
	return holder.GetConcurrencyKeyHolder(ctx, key)
}

// ReleaseConcurrencyKey routes by key text hash.
func (s *ShardedStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	shard := s.getShard(key)
	if shard == nil {
		return false, fmt.Errorf("release_concurrency_key: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ReleaseConcurrencyKey(ctx, key, workflowID)
}

// ReleaseWorkflowConcurrencyKeys routes by workflow ID.
func (s *ShardedStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("release_workflow_concurrency_keys: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ReleaseWorkflowConcurrencyKeys(ctx, workflowID)
}

// ReapExpiredConcurrencyKeys runs on every shard and returns the total count.
func (s *ShardedStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	var total int64
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.ReapExpiredConcurrencyKeys(ctx)
		if err != nil {
			return total, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// Sticky Session methods (Feature 10)
// ---------------------------------------------------------------------------

// UpdateStickyWorker routes by workflow ID.
func (s *ShardedStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("update_sticky_worker: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.UpdateStickyWorker(ctx, workflowID, workerID)
}

// SetAllowedSignalCallers routes by workflow ID.
func (s *ShardedStore) SetAllowedSignalCallers(ctx context.Context, workflowID string, callers []string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("set_allowed_signal_callers: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.SetAllowedSignalCallers(ctx, workflowID, callers)
}

// ClearStickyWorker routes by workflow ID.
func (s *ShardedStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("clear_sticky_worker: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ClearStickyWorker(ctx, workflowID)
}

// ---------------------------------------------------------------------------
// Update Request methods (Feature 3: Update Handler)
// ---------------------------------------------------------------------------

// CreateUpdateRequest routes by workflow ID.
func (s *ShardedStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("create_update_request: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CreateUpdateRequest(ctx, workflowID, updateName, payload, promiseID)
}

// CreateUpdateRequestWithCaller routes as CreateUpdateRequest does (getShard, not onHolder). A shard whose store records callers gets the caller; one that does not gets the plain
// CreateUpdateRequest, records no caller, and the returned request id is "" (that store does not report the id it made).
func (s *ShardedStore) CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (string, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return "", fmt.Errorf("create_update_request: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	if cs, ok := shard.Store.(CallerRecordingStore); ok {
		return cs.CreateUpdateRequestWithCaller(ctx, workflowID, updateName, payload, promiseID, caller)
	}
	return "", shard.Store.CreateUpdateRequest(ctx, workflowID, updateName, payload, promiseID)
}

// GetPendingUpdateRequests routes by workflow ID.
func (s *ShardedStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("get_pending_update_requests: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetPendingUpdateRequests(ctx, workflowID)
}

// CompleteUpdateRequest routes by workflow ID.
func (s *ShardedStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("complete_update_request: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.CompleteUpdateRequest(ctx, workflowID, requestID, result, errMsg)
}

// ---- Version management methods ----

// GetWorkflowDef delegates to the shard determined by the workflow name.
func (s *ShardedStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	shard := s.getShard(name)
	if shard == nil {
		return nil, fmt.Errorf("get_workflow_def: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetWorkflowDef(ctx, name, version)
}

// GetActiveInstanceCountsByVersion queries each shard and aggregates results.
func (s *ShardedStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	result := make(map[string]int)
	err := s.forEachShard(func(store WorkflowStore) error {
		counts, err := store.GetActiveInstanceCountsByVersion(ctx)
		if err != nil {
			return err
		}
		for k, v := range counts {
			result[k] += v
		}
		return nil
	})
	return result, err
}

// ResolveLatestVersion delegates to the shard determined by the workflow name.
func (s *ShardedStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	shard := s.getShard(defName)
	if shard == nil {
		return 0, fmt.Errorf("resolve_latest_version: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ResolveLatestVersion(ctx, defName)
}

// ValidateVersion delegates to the shard determined by the workflow name.
func (s *ShardedStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	shard := s.getShard(defName)
	if shard == nil {
		return false, fmt.Errorf("validate_version: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.ValidateVersion(ctx, defName, defVersion)
}

// RecordWorkflowMemorySample routes by defName hash for consistent shard affinity.
func (s *ShardedStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	shard := s.getShard(defName)
	if shard == nil {
		return fmt.Errorf("record_memory_sample: no shard available")
	}
	return shard.Store.RecordWorkflowMemorySample(ctx, defName, sampleBytes)
}

// LoadMemoryEstimates fans out to all shards and merges results.
func (s *ShardedStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	result := make(map[string]float64)
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		estimates, err := shard.Store.LoadMemoryEstimates(ctx)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		for k, v := range estimates {
			result[k] = v
		}
	}
	return result, nil
}

// LoadMemoryStats fans out to all shards and appends results.
func (s *ShardedStore) LoadMemoryStats(ctx context.Context) ([]WorkflowMemoryStats, error) {
	var all []WorkflowMemoryStats
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		stats, err := shard.Store.LoadMemoryStats(ctx)
		if err != nil {
			return nil, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		all = append(all, stats...)
	}
	return all, nil
}

// QueueDepth fans out to all shards and sums the counts.
func (s *ShardedStore) QueueDepth(ctx context.Context) (int64, error) {
	var total int64
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.QueueDepth(ctx)
		if err != nil {
			return total, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// CleanupMemorySamples fans out to all shards and sums deleted counts.
func (s *ShardedStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	var total int64
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.CleanupMemorySamples(ctx, maxSamplesPerDef)
		if err != nil {
			return total, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// DeleteExpiredEvents fans out to all shards and sums the deleted counts.
// Errors from individual shards are collected and returned as a single
// multi-error; remaining shards are still processed.
func (s *ShardedStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	var total int64
	var errs []string
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.DeleteExpiredEvents(ctx, olderThan)
		if err != nil {
			errs = append(errs, fmt.Sprintf("shard %q: %v", shard.Config.Name, err))
			continue
		}
		total += n
	}
	if len(errs) > 0 {
		return total, fmt.Errorf("DeleteExpiredEvents errors: %s", strings.Join(errs, "; "))
	}
	return total, nil
}

func (s *ShardedStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	var total int64
	var errs []string
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.ClearExpiredCompactionState(ctx, olderThan)
		if err != nil {
			errs = append(errs, fmt.Sprintf("shard %q: %v", shard.Config.Name, err))
			continue
		}
		total += n
	}
	if len(errs) > 0 {
		return total, fmt.Errorf("ClearExpiredCompactionState errors: %s", strings.Join(errs, "; "))
	}
	return total, nil
}

// TerminateWorkflow routes by workflow ID.
func (s *ShardedStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.onHolder(ctx, "terminate_workflow", workflowID, func(shard *Shard) error {
		return shard.Store.TerminateWorkflow(ctx, workflowID, reason)
	})
}

// CancelWorkflow dispatches to the shard owning this workflow. cleat#1153.
func (s *ShardedStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.onHolder(ctx, "cancel_workflow", workflowID, func(shard *Shard) error {
		return shard.Store.CancelWorkflow(ctx, workflowID, reason)
	})
}

// CancelWorkflowReceipt, TerminateWorkflowReceipt and RequestCancellationReceipt implement SettleReceiptStore by routing to the shard owning the ADDRESSED workflow (cleat#4340). The
// chain walk happens inside that shard, which holds a run's successor (a continue inserts it on the old run's shard). A shard whose store has no receipt form still does the verb,
// and its receipt says only that the addressed run was acted on. A successor addressed by its OWN id used to route by that id's hash to a shard that need not hold it; the verbs now
// find the shard that does (onHolder, shardHoldingRun; cleat#4500).
func (s *ShardedStore) CancelWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var r SettleReceipt
	err := s.onHolder(ctx, "cancel_workflow", workflowID, func(shard *Shard) error {
		if rs, ok := shard.Store.(SettleReceiptStore); ok {
			var err error
			r, err = rs.CancelWorkflowReceipt(ctx, workflowID, reason)
			return err
		}
		r = SettleReceipt{SettledRun: workflowID}
		return shard.Store.CancelWorkflow(ctx, workflowID, reason)
	})
	return r, err
}

func (s *ShardedStore) TerminateWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var r SettleReceipt
	err := s.onHolder(ctx, "terminate_workflow", workflowID, func(shard *Shard) error {
		if rs, ok := shard.Store.(SettleReceiptStore); ok {
			var err error
			r, err = rs.TerminateWorkflowReceipt(ctx, workflowID, reason)
			return err
		}
		r = SettleReceipt{SettledRun: workflowID}
		return shard.Store.TerminateWorkflow(ctx, workflowID, reason)
	})
	return r, err
}

func (s *ShardedStore) RequestCancellationReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	// Found first, like RequestCancellation (cleat#4500). A store used to answer a cancel that matched no row with success (cleat#4503); a run no shard holds is ErrWorkflowNotFound.
	shard, err := s.shardHoldingRun(ctx, "request_cancellation", workflowID)
	if err != nil {
		return SettleReceipt{}, err
	}
	if rs, ok := shard.Store.(SettleReceiptStore); ok {
		return rs.RequestCancellationReceipt(ctx, workflowID, reason)
	}
	return SettleReceipt{SettledRun: workflowID}, shard.Store.RequestCancellation(ctx, workflowID, reason)
}

// errShardCannotGuard is what a guarded cancel returns when the shard that holds the run has a store without GuardedSettleStore. It is ErrAdminOpNotImplemented (501 at the worker),
// and nothing is written: the unguarded verb is never the fallback, because the guard is the reason the caller asked for this form (cleat#3552 S5c-1).
func errShardCannotGuard(shard *Shard) error {
	return adminErrorf(ErrAdminOpNotImplemented, "the shard's store (%T) cannot run a guarded cancel", shard.Store)
}

// refuseIfSuspendedElsewhere is the part of a guarded cancel's suspension check that the holding shard cannot do for itself (cleat#3552 S5c-1). The holding shard's store locks and reads
// ITS copy of the tenant's admin.tenants row, and on a deployment whose shards are separate databases the tenant's suspension may be written to a different shard's copy. So, like
// IsTenantSuspended, the answer is "suspended if ANY shard says so": every shard except the holder is asked, and one yes is ErrTenantSuspended.
//
// WHAT IS AND IS NOT ORDERED. The holder's own read is under the tenant row lock, ordered against a suspend on that shard. The other shards are an UNLOCKED read, taken before the holder's
// transaction starts: a suspend that commits on another shard after this read and before the cancel writes is not ordered against it. The cancel is refused whenever any shard already
// said suspended when it was asked, which is the guarantee a sharded deployment has.
//
// FAILS CLOSED. A shard that errors or cannot answer (ErrTenantSuspensionUnanswerable) refuses the cancel; and when the store is sharded over more than one shard and the holder's store does
// not say which tenant it is scoped to, the other shards cannot be asked and the cancel is refused (ErrAdminOpNotImplemented), never done unchecked. With a single shard there is nothing
// else to ask, and the holder's own check is the whole of it.
func (s *ShardedStore) refuseIfSuspendedElsewhere(ctx context.Context, holder *Shard) error {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	if len(shards) <= 1 {
		return nil
	}
	scoped, ok := holder.Store.(interface{ scopedTenantID() string })
	if !ok {
		return adminErrorf(ErrAdminOpNotImplemented, "the shard's store (%T) does not say which tenant it is scoped to, so the other shards cannot be asked whether it is suspended", holder.Store)
	}
	tenantID := scoped.scopedTenantID()
	for _, sh := range shards {
		if sh == holder {
			continue
		}
		suspended, err := TenantSuspended(ctx, sh.Store, tenantID)
		if err != nil {
			return fmt.Errorf("guarded cancel: is tenant suspended: shard %q: %w", sh.Config.Name, err)
		}
		if suspended {
			return ErrTenantSuspended
		}
	}
	return nil
}

// CancelWorkflowGuardedReceipt and RequestCancellationGuardedReceipt implement GuardedSettleStore by routing exactly as the unguarded receipts do, to the shard that holds the run
// (cleat#3552 S5c-1). The shard's own store applies the guard in its own database, so the tenant row it locks and reads is that shard's copy; the OTHER shards' copies are read first by
// refuseIfSuspendedElsewhere, so a tenant suspended on any shard is refused. A shard whose store cannot guard fails closed (errShardCannotGuard) rather than doing the unguarded verb.
//
// `incarnation` is forwarded to the holder shard's store as it is. The worker's cancel-guarded route does not reach this store (S5e-3): a sharded worker answers 501
// incarnation_lock_unavailable before it, because the holder shard's admin.tenants is not provably the row a tenant drop locks. Only a caller of the engine API gets here.
func (s *ShardedStore) CancelWorkflowGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	var r SettleReceipt
	err := s.onHolder(ctx, "cancel_workflow", workflowID, func(shard *Shard) error {
		gs, ok := shard.Store.(GuardedSettleStore)
		if !ok {
			return errShardCannotGuard(shard)
		}
		if err := s.refuseIfSuspendedElsewhere(ctx, shard); err != nil {
			return err
		}
		var err error
		r, err = gs.CancelWorkflowGuardedReceipt(ctx, workflowID, reason, incarnation)
		return err
	})
	return r, err
}

func (s *ShardedStore) RequestCancellationGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	shard, err := s.shardHoldingRun(ctx, "request_cancellation", workflowID)
	if err != nil {
		return SettleReceipt{}, err
	}
	gs, ok := shard.Store.(GuardedSettleStore)
	if !ok {
		return SettleReceipt{}, errShardCannotGuard(shard)
	}
	if err := s.refuseIfSuspendedElsewhere(ctx, shard); err != nil {
		return SettleReceipt{}, err
	}
	return gs.RequestCancellationGuardedReceipt(ctx, workflowID, reason, incarnation)
}

// LoadEventHistoryBatch returns event histories for multiple workflow IDs
// by dispatching per-ID to the appropriate shard.
func (s *ShardedStore) LoadEventHistoryBatch(ctx context.Context, workflowIDs []string) (map[string][]EventRecord, error) {
	result := make(map[string][]EventRecord, len(workflowIDs))
	for _, id := range workflowIDs {
		shard := s.getShard(id)
		if shard == nil {
			continue
		}
		events, err := shard.Store.LoadEventHistory(ctx, id)
		if err != nil {
			return nil, err
		}
		result[id] = events
	}
	return result, nil
}

// DeleteDeadLetteredWorkflows fans out to all shards and sums the deleted counts.
func (s *ShardedStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var total int64
	var errs []string
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.DeleteDeadLetteredWorkflows(ctx, olderThan)
		if err != nil {
			errs = append(errs, fmt.Sprintf("shard %q: %v", shard.Config.Name, err))
			continue
		}
		total += n
	}
	if len(errs) > 0 {
		return total, fmt.Errorf("DeleteDeadLetteredWorkflows errors: %s", strings.Join(errs, "; "))
	}
	return total, nil
}

// DeleteCompletedWorkflows fans out to all shards and sums the deleted counts.
func (s *ShardedStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var total int64
	var errs []string
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		n, err := shard.Store.DeleteCompletedWorkflows(ctx, olderThan)
		if err != nil {
			errs = append(errs, fmt.Sprintf("shard %q: %v", shard.Config.Name, err))
			continue
		}
		total += n
	}
	if len(errs) > 0 {
		return total, fmt.Errorf("DeleteCompletedWorkflows errors: %s", strings.Join(errs, "; "))
	}
	return total, nil
}

// metricsStore is a local interface for type-asserting whether a shard's
// underlying store supports metrics collection methods. This mirrors the
// MetricsStore interface in cmd/cleat-worker/metrics_store.go but lives
// in the host package to avoid import cycles.
type metricsStore interface {
	CountStalledWorkflows(ctx context.Context, threshold time.Duration) (int, error)
	CountEventHistoryTotal(ctx context.Context) (int, error)
	EstimateEventHistorySize(ctx context.Context) (int64, error)
	CountActiveConcurrencyKeys(ctx context.Context) (int, error)
	CountConcurrencyKeysExpiringSoon(ctx context.Context, within time.Duration) (int, error)
}

// PostgresStore must satisfy metricsStore in FULL. Every method below reaches
// its shards through a single assertion to this interface, so one missing
// method does not disable one metric -- it makes the assertion fail, sends
// every shard down the `continue`, and returns (0, nil) from all four. A
// compile-time check because the runtime symptom is a zero, and a zero is what
// a healthy system reports.
var _ metricsStore = (*PostgresStore)(nil)

// AND ShardedStore, which was missing and should not have been. It reaches its
// shards through the assertion above, but it must also SATISFY the interface
// itself -- the worker type-asserts w.store.(MetricsStore) at runtime, so a
// ShardedStore missing one method disables all of the metrics silently rather
// than failing the build. That is the same failure cleat#1317 found the first
// time, one level out: adding CountConcurrencyKeysExpiringSoon compiled clean
// and would have turned every metric off on sharded deployments.
var _ metricsStore = (*ShardedStore)(nil)

// ---------------------------------------------------------------------------
// MetricsStore implementation (fans out to all shards and aggregates)
// ---------------------------------------------------------------------------

// CountStalledWorkflows returns the maximum stalled count across all shards.
// Using max rather than sum because stalled workflows on different shards are
// independent — the max captures the worst-case shard, which is the most
// actionable signal for operator attention.
func (s *ShardedStore) CountStalledWorkflows(ctx context.Context, threshold time.Duration) (int, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	var maxCount int
	for _, shard := range shards {
		ms, ok := shard.Store.(metricsStore)
		if !ok {
			continue
		}
		n, err := ms.CountStalledWorkflows(ctx, threshold)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		if n > maxCount {
			maxCount = n
		}
	}
	return maxCount, nil
}

// CountEventHistoryTotal returns the total row count across all shards.
func (s *ShardedStore) CountEventHistoryTotal(ctx context.Context) (int, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	var total int
	for _, shard := range shards {
		ms, ok := shard.Store.(metricsStore)
		if !ok {
			continue
		}
		n, err := ms.CountEventHistoryTotal(ctx)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// EstimateEventHistorySize returns the estimated total size across all shards.
func (s *ShardedStore) EstimateEventHistorySize(ctx context.Context) (int64, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	var total int64
	for _, shard := range shards {
		ms, ok := shard.Store.(metricsStore)
		if !ok {
			continue
		}
		n, err := ms.EstimateEventHistorySize(ctx)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// CountConcurrencyKeysExpiringSoon returns the total across all shards.
//
// SUM, not max -- unlike CountStalledWorkflows, which takes the worst shard
// because stalls are independent. A key nearing expiry is a unit of work the
// sweep owes, and what an operator wants is how much is owed in total.
func (s *ShardedStore) CountConcurrencyKeysExpiringSoon(ctx context.Context, within time.Duration) (int, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	var total int
	for _, shard := range shards {
		ms, ok := shard.Store.(metricsStore)
		if !ok {
			continue
		}
		n, err := ms.CountConcurrencyKeysExpiringSoon(ctx, within)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// CountActiveConcurrencyKeys returns the total active concurrency keys across all shards.
func (s *ShardedStore) CountActiveConcurrencyKeys(ctx context.Context) (int, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	var total int
	for _, shard := range shards {
		ms, ok := shard.Store.(metricsStore)
		if !ok {
			continue
		}
		n, err := ms.CountActiveConcurrencyKeys(ctx)
		if err != nil {
			return 0, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// StreamEventHistory routes by workflow ID.
func (s *ShardedStore) StreamEventHistory(ctx context.Context, workflowID string, pageSize int) (<-chan EventRecord, <-chan error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		errCh := make(chan error, 1)
		errCh <- fmt.Errorf("stream_event_history: no shard available for workflow %s", workflowID)
		ch := make(chan EventRecord)
		close(ch)
		return ch, errCh
	}
	return shard.Store.StreamEventHistory(ctx, workflowID, pageSize)
}

// ResolveTenantFromAPIKey looks up a tenant UUID by API key hash across all shards.
func (s *ShardedStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	tenantID, _, err := s.ResolveAPIKey(ctx, keyHash)
	return tenantID, err
}

// keyIDResolver is what a shard's store offers when it can say which key it resolved. It is the
// engine-side spelling of auth.KeyResolver's method, repeated here because the two packages import
// neither each other.
type keyIDResolver interface {
	ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error)
}

// keyGrantResolver is keyIDResolver plus the key's act_on_behalf grant (cleat#4514 S3): the engine-side
// spelling of auth.GrantResolver's method, repeated for the same reason.
type keyGrantResolver interface {
	ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error)
}

// ResolveAPIKey is ResolveTenantFromAPIKey plus the key's own id (cleat#3623), asked of the shards in
// the same order. A shard whose store cannot name the key still resolves the tenant, with a nil key id,
// which the middleware reads as "no subject" -- the behaviour before this existed. It answers through
// ResolveAPIKeyGrant, dropping the grant.
func (s *ShardedStore) ResolveAPIKey(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, err error) {
	tenantID, keyID, _, _, _, _, err = s.ResolveAPIKeyGrant(ctx, keyHash)
	return tenantID, keyID, err
}

// ResolveAPIKeyGrant is ResolveAPIKey plus the key's act_on_behalf grant (cleat#4514 S3), asked of the
// shards in the same order. It satisfies auth.GrantResolver.
//
// A shard whose store cannot load a grant falls back to the key-id and then the tenant-only paths, with NO
// grant: that is the behaviour before this existed, and a key with no grant refuses a subject token. A shard
// whose grant statement ERRORS is a failed resolution for that shard, never "no grant": the grant arrives in
// the same row as the key, so there is no second query that could fail into a grant-less answer.
func (s *ShardedStore) ResolveAPIKeyGrant(ctx context.Context, keyHash []byte) (tenantID, keyID uuid.UUID, actOnBehalf bool, issuer, audience string, maxAgeSeconds int64, err error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		if gr, ok := shard.Store.(keyGrantResolver); ok {
			if tid, kid, on, iss, aud, age, err := gr.ResolveAPIKeyGrant(ctx, keyHash); err == nil {
				return tid, kid, on, iss, aud, age, nil
			}
			continue
		}
		if kr, ok := shard.Store.(keyIDResolver); ok {
			if tid, kid, err := kr.ResolveAPIKey(ctx, keyHash); err == nil {
				return tid, kid, false, "", "", 0, nil
			}
			continue
		}
		if tid, err := shard.Store.ResolveTenantFromAPIKey(ctx, keyHash); err == nil {
			return tid, uuid.Nil, false, "", "", 0, nil
		}
	}
	return uuid.Nil, uuid.Nil, false, "", "", 0, fmt.Errorf("tenant not found for API key")
}

// AdminForceComplete marks a workflow as done, bypassing worker ownership.
func (s *ShardedStore) AdminForceComplete(ctx context.Context, workflowID string, generation int64, result string, operator string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("admin force-complete: no shard for workflow %s", workflowID)
	}
	return shard.Store.AdminForceComplete(ctx, workflowID, generation, result, operator)
}

// AdminForceFail marks a workflow as failed, bypassing worker ownership.
func (s *ShardedStore) AdminForceFail(ctx context.Context, workflowID string, generation int64, errorMsg, errorCode string, operator string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("admin force-fail: no shard for workflow %s", workflowID)
	}
	return shard.Store.AdminForceFail(ctx, workflowID, generation, errorMsg, errorCode, operator)
}

// AdminReReplay replays a workflow's event history for debugging.
func (s *ShardedStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("admin re-replay: no shard for workflow %s", workflowID)
	}
	return shard.Store.AdminReReplay(ctx, workflowID, generation, operator)
}

// ClaimDueSchedule claims on the shard that holds the schedule.
//
// This deliberately does NOT fan out to every shard.
//
// The comparison here used to be with UpdateScheduleNextRun, which fanned out
// and has since been deleted -- unfenced, superseded by this call, and reached
// by nothing that ships. The CAS is what decides who owns a firing instant, and a fan-out
// would report "claimed" if any shard's row matched -- turning a
// single-winner election into a poll. Schedules are replicated across shards,
// so the first shard whose row still holds expectedNextRun is the winner and
// the rest are already-advanced copies.
func (s *ShardedStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	claimed := false
	var lastErr error
	for _, shard := range shards {
		ok, err := shard.Store.ClaimDueSchedule(ctx, name, expectedNextRun, newNextRun, runID)
		if err != nil {
			lastErr = err
			continue
		}
		if ok {
			claimed = true
		}
	}
	if !claimed && lastErr != nil {
		return false, lastErr
	}
	return claimed, nil
}

// ---- DeferPhaseStore ----
//
// IMPROVEMENT-PLAN 3.75 step 2. ShardedStore has to implement this pair or a
// sharded deployment's terminate would mark a defer phase it could never
// finalize: TerminateWorkflow routes to the shard and marks the row, and with
// no FinalizeDeferPhase the worker's segment would have nowhere to apply the
// recorded outcome. The pair travels with TerminateWorkflow, not with the
// store type.

// FinalizeDeferPhase routes by workflow ID, like every other per-workflow
// write. The fence lives on the shard's own row, so nothing here needs to know
// about it.
func (s *ShardedStore) FinalizeDeferPhase(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord) error {
	shard := s.getShard(runID)
	if shard == nil {
		return fmt.Errorf("finalize_defer_phase: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	dps, ok := shard.Store.(DeferPhaseStore)
	if !ok {
		return fmt.Errorf("finalize_defer_phase: shard %q's store cannot finalize a defer phase, "+
			"so a terminate that marked one on it can never complete", shard.Config.Name)
	}
	return dps.FinalizeDeferPhase(ctx, runID, workerID, generation, newEvents)
}

// ExpireDeferPhases fans out, like ReapStaleInstances: a deadline is a property
// of a row rather than of a workflow this call knows the id of.
//
// A shard whose store cannot expire is skipped rather than fatal, because the
// same store could not have marked a phase either -- so it has nothing to
// expire, and failing the whole sweep over it would stop the shards that do.
func (s *ShardedStore) ExpireDeferPhases(ctx context.Context) (int, error) {
	total := 0
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()
	for _, shard := range shards {
		dps, ok := shard.Store.(DeferPhaseStore)
		if !ok {
			continue
		}
		n, err := dps.ExpireDeferPhases(ctx)
		if err != nil {
			return total, fmt.Errorf("shard %q: %w", shard.Config.Name, err)
		}
		total += n
	}
	return total, nil
}

// GetChildCompletedAtMs routes to the shard owning the child, matching
// GetChildResult.
func (s *ShardedStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	shard := s.getShard(runID)
	if shard == nil {
		return 0, false, fmt.Errorf("get_child_completed_at: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	return shard.Store.GetChildCompletedAtMs(ctx, runID)
}

// ---------------------------------------------------------------------------
// Write-ahead call intent
// ---------------------------------------------------------------------------
//
// ShardedStore implemented WorkflowStore and not callIntentStore, so
// Engine.intentStore() refused it and freshCallWithIntent returned WITHOUT
// DISPATCHING. Declaring any operation --write-ahead-intent-ops on a sharded
// worker failed that operation outright, and turning the write-ahead default
// on (cleat#1778) would have failed every durable call.
//
// The refusal was intentStore() working as designed -- it chooses a loud
// failure over a silent downgrade to at-least-once. What was missing is the
// capability, not the check.
//
// WHERE THE CHECK NOW LIVES, because it moved and that is deliberate.
// A ShardedStore satisfies callIntentStore unconditionally at the type level,
// since capability is a property of the shard a workflow lands on rather than
// of the store in front of them. So intentStore()'s type assertion now always
// succeeds and the real check happens per workflow, in intentShard below. That
// is not a weakening: freshCallWithIntent calls intentStore() on every call
// rather than at startup, so both the old check and the new one fire at the
// same moment, and both refuse before dispatch.

// intentShard returns the owning shard's store as a callIntentStore, or an
// error naming the shard that cannot honour the guarantee.
//
// It reuses intentStore()'s wording ("does not implement write-ahead call
// intent") because an operator reading a log has no reason to care which
// layer refused, and adds the shard name, which is the part they need in order
// to fix it.
func (s *ShardedStore) intentShard(op, workflowID string) (callIntentStore, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return nil, fmt.Errorf("%s: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG", op)
	}
	st, ok := shard.Store.(callIntentStore)
	if !ok {
		return nil, fmt.Errorf("%s: shard %q store %T does not implement write-ahead call intent",
			op, shard.Config.Name, shard.Store)
	}
	return st, nil
}

// WriteCallIntent routes by workflow ID.
//
// The pending row has to land on the shard that holds the workflow's history:
// the completion, the replay that reports the call ambiguous, and the operator
// query that finds it all route by the same ID, so an intent written anywhere
// else is an ambiguous call nobody can locate.
func (s *ShardedStore) WriteCallIntent(ctx context.Context, workflowID string, rec EventRecord, workerID string, generation int64) error {
	st, err := s.intentShard("write_call_intent", workflowID)
	if err != nil {
		return err
	}
	return st.WriteCallIntent(ctx, workflowID, rec, workerID, generation)
}

// CompleteCallIntent routes by workflow ID, to the shard WriteCallIntent used.
func (s *ShardedStore) CompleteCallIntent(ctx context.Context, workflowID string, rec EventRecord, payload []byte, checksum string, workerID string, generation int64) error {
	st, err := s.intentShard("complete_call_intent", workflowID)
	if err != nil {
		return err
	}
	return st.CompleteCallIntent(ctx, workflowID, rec, payload, checksum, workerID, generation)
}

// ResolveCallIntent routes by workflow ID.
//
// Separate from the two above because it satisfies callIntentResolver, a
// different interface: resolveAmbiguity asserts on that one and, failing it,
// logs and reports the call ambiguous rather than erroring. So a sharded store
// without this method degraded quietly -- a resolver could answer and the
// answer could not be recorded.
func (s *ShardedStore) ResolveCallIntent(ctx context.Context, workflowID string, rec EventRecord, payload []byte, workerID string, generation int64, later []EventRecord) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("resolve_call_intent: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	st, ok := shard.Store.(callIntentResolver)
	if !ok {
		return fmt.Errorf("resolve_call_intent: shard %q store %T cannot record a resolved call intent",
			shard.Config.Name, shard.Store)
	}
	return st.ResolveCallIntent(ctx, workflowID, rec, payload, workerID, generation, later)
}

// ServerNow routes by workflow ID to the shard whose session produced the
// CreatedAt being compared against -- see callIntentClock's doc comment
// (store_intent.go) for why it must be the SAME session, not just any
// shard's clock. Same shape as ResolveCallIntent above, and the same
// consequence on a shard whose store does not implement this: it degrades
// quietly to "cannot say" on execSession.replayUnderOriginalKey's retention
// check rather than erroring the whole call.
func (s *ShardedStore) ServerNow(ctx context.Context, workflowID string) (time.Time, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return time.Time{}, fmt.Errorf("server_now: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	st, ok := shard.Store.(callIntentClock)
	if !ok {
		return time.Time{}, fmt.Errorf("server_now: shard %q store %T cannot report its clock",
			shard.Config.Name, shard.Store)
	}
	return st.ServerNow(ctx, workflowID)
}

// ---------------------------------------------------------------------------
// Per-tenant and per-run limit overrides
// ---------------------------------------------------------------------------
//
// ShardedStore implemented neither TenantSettingsReader nor RunLimitsReader,
// which all three dialect stores do. Both are reached by a type assertion
// that returns silently on failure, and a store that does not implement a
// reader is read as having no overrides.
//
// "Cannot be asked at all" is not "asked and got nothing", and the two were
// conflated. A failed READ is retried and then fails the execution
// (ErrLimitsUnavailable, cleat#3565; it used to resolve to the tier above, which
// is wider than the limit for a tenant that set a tighter one). The
// missing-capability case logged nothing, because to the `ok` check a
// ShardedStore looked identical to a store that implements the interface and
// returned the zero value. The first is recoverable and worth watching for; the
// second is a permanent property of the deployment shape and was invisible.
//
// Neither warning needs its own dedup state. ensureLimits (tenant_settings.go)
// reads each tier once per Engine and keeps a successful read, and
// shardedStoreFactory.OpenStore builds a fresh ShardedStore per request -- so
// each warning fires at most once per request. GetTenantSettings additionally
// dedups ACROSS shards within one call, so a store with several incapable
// shards logs once rather than once per shard.

// GetTenantSettings has no workflow ID to route by -- the interface reads
// "the settings row for this store's tenant" and every shard was opened for
// the SAME tenant (shardedStoreFactory.OpenStore takes one tenantID and opens
// each shard with it), so any shard that has a row is a candidate answer.
//
// TestShardedStoreDeliberatelyDoesNotReadTenantSettings (tenant_settings_wiring_test.go)
// named the decision this method makes and left it open, listing three
// semantics: read one shard, read all and require agreement, or read all and
// merge. This is closest to the second, with the disagreement handled rather
// than refused:
//
//   - Read every shard rather than pinning to one. tenant_settings has no
//     writer that fans out -- cleatctl set-tenant-setting takes one *sql.DB,
//     so an operator sets it per shard by hand -- and pinning to shard 0 would
//     silently miss an override written only to shard 1. Same replicated-data
//     shape LoadWASM already assumes for WASM definitions.
//   - "Require agreement" does NOT mean fail the read. A read failure here
//     already has a documented safe direction -- resolve to the tier above --
//     and turning a disagreement into an error would abandon that for the one
//     case where degrading gracefully matters most: an operator has already
//     made a mistake, and failing every workflow on the tenant over it would
//     be a worse outcome than any single shard's answer. So it uses the first
//     shard found (deterministic: shard order is fixed at construction) and
//     LOGS the disagreement, converting the invisible failure mode the design
//     note warned about into a visible one -- the same move every other
//     warning added in this change makes.
//   - Merging field-by-field was rejected: it would synthesize a
//     TenantSettings that never existed as a coherent row on any shard.
func (s *ShardedStore) GetTenantSettings(ctx context.Context) (TenantSettings, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	warnedIncapable := false
	var lastErr error
	found := false
	var result TenantSettings
	var foundOn string
	for _, shard := range shards {
		reader, ok := shard.Store.(TenantSettingsReader)
		if !ok {
			if !warnedIncapable {
				s.warnShardedTenantSettingsUnsupported(ctx, shard)
				warnedIncapable = true
			}
			continue
		}
		settings, err := reader.GetTenantSettings(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if settings == (TenantSettings{}) {
			continue
		}
		if !found {
			found, result, foundOn = true, settings, shard.Config.Name
			continue
		}
		if settings != result {
			// Disagreement, not absence -- the case the design note above
			// calls out as needing a policy rather than an accident. Keep the
			// first shard found, deterministically (shard order is fixed at
			// construction), and say so: a silently-preferred shard is the
			// same failure mode this whole delegation exists to remove,
			// wearing a different shape.
			slog.Default().WarnContext(ctx,
				"sharded store: shards disagree on tenant settings; using the first shard found "+
					"and ignoring the rest -- an operator wrote tenant_settings inconsistently "+
					"across shards, since nothing here fans a LIMITS write out to all of them "+
					"(a tenant POLICY write does; see WriteTenantPolicy)",
				"tenant_settings_shard", foundOn, "ignored_shard", shard.Config.Name)
		}
	}
	if found {
		return result, nil
	}
	return TenantSettings{}, lastErr
}

// GetTenantPolicy reads the tenant's policy from the shards. It mirrors
// GetTenantSettings: every shard is read, the first non-zero result in shard
// order wins, and a disagreement is logged rather than refused. Merging field
// by field is rejected for the same reason -- it would synthesize a policy that
// existed as a coherent row on no shard.
//
// The difference from the limits is that WriteTenantPolicy DOES fan out, so a
// disagreement here means a partial write failed (TenantPolicyShardWriteError)
// or somebody edited one shard by hand -- either way worth an operator's
// attention, which is what the warning is for.
func (s *ShardedStore) GetTenantPolicy(ctx context.Context) (TenantPolicy, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	warnedIncapable := false
	var lastErr error
	found := false
	var result TenantPolicy
	var foundOn string
	for _, shard := range shards {
		reader, ok := shard.Store.(TenantPolicyReader)
		if !ok {
			if !warnedIncapable {
				slog.Default().WarnContext(ctx,
					"sharded store: shard cannot be asked for the tenant policy; every workflow on it "+
						"silently gets no per-tenant read-logging level or retention window",
					"shard", shard.Config.Name, "store_type", fmt.Sprintf("%T", shard.Store))
				warnedIncapable = true
			}
			continue
		}
		policy, err := reader.GetTenantPolicy(ctx)
		if err != nil {
			lastErr = err
			continue
		}
		if policy == (TenantPolicy{}) {
			continue
		}
		if !found {
			found, result, foundOn = true, policy, shard.Config.Name
			continue
		}
		if policy != result {
			slog.Default().WarnContext(ctx,
				"sharded store: shards disagree on the tenant policy; using the first shard found "+
					"and ignoring the rest -- a policy write fans out to every shard, so this means a "+
					"partial write failed or a shard was edited by hand",
				"tenant_policy_shard", foundOn, "ignored_shard", shard.Config.Name)
		}
	}
	if found {
		return result, nil
	}
	return TenantPolicy{}, lastErr
}

// ReadTenantPolicyForUpdate reads the policy from the shard the reader would
// choose, and fills Shards with EVERY shard's own revision. WriteTenantPolicy
// needs one revision per shard, and a shard that cannot answer is an error
// naming it rather than a missing entry: a missing entry would let the write
// silently skip that shard.
func (s *ShardedStore) ReadTenantPolicyForUpdate(ctx context.Context) (TenantPolicy, TenantPolicyRevision, error) {
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	revisions := make(map[string]TenantSettingsRevision, len(shards))
	var result TenantPolicy
	found := false
	for _, shard := range shards {
		writer, ok := shard.Store.(TenantPolicyWriter)
		if !ok {
			return TenantPolicy{}, TenantPolicyRevision{}, fmt.Errorf(
				"read tenant policy for update: shard %q store %T does not support it", shard.Config.Name, shard.Store)
		}
		policy, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
		if err != nil {
			return TenantPolicy{}, TenantPolicyRevision{}, fmt.Errorf(
				"read tenant policy for update: shard %q: %w", shard.Config.Name, err)
		}
		// The per-shard call speaks TenantPolicyRevision; the map reuses the
		// limits' revision type so a caller can hold both tiers' preconditions
		// without a second struct. The two carry the same row's updated_at and
		// existence, so the conversion is exact.
		revisions[shard.Config.Name] = TenantSettingsRevision{UpdatedAt: rev.UpdatedAt, Existed: rev.Existed}
		if !found && policy != (TenantPolicy{}) {
			found, result = true, policy
		}
	}
	return result, TenantPolicyRevision{Shards: revisions}, nil
}

// WriteTenantPolicy fans a policy write out to every shard, in shard order,
// stopping at the first failure.
//
// There is no cross-shard transaction, so a partial failure leaves the shards
// before the failure holding the new value and the rest holding the old one.
// TenantPolicyShardWriteError names both sides. Re-running needs a FRESH
// revision first: the written shards' updated_at moved, so the revision this
// call was given conflicts on every one of them. Read again with
// ShardedStore.ReadTenantPolicyForUpdate, then write with what it returns.
//
// A revision whose Shards is nil is refused: a single-dialect revision cannot
// guard a fan-out, and accepting it would silently write every shard without a
// precondition.
func (s *ShardedStore) WriteTenantPolicy(ctx context.Context, p TenantPolicy, rev TenantPolicyRevision) error {
	if rev.Shards == nil {
		return fmt.Errorf("write tenant policy: a single-dialect revision cannot guard a fan-out; " +
			"read it with ShardedStore.ReadTenantPolicyForUpdate")
	}
	s.mu.RLock()
	shards := s.shards
	s.mu.RUnlock()

	written := make([]string, 0, len(shards))
	for _, shard := range shards {
		writer, ok := shard.Store.(TenantPolicyWriter)
		if !ok {
			return &TenantPolicyShardWriteError{
				Written: written,
				Failed:  shard.Config.Name,
				Err:     fmt.Errorf("shard %q store %T does not support tenant policy writes", shard.Config.Name, shard.Store),
			}
		}
		shardRev, ok := rev.Shards[shard.Config.Name]
		if !ok {
			return &TenantPolicyShardWriteError{
				Written: written,
				Failed:  shard.Config.Name,
				Err: fmt.Errorf("no revision for this shard; re-read with " +
					"ShardedStore.ReadTenantPolicyForUpdate and write again"),
			}
		}
		if err := writer.WriteTenantPolicy(ctx, p,
			TenantPolicyRevision{UpdatedAt: shardRev.UpdatedAt, Existed: shardRev.Existed}); err != nil {
			return &TenantPolicyShardWriteError{Written: written, Failed: shard.Config.Name, Err: err}
		}
		written = append(written, shard.Config.Name)
	}
	return nil
}

// GetRunLimits routes by workflow ID, like every other per-workflow method:
// a run lives on exactly one shard, so there is exactly one row to read.
func (s *ShardedStore) GetRunLimits(ctx context.Context, workflowID string) (TenantSettings, error) {
	shard := s.getShard(workflowID)
	if shard == nil {
		return TenantSettings{}, fmt.Errorf("get_run_limits: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	reader, ok := shard.Store.(RunLimitsReader)
	if !ok {
		s.warnShardedRunLimitsUnsupported(ctx, shard)
		return TenantSettings{}, nil
	}
	return reader.GetRunLimits(ctx, workflowID)
}

// warnShardedTenantSettingsUnsupported and warnShardedRunLimitsUnsupported
// name the shard so an operator can tell a permanent capability gap from a
// transient read failure -- the latter already logs, with a fallback named,
// from tenantSettings/runLimits in engine.go and tenant_settings.go.
// ShardedStore has no *Engine to log through and no logger field of its own
// (unlike PostgresStore's WithLogger/log()), so this goes through
// slog.Default() directly, same as PostgresStore.log() falls back to when no
// logger was configured.
func (s *ShardedStore) warnShardedTenantSettingsUnsupported(ctx context.Context, shard *Shard) {
	slog.Default().WarnContext(ctx,
		"sharded store: shard cannot be asked for tenant settings; every workflow on it "+
			"silently gets the worker's flag values instead of the tenant's override",
		"shard", shard.Config.Name, "store_type", fmt.Sprintf("%T", shard.Store))
}

func (s *ShardedStore) warnShardedRunLimitsUnsupported(ctx context.Context, shard *Shard) {
	slog.Default().WarnContext(ctx,
		"sharded store: shard cannot be asked for run limits; every workflow on it "+
			"silently gets the tenant's settings instead of its own override",
		"shard", shard.Config.Name, "store_type", fmt.Sprintf("%T", shard.Store))
}

// MarkRunHeld and ClearRunHeld go to the shard that owns the run, as PublishQueryState does. A shard whose store cannot mark returns an error, which refuses the hold: the run is
// suspended and replayed as if residency were off, so a shard without the marker loses holding for its runs altogether, not only the fast path.
func (s *ShardedStore) MarkRunHeld(ctx context.Context, runID, workerID string, generation int64) error {
	return s.heldMarkerFor(runID, "mark run held", func(m HeldRunMarker) error { return m.MarkRunHeld(ctx, runID, workerID, generation) })
}

func (s *ShardedStore) ClearRunHeld(ctx context.Context, runID, workerID string, generation int64) error {
	return s.heldMarkerFor(runID, "clear run held", func(m HeldRunMarker) error { return m.ClearRunHeld(ctx, runID, workerID, generation) })
}

func (s *ShardedStore) heldMarkerFor(runID, what string, do func(HeldRunMarker) error) error {
	shard := s.getShard(runID)
	if shard == nil {
		return fmt.Errorf("%s: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG", what)
	}
	m, ok := shard.Store.(HeldRunMarker)
	if !ok {
		return fmt.Errorf("%s: the shard's store cannot mark a run held", what)
	}
	return do(m)
}
