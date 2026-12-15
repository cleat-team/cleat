package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	_ "github.com/microsoft/go-mssqldb"
)

// tenantSessionConnector wraps a driver.Connector so that every connection it
// hands out has this tenant's sp_set_session_context applied -- on open, and
// again every time database/sql recycles the connection.
//
// The recycle half is the load-bearing part, and it was missing (see
// IMPROVEMENT-PLAN.md 2.71). Setting the context in Connect alone establishes
// it once per *connection*, not once per *use*. When database/sql returns a
// connection to the pool and later hands it out again it calls ResetSession;
// go-mssqldb answers that with sp_reset_connection, which clears
// SESSION_CONTEXT. Under the shipped schema's security policies a statement
// with no session context matches no rows, so tenant-scoped reads returned
// nothing.
//
// In practice that was every read, not merely the ones after a busy period:
// getOrCreateTenantPool pings the pool when it builds it, so the first
// connection is already back in the pool and already due a reset before any
// query runs.
type tenantSessionConnector struct {
	driver.Connector
	tenantID string
}

func (c *tenantSessionConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if c.tenantID == "" {
		return conn, nil
	}
	// The empty string above bypasses the guard on purpose: it means "no tenant
	// session context", and both constructors in this file refuse "" before
	// they get here. It is not a hole to close by refusing "".
	//
	// The session-context statement below is concatenated; the canonical form
	// is what makes that safe, and uuid.Parse alone would not (cleat#4823).
	// tenantSessionConn.ResetSession relies on the value validated here, which
	// is why the stored copy is built from u.String() too.
	u, canonErr := canonicalTenantID(c.tenantID)
	if canonErr != nil {
		conn.Close()
		return nil, fmt.Errorf("mssql: %w", canonErr)
	}
	canonical := u.String()
	if err := applyTenantSessionContext(ctx, conn, canonical); err != nil {
		conn.Close()
		return nil, err
	}
	return &tenantSessionConn{Conn: conn, tenantID: canonical}, nil
}

// applyTenantSessionContext runs sp_set_session_context on a raw driver
// connection.
//
// Prepare+Exec rather than ExecContext because go-mssqldb v1.10+ does not
// implement driver.ExecerContext on its connection type. Explicit command text
// (no parameter markers) is safe because every caller passes the canonical
// form (canonicalTenantID, in Connect), so the literal is 36 characters of
// lower-case hex and hyphens and cannot close the N'...'. Parsing as a UUID
// would not establish that: uuid.Parse admits two arbitrary wrapping characters
// (cleat#4823).
func applyTenantSessionContext(ctx context.Context, conn driver.Conn, tenantID string) error {
	query := "EXEC sp_set_session_context @key=N'tenant_id', @value=N'" + tenantID + "'"

	var stmt driver.Stmt
	var err error
	if prepCtx, ok := conn.(driver.ConnPrepareContext); ok {
		stmt, err = prepCtx.PrepareContext(ctx, query)
	} else {
		stmt, err = conn.Prepare(query)
	}
	if err != nil {
		return fmt.Errorf("mssql: prepare session context for tenant %s: %w", tenantID, err)
	}
	defer stmt.Close()

	// driver.Stmt.Exec is deprecated in favour of StmtExecContext.ExecContext.
	// Suppressed rather than changed, and flagged rather than left silent:
	// go-mssqldb does implement StmtExecContext, so switching would work and
	// would additionally propagate ctx -- today a cancelled context does not
	// abort setting the session context. That is a behaviour change in the
	// tenant-scoping path (2.71 territory, WS-1's file), and it does not belong
	// in a lint sweep. Worth doing deliberately, mirroring the
	// ConnPrepareContext branch a few lines above.
	if _, err := stmt.Exec(nil); err != nil { //nolint:staticcheck // SA1019: see above
		return fmt.Errorf("mssql: set session context for tenant %s: %w", tenantID, err)
	}
	return nil
}

// tenantSessionConn re-applies the tenant session context whenever
// database/sql resets the connection for reuse.
//
// It has to forward the optional interfaces go-mssqldb's *Conn implements,
// because database/sql feature-detects them per connection and silently takes
// slower or different paths when they are missing. As of v1.10.0 those are
// Prepare, Close, Begin, PrepareContext, BeginTx, Ping, IsValid and
// CheckNamedValue. QueryerContext and ExecerContext are deliberately absent
// from this list: the driver does not implement them either, and claiming them
// here would break the fallback database/sql relies on.
type tenantSessionConn struct {
	driver.Conn
	tenantID string
}

// ResetSession lets the driver do its own reset first -- that is the
// sp_reset_connection that clears SESSION_CONTEXT -- and then puts the tenant
// back. Returning an error here makes database/sql discard the connection and
// open a fresh one, which is the right outcome: a connection whose tenant
// could not be established must never serve a query.
func (c *tenantSessionConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		if err := resetter.ResetSession(ctx); err != nil {
			return err
		}
	}
	if c.tenantID == "" {
		return nil
	}
	return applyTenantSessionContext(ctx, c.Conn, c.tenantID)
}

func (c *tenantSessionConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *tenantSessionConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *tenantSessionConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *tenantSessionConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	// Deprecated by design: this is the documented fallback for a driver that
	// does not implement ConnBeginTx, which is exactly what the branch above
	// tests for. There is nothing newer to call here -- reaching this line
	// means the newer interface is absent.
	return c.Conn.Begin() //nolint:staticcheck // SA1019: intentional fallback
}

func (c *tenantSessionConn) CheckNamedValue(nv *driver.NamedValue) error {
	if ck, ok := c.Conn.(driver.NamedValueChecker); ok {
		return ck.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

// ---------------------------------------------------------------------------
// MSSQLStore implements WorkflowStore using Microsoft SQL Server.
// ---------------------------------------------------------------------------

// MSSQLStore implements WorkflowStore using a Microsoft SQL Server database.
// Tenant isolation is enforced via SQL Server Row-Level Security (RLS).
// The connection pool's connector calls sp_set_session_context on every
// new connection, with per-transaction calls serving as defense-in-depth.
type MSSQLStore struct {
	db                *sql.DB
	taskQueues        []string
	tenantID          string
	dialect           Dialect
	idempotencyKeyTTL time.Duration
	notifyChannel     string // MSSQL has no LISTEN/NOTIFY; empty = disabled (forward compat)

	// Encryption at rest for sensitive event payloads.
	// NOTE: MSSQL does not yet support encryption at rest; these fields are
	// present for forward compatibility so that StreamEventHistory can
	// contain the same decryption guard as the Postgres variant.
	encryption               *PayloadEncryption
	encryptSensitivePayloads bool

	logger *slog.Logger
}

// NewMSSQLStore creates an MSSQLStore scoped to the given task queues.
// The taskQueues slice specifies which task queues this worker pool should poll
// (e.g., "default", "gpu", "high-memory"). Defaults to ["default"].
// The tenantID defaults to the default tenant UUID from the tenant foundation migration.
func NewMSSQLStore(db *sql.DB, taskQueues ...string) *MSSQLStore {
	tqs := taskQueues
	if len(tqs) == 0 {
		tqs = []string{"default"}
	}
	return &MSSQLStore{
		db:                db,
		taskQueues:        tqs,
		tenantID:          "00000000-0000-0000-0000-000000000000",
		dialect:           DialectMSSQL,
		idempotencyKeyTTL: 720 * time.Hour,
	}
}

// WithIdempotencyKeyTTL returns a copy of the store with the given idempotency key TTL.
func (s *MSSQLStore) WithIdempotencyKeyTTL(ttl time.Duration) *MSSQLStore {
	cp := *s
	cp.idempotencyKeyTTL = ttl
	return &cp
}

// WithEncryption returns a copy of the store carrying the given payload
// encryption, with encryption at rest off.
//
// It refuses to enable encryption: SQL Server cannot seal payloads, and a
// store that believes it can is only HALF sealed. StartChildWorkflowAtomic
// routes its event through encodeEventForStorage with this flag (cleat#3906),
// so it would seal a child's start event while AppendEventHistoryBatch keeps
// every ordinary event beside it plaintext -- and SQL Server's
// populateFromPayload reads this column with no decryption at all, so the
// sealed row comes back as silent field loss rather than an error. See
// engine/event_storage_encoding.go for why MySQL and SQL Server are
// deliberately not routed through that encoder.
//
// The method is present, and keeps its disabled form, for forward
// compatibility: StreamEventHistory carries the same decryption guard as the
// PostgreSQL variant.
func (s *MSSQLStore) WithEncryption(enc *PayloadEncryption, enabled bool) *MSSQLStore {
	if enabled {
		panic("engine: payload encryption at rest cannot be enabled on SQL Server; " +
			"only PostgreSQL can seal payloads (cleat#3906)")
	}
	cp := *s
	cp.encryption = enc
	cp.encryptSensitivePayloads = false
	return &cp
}

// WithLogger returns a copy of the store with the given structured logger.
func (s *MSSQLStore) WithLogger(l *slog.Logger) *MSSQLStore {
	cp := *s
	cp.logger = l
	return &cp
}

// log returns the configured logger or the default logger.
func (s *MSSQLStore) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// WithTenant returns a copy of the store scoped to the given tenant ID.
// This is used in the dispatch loop to set the correct tenant context
// before executing a workflow. The returned store's methods will set
// the RLS session variable via sp_set_session_context.
//
// Only re-asserted for a method that opens its own transaction via
// beginTxWithContext (ClaimWorkflows, StartNewRun, DeliverSignal, and as of
// cleat#2187 ListVersions and GetWorkflowByID). A method that runs a plain
// query against s.db instead answers under whatever SESSION_CONTEXT that
// connection's pool happened to have baked in at connect time, ignoring
// this copy's tenantID entirely -- roughly 45 other methods still have this
// shape and it is tracked as latent in cleat#2210, not fixed here.
func (s *MSSQLStore) WithTenant(tenantID string) *MSSQLStore {
	cp := *s
	cp.tenantID = tenantID
	return &cp
}

// setSessionContext sets the tenant_id session context for RLS policies.
// SQL Server equivalent of PostgreSQL's SET session_config.tenant_id.
func (s *MSSQLStore) setSessionContext(tx *sql.Tx) error {
	if s.tenantID == "" {
		return fmt.Errorf("setSessionContext: tenant ID must be set before setting session context for an RLS-scoped transaction")
	}
	_, err := tx.Exec(`
		EXEC sp_set_session_context @key=N'tenant_id', @value=@p1
	`, s.tenantID)
	return err
}

// beginTxWithContext begins a transaction and sets the RLS tenant context,
// ensuring all subsequent queries in the transaction are scoped to the
// current tenant. The caller must commit or rollback the returned tx.
func (s *MSSQLStore) beginTxWithContext(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("beginTxWithContext: begin tx: %w", err)
	}
	if err := s.setSessionContext(tx); err != nil {
		tx.Rollback()
		return nil, &DeployStageError{Stage: DeployStageTenantContext, Err: fmt.Errorf("set session context: %w", err)}
	}
	return tx, nil
}

// buildTaskQueueParam builds a comma-separated task queue string for STRING_SPLIT.
func (s *MSSQLStore) buildTaskQueueParam() string {
	if len(s.taskQueues) == 0 {
		return "default"
	}
	// If already a single string, return as-is (avoids double splitting).
	// The caller is expected to use STRING_SPLIT(@param, ',').
	return strings.Join(s.taskQueues, ",")
}

// ---------------------------------------------------------------------------
// Factory (C.2)
// ---------------------------------------------------------------------------

// MSSQLStoreFactory implements StoreFactory for Microsoft SQL Server.
// It manages per-tenant connection pools with sp_set_session_context
// baked into the connector, enforcing RLS at the connection level.
type MSSQLStoreFactory struct {
	mu      sync.RWMutex
	connStr string // connection string for SQL Server

	// tenantDBs holds one pool per tenant, each with the tenant's RLS context
	// baked into its connector. Leased rather than bare, so EvictIdle can
	// reclaim a pool no store is holding -- see leasedPool.
	tenantDBs          map[string]*leasedPool
	idempotencyKeyTTL  time.Duration
	tenantPoolMaxConns int

	// clock is time.Now unless a test replaces it. See
	// MySQLStoreFactory.clock.
	clock func() time.Time

	logger *slog.Logger
}

// NewMSSQLStoreFactory creates an MSSQLStoreFactory.
// connStr is the SQL Server connection string used to open per-tenant pools.
func NewMSSQLStoreFactory(connStr string, idempotencyKeyTTL ...time.Duration) *MSSQLStoreFactory {
	ttl := 720 * time.Hour
	if len(idempotencyKeyTTL) > 0 {
		ttl = idempotencyKeyTTL[0]
	}
	return &MSSQLStoreFactory{
		connStr:            connStr,
		tenantDBs:          make(map[string]*leasedPool),
		idempotencyKeyTTL:  ttl,
		tenantPoolMaxConns: 25,
	}
}

// now reports the current time through the injectable clock.
func (f *MSSQLStoreFactory) now() time.Time {
	if f.clock == nil {
		return time.Now()
	}
	return f.clock()
}

// WithLogger sets the structured logger on the factory. Stores created by
// OpenStore will inherit it.
func (f *MSSQLStoreFactory) WithLogger(l *slog.Logger) *MSSQLStoreFactory {
	f.logger = l
	return f
}

// WithTenantPoolMaxConns sets the max open connections per tenant pool.
func (f *MSSQLStoreFactory) WithTenantPoolMaxConns(n int) *MSSQLStoreFactory {
	if n > 0 {
		f.tenantPoolMaxConns = n
	}
	return f
}

// OpenStore creates an MSSQLStore scoped to the given tenant.
// Each tenant gets a dedicated connection pool with RLS session context
// baked into every connection.
//
// NOTE: Encryption at rest (--encrypt-sensitive-payloads) is not yet supported
// on MSSQL backends. See PostgresStore.WithEncryption for the reference implementation.
func (f *MSSQLStoreFactory) OpenStore(ctx context.Context, tenantID string, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	p, err := f.getOrCreateTenantPool(ctx, tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("open store for tenant %s: %w", tenantID, err)
	}
	// THE RETURNED CLOSER IS A LEASE, not a pool shutdown. See
	// MySQLStoreFactory.OpenStore.
	lease := p.acquire(f.now)
	store := NewMSSQLStore(p.db, taskQueues...)
	store.tenantID = tenantID
	store = store.WithIdempotencyKeyTTL(f.idempotencyKeyTTL)
	store = store.WithLogger(f.logger)
	return store, lease, nil
}

// OpenIsolatedStore is OpenStore's shape, on a connector-wrapped pool of its
// own rather than the tenant's shared leased pool -- for a caller
// (cleat#2009's heartbeat pool) that wants a pool EvictIdle cannot reclaim
// out from under it and that does not compete with execution traffic for
// f.tenantDBs' connections.
//
// MSSQLStore itself sets SESSION_CONTEXT per transaction (see
// beginTxWithContext), not through the connector, so unlike MySQL a bare
// pool on this DSN is not silently wrong here -- but going through
// tenantSessionConnector anyway keeps this store's connections consistent
// with every other MSSQL pool in the process, rather than relying on every
// call site remembering to use the context-setting transaction helper.
//
// The returned closer owns this pool outright and closes it -- unlike
// OpenStore's lease, there is nothing shared here for EvictIdle to reclaim.
func (f *MSSQLStoreFactory) OpenIsolatedStore(ctx context.Context, tenantID string, maxConns int, taskQueues ...string) (WorkflowStore, io.Closer, error) {
	u, err := canonicalTenantID(tenantID)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: %w", tenantID, err)
	}
	tenantID = u.String()

	baseDB, err := sql.Open("sqlserver", f.connStr)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: open base mssql connection: %w", tenantID, err)
	}
	d := baseDB.Driver()
	baseDB.Close()

	dc, ok := d.(driver.DriverContext)
	if !ok {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: mssql driver does not implement DriverContext", tenantID)
	}
	connector, err := dc.OpenConnector(f.connStr)
	if err != nil {
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: open mssql connector: %w", tenantID, err)
	}
	wrapped := &tenantSessionConnector{Connector: connector, tenantID: tenantID}

	isolatedDB := sql.OpenDB(wrapped)
	isolatedDB.SetMaxOpenConns(maxConns)
	isolatedDB.SetMaxIdleConns(maxConns)
	isolatedDB.SetConnMaxLifetime(5 * time.Minute)
	if err := isolatedDB.PingContext(ctx); err != nil {
		isolatedDB.Close()
		return nil, nil, fmt.Errorf("open isolated store for tenant %s: ping: %w", tenantID, err)
	}

	store := NewMSSQLStore(isolatedDB, taskQueues...)
	store.tenantID = tenantID
	store = store.WithIdempotencyKeyTTL(f.idempotencyKeyTTL)
	store = store.WithLogger(f.logger)
	return store, isolatedDB, nil
}

// getOrCreateTenantPool returns a *sql.DB pool for the given tenant.
// The pool uses a wrapped connector that sets sp_set_session_context
// on every new connection, so RLS is enforced automatically.
func (f *MSSQLStoreFactory) getOrCreateTenantPool(ctx context.Context, tenantID string) (*leasedPool, error) {
	// Validate early to fail fast with a clear error, rather than failing
	// during the first connection attempt inside the connector.
	u, err := canonicalTenantID(tenantID)
	if err != nil {
		return nil, err
	}
	tenantID = u.String()

	f.mu.RLock()
	p, ok := f.tenantDBs[tenantID]
	f.mu.RUnlock()
	if ok {
		return p, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if p, ok := f.tenantDBs[tenantID]; ok {
		return p, nil
	}

	// Get the mssql driver as a Connector through the registered driver.
	baseDB, err := sql.Open("sqlserver", f.connStr)
	if err != nil {
		return nil, fmt.Errorf("open base mssql connection: %w", err)
	}
	d := baseDB.Driver()
	baseDB.Close()

	dc, ok := d.(driver.DriverContext)
	if !ok {
		return nil, fmt.Errorf("mssql driver does not implement DriverContext")
	}

	connector, err := dc.OpenConnector(f.connStr)
	if err != nil {
		return nil, fmt.Errorf("open mssql connector: %w", err)
	}

	wrapped := &tenantSessionConnector{
		Connector: connector,
		tenantID:  tenantID,
	}

	tenantDB := sql.OpenDB(wrapped)
	tenantDB.SetMaxOpenConns(f.tenantPoolMaxConns)
	tenantDB.SetMaxIdleConns(max(2, f.tenantPoolMaxConns/5))
	tenantDB.SetConnMaxLifetime(5 * time.Minute)

	if err := tenantDB.PingContext(ctx); err != nil {
		tenantDB.Close()
		return nil, fmt.Errorf("ping tenant pool for %s: %w", tenantID, err)
	}

	p = newLeasedPool(tenantDB, f.now())
	f.tenantDBs[tenantID] = p
	return p, nil
}

// Close closes all tenant connection pools.
func (f *MSSQLStoreFactory) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, p := range f.tenantDBs {
		p.db.Close()
		delete(f.tenantDBs, id)
	}
	return nil
}

// EvictIdle closes every tenant pool that no store holds and that nothing has
// opened or released within maxIdle, and reports how many were closed.
// See engine.TenantPoolReaper.
func (f *MSSQLStoreFactory) EvictIdle(maxIdle time.Duration) int {
	return evictIdleLeasedPools(&f.mu, f.tenantDBs, maxIdle, f.now)
}

// TenantPoolCount reports how many tenant pools are open right now.
func (f *MSSQLStoreFactory) TenantPoolCount() int {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return len(f.tenantDBs)
}

// DriverName returns "mssql".
func (f *MSSQLStoreFactory) DriverName() string { return "mssql" }

// Dialect returns DialectMSSQL.
func (f *MSSQLStoreFactory) Dialect() Dialect { return DialectMSSQL }

// TenantPoolMaxConns reports this factory's per-tenant pool ceiling. See
// engine.PerTenantPooler: SQL Server's RLS reads SESSION_CONTEXT, set per
// connection, so a shared pool cannot scope a tenant here.
func (f *MSSQLStoreFactory) TenantPoolMaxConns() int { return f.tenantPoolMaxConns }
