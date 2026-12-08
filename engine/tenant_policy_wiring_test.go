package engine

// A store that stops satisfying an optional interface does not fail to compile.
// The reader is reached by a type assertion that returns silently on failure,
// so without this file a store could drop TenantPolicyReader and every tenant
// on it would silently resolve to "no policy written" -- the failure mode
// tenant_settings_wiring_test.go exists for, one interface over.
//
// The ShardedStore lines are the same claim for the sharded path; they are what
// makes GetTenantPolicy/WriteTenantPolicy reached at all rather than a method
// set that no interface requires.
var (
	_ TenantPolicyReader       = (*PostgresStore)(nil)
	_ TenantPolicyWriter       = (*PostgresStore)(nil)
	_ TenantPolicyBoundsReader = (*PostgresStore)(nil)

	_ TenantPolicyReader       = (*MySQLStore)(nil)
	_ TenantPolicyWriter       = (*MySQLStore)(nil)
	_ TenantPolicyBoundsReader = (*MySQLStore)(nil)

	_ TenantPolicyReader       = (*MSSQLStore)(nil)
	_ TenantPolicyWriter       = (*MSSQLStore)(nil)
	_ TenantPolicyBoundsReader = (*MSSQLStore)(nil)

	_ TenantPolicyReader = (*ShardedStore)(nil)
	_ TenantPolicyWriter = (*ShardedStore)(nil)
	// No TenantPolicyBoundsReader on ShardedStore: see that interface's doc
	// comment (one bounds row per shard database is an S6 question).
)
