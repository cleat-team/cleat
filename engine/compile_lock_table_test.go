package engine

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cleat#5302. compileLocks kept one mutex per key ever compiled, for the life of the process.
// compileLockTable keeps an entry only while a goroutine holds or awaits that key.
//
// No test sleeps. Every wait is a channel receive or a poll of the table's own state with
// Gosched, and every wait is bounded, so a wrong implementation fails in seconds with a
// message naming the cause instead of running into the package timeout.

const compileLockWait = 10 * time.Second

func (t *compileLockTable) sizeForTest() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}

// usersOf is the number of goroutines counted on key, and whether it has an entry.
func usersOf(t *compileLockTable, key string) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	l, ok := t.m[key]
	if !ok {
		return 0, false
	}
	return l.users, true
}

// waitUsers polls until key has want users, failing with why if that never happens.
func waitUsers(tb testing.TB, t *compileLockTable, key string, want int, why string) {
	tb.Helper()
	deadline := time.After(compileLockWait)
	for {
		if n, ok := usersOf(t, key); ok && n == want {
			return
		}
		select {
		case <-deadline:
			n, ok := usersOf(t, key)
			tb.Fatalf("%s: key %q has users=%d (entry present: %v), want %d", why, key, n, ok, want)
		default:
			runtime.Gosched()
		}
	}
}

func recvWithin(tb testing.TB, c <-chan struct{}, why string) {
	tb.Helper()
	select {
	case <-c:
	case <-time.After(compileLockWait):
		tb.Fatal(why)
	}
}

func TestACompileLockEntryIsDroppedWhenItsLastUserReleases(t *testing.T) {
	tbl := newCompileLockTable()

	for i := 0; i < 1000; i++ {
		key := fmt.Sprintf("k%d", i)
		release := tbl.acquire(key)
		if n, ok := usersOf(tbl, key); !ok || n != 1 {
			t.Fatalf("while %q is held: users=%d present=%v, want 1 and present", key, n, ok)
		}
		release()
	}
	if got := tbl.sizeForTest(); got != 0 {
		t.Fatalf("1000 distinct keys each acquired and released left %d entries, want 0: the table grows with every key ever compiled", got)
	}

	// Three goroutines on one key: the holder and two waiters.
	const key = "shared"
	releaseHolder := tbl.acquire(key)
	var wg sync.WaitGroup
	acquired := make(chan struct{}, 2)
	proceed := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release := tbl.acquire(key)
			acquired <- struct{}{}
			<-proceed
			release()
		}()
	}
	waitUsers(t, tbl, key, 3, "two waiters never registered behind the holder")
	releaseHolder()
	if n, ok := usersOf(tbl, key); !ok || n != 2 {
		t.Fatalf("after the holder released, users=%d present=%v, want 2 and present (two goroutines still count on %q)", n, ok, key)
	}
	recvWithin(t, acquired, "no waiter ever acquired after the holder released")
	close(proceed)
	wg.Wait()
	if got := tbl.sizeForTest(); got != 0 {
		t.Fatalf("after every user released, %d entries remain, want 0", got)
	}
}

// TestAWaiterParkedOnAKeyKeepsItsEntryAlive is the case a delete-after-unlock scheme gets wrong:
// a goroutine that already has the key's mutex must keep its entry, so a newcomer cannot be
// given a second mutex for the same key while the first is held.
func TestAWaiterParkedOnAKeyKeepsItsEntryAlive(t *testing.T) {
	tbl := newCompileLockTable()
	const k = "k"

	releaseG1 := tbl.acquire(k)

	holding := make(chan struct{})
	releaseG2 := make(chan struct{})
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		release := tbl.acquire(k)
		close(holding)
		<-releaseG2
		release()
	}()
	waitUsers(t, tbl, k, 2, "waiter never registered")

	releaseG1()
	recvWithin(t, holding, "G2 never acquired after G1 released")
	if n, ok := usersOf(tbl, k); !ok || n != 1 {
		t.Fatalf("G2 holds %q but users=%d present=%v, want 1 and present: the entry G2 holds was deleted under it", k, n, ok)
	}

	acquired := make(chan struct{})
	done3 := make(chan struct{})
	go func() {
		defer close(done3)
		release := tbl.acquire(k)
		close(acquired)
		release()
	}()
	// G3 must queue behind G2 on the same mutex, never get a mutex of its own.
	deadline := time.After(compileLockWait)
	for registered := false; !registered; {
		select {
		case <-acquired:
			t.Fatalf("a second holder of %q while G2 still holds it", k)
		case <-deadline:
			t.Fatal("G3 never registered behind G2")
		default:
			if n, ok := usersOf(tbl, k); ok && n == 2 {
				registered = true
			} else {
				runtime.Gosched()
			}
		}
	}
	close(releaseG2)
	recvWithin(t, done2, "G2 never finished")
	recvWithin(t, acquired, "G3 never acquired after G2 released")
	recvWithin(t, done3, "G3 never finished")
	if got := tbl.sizeForTest(); got != 0 {
		t.Fatalf("%d entries remain after every user released, want 0", got)
	}
}

func TestOneKeyIsHeldByOneGoroutineAtATime(t *testing.T) {
	tbl := newCompileLockTable()
	keys := []string{"a", "b", "c", "d"}
	inside := make([]atomic.Int64, len(keys))
	maxSeen := make([]atomic.Int64, len(keys))

	var wg sync.WaitGroup
	for g := 0; g < 64; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				ki := (g + i) % len(keys)
				release := tbl.acquire(keys[ki])
				n := inside[ki].Add(1)
				for {
					m := maxSeen[ki].Load()
					if n <= m || maxSeen[ki].CompareAndSwap(m, n) {
						break
					}
				}
				runtime.Gosched()
				inside[ki].Add(-1)
				release()
			}
		}(g)
	}
	wg.Wait()
	for i, k := range keys {
		if m := maxSeen[i].Load(); m != 1 {
			t.Errorf("key %q was held by up to %d goroutines at once, want exactly 1", k, m)
		}
	}
	if got := tbl.sizeForTest(); got != 0 {
		t.Fatalf("%d entries remain after the run, want 0", got)
	}
}

func TestDifferentKeysDoNotSerialiseEachOther(t *testing.T) {
	tbl := newCompileLockTable()
	releaseA := tbl.acquire("a")
	defer releaseA()

	got := make(chan struct{})
	go func() {
		release := tbl.acquire("b")
		release()
		close(got)
	}()
	select {
	case <-got:
	case <-time.After(compileLockWait):
		t.Fatal("acquire(b) blocked behind a held lock on a: one lock for every key would serialise unrelated compiles")
	}
}
