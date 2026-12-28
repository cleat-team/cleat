package engine

import "sync"

// compileLockTable serialises compilation of one key at a time and holds an
// entry for a key only while some goroutine is compiling it or waiting to
// (cleat#5302).
//
// # What it replaced
//
// compileLocks was a sync.Map of key to *sync.Mutex with no Delete anywhere, so
// it held one mutex per distinct module or component the process had ever
// tried to compile, for the life of the process: a long-lived worker serving
// many tenants' artifacts grew it without bound. A compile that FAILED leaked
// its entry too, and a key the cache evicted kept its entry after the
// compiled code was gone.
//
// # Why entries are dropped at "no users" and not when the cache evicts
//
// Both compile paths look in the cache before they take the lock, so no entry
// is made for a key that is already cached, and a goroutine that waited while
// the key became cached finds it at the double check and releases at once. An
// entry with no users therefore never has a later user that the cache would not
// answer first; dropping it at "no users" is never later than eviction. It also
// covers what eviction cannot see: a failed compile stores nothing, so its key
// is never evicted, and drainHeld removes keys without calling the eviction
// hook. And it leaves the hook, which belongs to the worker's ResidentSet
// wiring, alone.
//
// # Why it is race-free
//
// users is read and written only under the table's mutex. acquire increments it
// under that mutex BEFORE it blocks on the key's own mutex, and release unlocks
// the key's mutex and then, under the table's mutex, decrements it and deletes
// the entry only at zero. So a goroutine that has obtained a key's mutex, held
// or waiting, always counts in users, and its entry cannot be deleted from
// under it. That is the hole in "CompareAndDelete right after Unlock": a waiter
// that had already loaded the old mutex would keep waiting on it while a
// newcomer installed a fresh one, and both would then compile. While an entry
// exists every acquirer of that key gets the same mutex, so one goroutine holds
// a key's lock at a time, and once the entry is gone nobody holds or awaits the
// old mutex, so a fresh one cannot overlap it.
type compileLockTable struct {
	mu sync.Mutex
	m  map[string]*compileLock
}

type compileLock struct {
	mu    sync.Mutex // serialises the compile of one key
	users int        // goroutines holding or waiting on mu; guarded by compileLockTable.mu
}

func newCompileLockTable() *compileLockTable {
	return &compileLockTable{m: make(map[string]*compileLock)}
}

// acquire blocks until the caller holds key's lock and returns the function
// that releases it. Call release exactly once, through defer, on every return:
// a missed release leaves the entry, and every later caller of that key,
// waiting forever.
func (t *compileLockTable) acquire(key string) (release func()) {
	t.mu.Lock()
	l, ok := t.m[key]
	if !ok {
		l = new(compileLock)
		t.m[key] = l
	}
	l.users++
	t.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		t.mu.Lock()
		l.users--
		if l.users == 0 {
			delete(t.m, key)
		}
		t.mu.Unlock()
	}
}
