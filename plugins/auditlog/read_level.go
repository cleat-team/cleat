package auditlog

import (
	"context"
	"sync"
	"time"

	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// readLevelTTL is how long a resolved level is reused before the host is asked
// again. THE DESIGN'S PROPOSAL, CHOSEN AND NOT MEASURED (design 5.4, section
// 10): the staleness window an operator's floor change pays, and the cost of
// the lookup it saves, are both UNMEASURED. S4b's benchmark is what measures
// the request-path cost.
const readLevelTTL = 30 * time.Second

type readLevelEntry struct {
	level plugin.AuditReadLevel
	at    time.Time
	set   bool
}

// readLevelCache holds one entry per tenant AND one process-wide floor entry.
// READ (design section 5.4): the floor is shared because the row is database-wide: caching the EFFECTIVE
// level per tenant instead would leave every other tenant's cached answer
// stale after a floor change until its own entry expired.
//
// tenants is never evicted: it holds one entry per tenant this process has
// looked up, for the process lifetime -- the same shape and the same bound as
// headsSeen (plugin.go). Growth is bounded by the number of tenants served, not by
// the number of requests; a process that serves an unbounded set of tenant ids
// would grow it without bound, and that is a known limit, not a per-request
// leak (recorded under "Not done").
type readLevelCache struct {
	mu      sync.Mutex
	tenants map[uuid.UUID]readLevelEntry
	floor   readLevelEntry
}

// EffectiveReadLevel reports the level a tenant's requests should be logged
// at: the more logging of the tenant's own value and the operator's floor.
//
// THE ONE FUNCTION S4b's middleware will call -- nothing calls it on the
// request path until then, so this PR changes no recorded row. It is exported
// so S4b can call it from middleware.go; until that lands the tests are its
// only caller, which is why it carries a line in
// scripts/exported-test-only-baseline.txt.
//
// FAIL TOWARD LOGGING: a nil reader, a reader error and an unrecognised value
// all resolve to AuditReadAll. A reader error is CACHED as AuditReadAll for
// both anchors, so a database outage does not put a query in front of every
// request -- the cost is that a transient error keeps `all` for up to one TTL,
// which is the safe direction for a security log. Because the floor anchor is
// shared, one tenant's failed read temporarily raises the floor to `all` for
// every tenant (READ: store and fresh below).
func (p *Plugin) EffectiveReadLevel(ctx context.Context, tenantID uuid.UUID) plugin.AuditReadLevel {
	if p.readLevels == nil {
		return plugin.AuditReadAll
	}
	now := p.clock()
	if t, f, ok := p.readLevelCache.fresh(tenantID, now); ok {
		return combineReadLevels(t, f)
	}
	levels, err := p.readLevels(ctx, tenantID)
	if err != nil {
		// Both anchors, so the outage is not re-queried per request.
		p.readLevelCache.store(tenantID, plugin.AuditReadAll, plugin.AuditReadAll, now)
		return plugin.AuditReadAll
	}
	t, f := normaliseReadLevel(levels.Tenant), normaliseReadLevel(levels.Floor)
	p.readLevelCache.store(tenantID, t, f, now)
	return combineReadLevels(t, f)
}

// clock is p.now, or time.Now when a test has not set one -- the convention
// background.go already uses.
func (p *Plugin) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// normaliseReadLevel maps every value onto the two the design defines. "" is a
// tenant who has written nothing, which is `all` (design 5.1); anything else
// this code does not know is also `all`, never passed through -- a value the
// plugin cannot interpret must not be able to log less.
func normaliseReadLevel(v plugin.AuditReadLevel) plugin.AuditReadLevel {
	if v == plugin.AuditReadWritesOnly {
		return plugin.AuditReadWritesOnly
	}
	return plugin.AuditReadAll
}

// combineReadLevels returns the more logging of the two: `all` above
// `writes_only` (design 5.2). Both arguments are already normalised.
func combineReadLevels(tenant, floor plugin.AuditReadLevel) plugin.AuditReadLevel {
	if tenant == plugin.AuditReadAll || floor == plugin.AuditReadAll {
		return plugin.AuditReadAll
	}
	return plugin.AuditReadWritesOnly
}

// fresh reports the cached pair ONLY when BOTH anchors are younger than the
// TTL. READ: store-on-miss refreshes the shared floor even for warm tenants.
// The floor-age check is defensive: store writes both anchors together.
func (c *readLevelCache) fresh(tenantID uuid.UUID, now time.Time) (plugin.AuditReadLevel, plugin.AuditReadLevel, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.tenants[tenantID]
	if !ok || !t.set || !c.floor.set {
		return "", "", false
	}
	if now.Sub(t.at) >= readLevelTTL || now.Sub(c.floor.at) >= readLevelTTL {
		return "", "", false
	}
	return t.level, c.floor.level, true
}

// store writes both anchors at the same instant. EVERY read stores both: a
// miss triggered by either anchor refreshes the pair, so a floor change is
// picked up at the next read for any tenant. The floor's timestamp is never
// extended on a cache HIT -- that is what would let steady traffic starve it.
func (c *readLevelCache) store(tenantID uuid.UUID, tenant, floor plugin.AuditReadLevel, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tenants == nil {
		c.tenants = make(map[uuid.UUID]readLevelEntry)
	}
	c.tenants[tenantID] = readLevelEntry{level: tenant, at: now, set: true}
	c.floor = readLevelEntry{level: floor, at: now, set: true}
}
