//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// setScopeWat takes the virtual object scope ("order", "o-1") and returns. The engine takes the key `vo:order:o-1` from it, so the module is the
// engine's own spelling of a contended virtual object and not a string the test can drift from.
const setScopeWat = `(module
  (import "env" "cleat_set_scope" (func $scope (param i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "order")
  (data (i32.const 96) "o-1")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $scope (i32.const 64) (i32.const 5) (i32.const 96) (i32.const 3) (i32.const 512) (i32.const 256)))
    (i64.const 0)))`

// acquireLockWat takes the lock "k1" for a minute and returns; the engine records the acquisition and answers the guest.
const acquireLockWat = `(module
  (import "env" "cleat_acquire_lock" (func $lock (param i32 i32 i64) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "k1")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $lock (i32.const 64) (i32.const 2) (i64.const 60000)))
    (i64.const 0)))`

// TestLockStoreContended: a seeded contended key suspends `set_scope` with the engine's own reason, and the same run against an unseeded store
// takes the scope. The two differ only in the store's state, so the suspension is the contention and not the module.
func TestLockStoreContended(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, setScopeWat)
	key := "vo:order:o-1"

	contended := NewLockStore()
	contended.SetHeld(key, "other")
	out, err := Run(ctx, wasm, Input{Nonce: "nl", Locks: contended})
	if err != nil {
		t.Fatal(err)
	}
	if out.Suspension == nil || !strings.Contains(out.Suspension.Reason, "virtual object scope "+key+" held by another workflow") {
		t.Fatalf("a contended scope: suspension %+v, err %q; want the engine's held-by-another-workflow reason", out.Suspension, out.Err)
	}

	free := NewLockStore()
	out, err = Run(ctx, wasm, Input{Nonce: "nl", Locks: free})
	if err != nil {
		t.Fatal(err)
	}
	if out.Suspension != nil {
		t.Errorf("an unseeded scope suspended at %q", out.Suspension.Reason)
	}
	// The run acquires the key and releases it on the way out (releaseHeldScopes), so the row is gone by the time the run returns and the
	// evidence is the log: an acquire, then a release of the same key.
	if got := keysOf(out.Accesses, "lock"); len(got) != 2 || got[0] != key || got[1] != key {
		t.Errorf("lock accesses = %v, want the acquire and the release of %s", got, key)
	}
}

// TestLockSeedContendsThroughTheLeg: a case's `lock:vo:order:o-1` seed reaches the engine's key through the fixture and suspends set_scope on it.
// The seed's id is the engine's key and not a case-derived one, which is what this pins: a prefixed id would seed a row nothing reads and the
// scope would acquire.
func TestLockSeedContendsThroughTheLeg(t *testing.T) {
	ctx := context.Background()
	e := &Env{SDK: "go", Tree: loadTree(t), Wasm: mustWat(t, setScopeWat)}
	host := guard.Host{
		SeedValues: map[string]json.RawMessage{"lock:vo:order:o-1": json.RawMessage(`{"holder":"self"}`)},
	}
	steps := []guard.Step{{Op: "get_scope"}}
	in, u, err := e.fixture(ctx, "lock/contended", host, scriptInput("nl", false, steps), "nl", nil)
	if err != nil {
		t.Fatal(err)
	}
	if u != nil {
		t.Fatalf("the fixture: %s", u.Reason)
	}
	if in.Locks == nil {
		t.Fatal("a lock: seed built no lock store")
	}
	if _, ok := in.Locks.Holder("vo:order:o-1"); !ok {
		t.Fatalf("the seed is not under the engine's key: %v", in.Locks)
	}
	// The run itself: the module takes the same scope, and the seeded key makes it suspend with the engine's reason.
	out, err := Run(ctx, e.Wasm, Input{Nonce: "nl", Locks: in.Locks})
	if err != nil {
		t.Fatal(err)
	}
	if out.Suspension == nil || !strings.Contains(out.Suspension.Reason, "held by another workflow") {
		t.Errorf("suspension %+v, want the held-by-another-workflow reason", out.Suspension)
	}
}

// TestLockStoreReleaseHolder: a release by the holder reports released, a release by another id does not, and the holder a seed declares is the
// one the store reports. The default holder of a seed is "other", so a case that says only `{}` seeds a key the run cannot release.
func TestLockStoreReleaseHolder(t *testing.T) {
	ctx := context.Background()
	s := NewLockStore()
	if acquired, err := s.AcquireConcurrencyKey(ctx, "k", "w", time.Minute); err != nil || !acquired {
		t.Fatalf("a free key: %v %v", acquired, err)
	}
	if acquired, _ := s.AcquireConcurrencyKey(ctx, "k", "other", time.Minute); acquired {
		t.Error("a second workflow acquired a held key")
	}
	if released, _ := s.ReleaseConcurrencyKey(ctx, "k", "other"); released {
		t.Error("another workflow released the holder's key")
	}
	if released, _ := s.ReleaseConcurrencyKey(ctx, "k", "w"); !released {
		t.Error("the holder's release did not report released")
	}
	if _, ok := s.Holder("k"); ok {
		t.Error("the key is still held after its holder released it")
	}

	seeded := NewLockStore()
	seeded.SetHeld("vo:a:b", "")
	if holder, _ := seeded.Holder("vo:a:b"); holder != "other" {
		t.Errorf("a seed with no holder is held by %q, want the default other", holder)
	}
	seeded.SetHeld("vo:a:c", "self")
	if holder, _ := seeded.Holder("vo:a:c"); holder != "self" {
		t.Errorf("a seed declaring self is held by %q", holder)
	}
}

// TestLockStoreRecordsTheBoundary: every acquisition and release is an access at the `lock` boundary, and a read-back's Acquire is not: the
// read-back is the runner's, and a case asserting `lock: []` must not fail on it.
func TestLockStoreRecordsTheBoundary(t *testing.T) {
	ctx := context.Background()
	log := &AccessLog{}
	s := NewLockStore()
	s.Log = log
	s.SetHeld("held", "other")
	seeds := []SeedSpec{{Kind: "lock", ID: "held"}}
	if u := Verify(ctx, seeds, nil, nil, s, ReadBackOptions{}); u != nil {
		t.Fatalf("the read-back: %s", u.Reason)
	}
	if got := keysOf(log.All(), "lock"); len(got) != 0 {
		t.Fatalf("the read-back recorded %v, want no access: it is not the run's", got)
	}
	if _, err := s.AcquireConcurrencyKey(ctx, "free", "w", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseConcurrencyKey(ctx, "free", "w"); err != nil {
		t.Fatal(err)
	}
	want := []string{"free", "free"}
	if got := keysOf(log.All(), "lock"); len(got) != len(want) {
		t.Errorf("lock accesses = %v, want %v", got, want)
	}
}

// TestLockSeedRoundTrip: a `lock:` seed parses with its holder, applies to the store, and reads back through the acquisition the engine makes. A
// seed with no store is a case error and not a silent acquisition.
func TestLockSeedRoundTrip(t *testing.T) {
	ctx := context.Background()
	seeds := seedsFor(t, map[string]string{
		"lock:vo:order:o-1": `{"holder":"self"}`,
		"lock:k1":           `{}`,
	})
	if len(seeds) != 2 || seeds[0].Holder != "" || seeds[1].Holder != "self" {
		t.Fatalf("seeds = %+v", seeds)
	}
	s := NewLockStore()
	if err := Apply(seeds, nil, nil, s); err != nil {
		t.Fatal(err)
	}
	if u := Verify(ctx, seeds, nil, nil, s, ReadBackOptions{}); u != nil {
		t.Fatalf("clean seeds: %s", u.Reason)
	}
	if err := Apply(seeds, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "builds no lock store") {
		t.Errorf("a lock seed with no store: %v", err)
	}

	// A lock's body is its own shape: `state` is refused on a lock and `holder` on a child, which one shared struct with
	// DisallowUnknownFields could not deliver.
	for name, raw := range map[string]map[string]json.RawMessage{
		"a state on a lock":   {"lock:k": json.RawMessage(`{"state":"running"}`)},
		"a holder on a child": {"child:c": json.RawMessage(`{"state":"running","holder":"self"}`)},
	} {
		if _, err := ParseSeeds(raw); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	// The guard's tree check accepts a lock seed keyed on the engine's scope key, which is the grammar D1 loosened. The case is edited in memory on
	// a file that is already in the tree: a lock case file is S4d's, and this child adds no case file.
	tree := loadTree(t)
	edited := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Host.SeedValues = map[string]json.RawMessage{"lock:vo:order:o-1": json.RawMessage(`{"holder":"self"}`)}
	})
	var refusals []string
	for _, v := range guard.CheckTree(edited) {
		if strings.Contains(v, "invalid host seed") {
			refusals = append(refusals, v)
		}
	}
	if len(refusals) != 0 {
		t.Errorf("the guard refused a scope-keyed lock seed: %v", refusals)
	}
	// The known-positive: the same grammar still refuses a colon in a CHILD seed's name, so the loosening is the lock kind's and not a general one.
	colonChild := editCase(t, tree, "durable-version", "version/value", func(c *guard.Case) {
		c.Host.SeedValues = map[string]json.RawMessage{"child:a:b": json.RawMessage(`{"state":"running"}`)}
	})
	found := false
	for _, v := range guard.CheckTree(colonChild) {
		found = found || strings.Contains(v, "invalid host seed")
	}
	if !found {
		t.Error("a child seed with a colon in its name was accepted: the grammar was loosened for every kind")
	}
}
