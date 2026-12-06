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

// readLevelCache holds tenant levels and one shared floor (READ: design 5.4).
// READ (store below): entries are never evicted; memory grows with the set of
// tenants served for the process lifetime. An unbounded tenant set is a known limit.
type readLevelCache struct {
	mu      sync.Mutex
	tenants map[uuid.UUID]readLevelEntry
	floor   readLevelEntry
}

// EffectiveReadLevel reports the more logging of the tenant level and floor.
// READ (this method): nil readers, errors and unknown values resolve to all.
// Errors cache all for both anchors, so warm tenants share the error-cached floor.
// A later successful read can replace that floor; otherwise it expires at the TTL.
//
// READ (middleware.go): the request path does not call this method yet. S4b is
// its intended production caller; tests exercise it until then, as declared in
// scripts/exported-test-only-baseline.txt. Middleware recording is unchanged.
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
		// READ (store): cache this failure for this tenant and share its floor.
		p.readLevelCache.store(tenantID, plugin.AuditReadAll, plugin.AuditReadAll, now)
		return plugin.AuditReadAll
	}
	t, f := normaliseReadLevel(levels.Tenant), normaliseReadLevel(levels.Floor)
	p.readLevelCache.store(tenantID, t, f, now)
	return combineReadLevels(t, f)
}

// clock returns p.now or time.Now (READ: the convention in background.go).
func (p *Plugin) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

// normaliseReadLevel defaults unknown and unset values to all (READ: design 5.1).
func normaliseReadLevel(v plugin.AuditReadLevel) plugin.AuditReadLevel {
	if v == plugin.AuditReadWritesOnly {
		return plugin.AuditReadWritesOnly
	}
	return plugin.AuditReadAll
}

// combineReadLevels chooses all above writes_only (READ: design 5.2).
// Its callers supply normalised levels.
func combineReadLevels(tenant, floor plugin.AuditReadLevel) plugin.AuditReadLevel {
	if tenant == plugin.AuditReadAll || floor == plugin.AuditReadAll {
		return plugin.AuditReadAll
	}
	return plugin.AuditReadWritesOnly
}

// fresh requires both anchors younger than the TTL (READ: checks below).
// READ (store): a miss refreshes the shared floor for other warm tenants;
// the floor-age check here is defensive since store writes both anchors together.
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

// store refreshes both anchors on a miss (READ: EffectiveReadLevel).
// Hits never extend timestamps, so steady cache hits cannot postpone expiry.
func (c *readLevelCache) store(tenantID uuid.UUID, tenant, floor plugin.AuditReadLevel, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tenants == nil {
		c.tenants = make(map[uuid.UUID]readLevelEntry)
	}
	c.tenants[tenantID] = readLevelEntry{level: tenant, at: now, set: true}
	c.floor = readLevelEntry{level: floor, at: now, set: true}
}
