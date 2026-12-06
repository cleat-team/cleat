package main

import (
	"context"
	"fmt"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// readAuditLevelsFromStore (READ: main.go's pluginEnv literal) is the pluginEnv closure's body, extracted so a test
// can drive it with a fake store: the closure itself is written inside main()
// and unreachable from a test without restructuring it.
//
// READ (type assertions below): the bounds reader is asserted before any query: ShardedStore has
// GetTenantPolicy but deliberately no bounds reader (engine/tenant_policy.go's
// doc comment says why), so a sharded deployment must fail here rather than fan
// GetTenantPolicy out across every shard first. The plugin then fails open to
// `all` for every tenant.
func readAuditLevelsFromStore(ctx context.Context, st engine.WorkflowStore) (plugin.AuditReadLevels, error) {
	boundsReader, ok := st.(engine.TenantPolicyBoundsReader)
	if !ok {
		return plugin.AuditReadLevels{}, fmt.Errorf("this store has no tenant policy bounds reader (a sharded deployment does not yet)")
	}
	policyReader, ok := st.(engine.TenantPolicyReader)
	if !ok {
		return plugin.AuditReadLevels{}, fmt.Errorf("this store has no tenant policy reader")
	}
	b, err := boundsReader.GetTenantPolicyBounds(ctx)
	if err != nil {
		return plugin.AuditReadLevels{}, err
	}
	p, err := policyReader.GetTenantPolicy(ctx)
	if err != nil {
		return plugin.AuditReadLevels{}, err
	}
	return plugin.AuditReadLevels{
		Tenant: plugin.AuditReadLevel(p.ReadLogging),
		Floor:  plugin.AuditReadLevel(b.ReadFloor),
	}, nil
}
