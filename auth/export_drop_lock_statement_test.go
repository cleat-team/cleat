package auth

// DropLockTenantStatement returns the statement a tenant drop locks the tenant's row with, for one dialect.
// It exists so a test in auth_test can run the drop's REAL lock statement against a row another session holds
// through admin.lock_tenant_incarnation, and so prove the two lock the same row the same way (cleat#3552 S5e).
func DropLockTenantStatement(dialect string) string {
	s, _ := dropStatements(dialect)
	return s.lockTenant
}
