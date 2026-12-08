package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ServiceGrantStore answers "may this tenant call this service?", with a short
// cache of ALLOWED answers only.
//
// cleat#4515 S4. The asymmetry is the design's option (d) and it is the whole
// point of the type: a cached "not granted" would turn a transient read into a
// permanent refusal AND would delay a new grant by a TTL. So a refusal is
// always re-read before the call is refused, a grant takes effect on the NEXT
// call on every worker, and a revoke is honoured within one TTL -- the window
// docs/operations/egress-policy.md documents.
//
// A MISS IS NOT A GRANT and neither is an ERROR: every failure path returns an
// error, never false,nil, so a database outage cannot be mistaken for a
// decision (the caller wraps it TRANSIENT and the retry after it succeeds).
//
// The table is admin.tenant_service_grants, written by `cleatctl service-grant`
// in another process; Invalidate here can only help the process that calls it,
// exactly as TenantEgressStore.Invalidate says of itself.
type ServiceGrantStore struct {
	DB      *sql.DB
	Dialect Dialect

	// TTL bounds how long an ALLOWED answer may be served without a read.
	//
	// Short on purpose: this is the window in which a REVOKED service is still
	// callable. Lengthening it trades a security property for a query rate,
	// which is the wrong direction for the one table whose job is to say what
	// a tenant may call.
	TTL time.Duration

	now func() time.Time // tests

	mu    sync.Mutex
	cache map[string]cachedGrant
}

type cachedGrant struct {
	at time.Time
}

const defaultServiceGrantCacheTTL = 30 * time.Second

func (s *ServiceGrantStore) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return defaultServiceGrantCacheTTL
}

func (s *ServiceGrantStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// The two statements, spelled out COMPLETE rather than built by concatenating a
// table name in -- the same shape and the same reason as
// tenant_egress_store.go: "concatenation here trips gosec's G202, and the
// honest fix is not a suppression: there are exactly two table names". MySQL
// has no schemas, so its table is unprefixed.
const (
	grantSelectAdmin = `SELECT 1 FROM admin.tenant_service_grants WHERE tenant_id = `
	grantSelectPlain = `SELECT 1 FROM tenant_service_grants WHERE tenant_id = `
)

// selectGrant is the statement for this dialect, with its placeholders.
func (s *ServiceGrantStore) selectGrant() string {
	if s.Dialect == DialectMySQL {
		return grantSelectPlain + s.Dialect.placeholder(1) + " AND service = " + s.Dialect.placeholder(2)
	}
	return grantSelectAdmin + s.Dialect.placeholder(1) + " AND service = " + s.Dialect.placeholder(2)
}

// cacheKey joins the two dimensions with a byte no service name and no tenant
// id can contain, so Invalidate's prefix scan cannot match a neighbouring
// tenant.
func grantCacheKey(tenantID, service string) string {
	return tenantID + "\x00" + service
}

// Granted reports whether the tenant has been granted the service.
//
// A fresh "not granted" is a DECISION and is returned as (false, nil); it is
// deliberately NOT cached, so the next call reads again. Every other failure is
// an error, which the caller reports TRANSIENT.
func (s *ServiceGrantStore) Granted(ctx context.Context, tenantID, service string) (bool, error) {
	if s == nil || s.DB == nil {
		// A typed-nil *ServiceGrantStore in an interface is not == nil at the
		// caller, so the caller's own nil check cannot see one and this must.
		return false, fmt.Errorf("service grants: no database")
	}
	if tenantID == "" {
		// Not "not granted": no tenant means there is nobody whose grant this
		// would be, and the caller refuses before it gets here.
		return false, fmt.Errorf("service grants: no tenant in context")
	}
	if service == "" {
		return false, fmt.Errorf("service grants: no service name")
	}

	key := grantCacheKey(tenantID, service)
	s.mu.Lock()
	if c, ok := s.cache[key]; ok && s.clock().Sub(c.at) < s.ttl() {
		s.mu.Unlock()
		return true, nil
	}
	s.mu.Unlock()

	var one int
	err := s.DB.QueryRowContext(ctx, s.selectGrant(), tenantID, service).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// A fresh refusal. Drop any stale allowed answer so the map cannot
		// outlive the grant it recorded; the next call reads again either way.
		s.mu.Lock()
		delete(s.cache, key)
		s.mu.Unlock()
		return false, nil
	case err != nil:
		return false, fmt.Errorf("service grants for tenant %s service %s: %w", tenantID, service, err)
	}

	s.mu.Lock()
	if s.cache == nil {
		s.cache = map[string]cachedGrant{}
	}
	s.cache[key] = cachedGrant{at: s.clock()}
	s.mu.Unlock()
	return true, nil
}

// Invalidate drops every cached grant for a tenant, so a change takes effect at
// once in the process that made it. Other workers still wait out their TTL --
// this is a cache, not a coordination mechanism, and pretending otherwise would
// be the more dangerous claim.
func (s *ServiceGrantStore) Invalidate(tenantID string) {
	if s == nil {
		return
	}
	prefix := tenantID + "\x00"
	s.mu.Lock()
	for k := range s.cache {
		if strings.HasPrefix(k, prefix) {
			delete(s.cache, k)
		}
	}
	s.mu.Unlock()
}
