package auth

// SetDropHooks installs synchronization points on a store owned by a test.
func SetDropHooks(s *TenantStore, afterHead func(string), beforeCount, beforeDelete, afterRoutine, beforeCommit func()) {
	s.afterDropHeadLock = afterHead
	s.beforeDropCount = beforeCount
	s.beforeDropDelete = beforeDelete
	s.afterDropRoutine = afterRoutine
	s.beforeDropCommit = beforeCommit
}
