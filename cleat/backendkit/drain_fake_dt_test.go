package backendkit

// Fake modes DrainTenant's tests add (child cleat-3552-s5-3-drain-tenant). Each has a self-test and a known-positive, as
// drain_fake_test.go's header requires of every mode.

import (
	"net/http"
	"testing"
)

// fwRevokeTenantKey revokes the key with id keyID: from then on the fake answers it 401, as the worker does for a key
// that was deleted or disabled. The store has no other setter (grep -n 'revoked = ' drain_fake_*.go).
func (fw *fakeWorker) fwRevokeTenantKey(keyID string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	for _, k := range fw.keys {
		if k.id == keyID {
			k.revoked = true
			return
		}
	}
	fw.t.Fatalf("fake worker: fwRevokeTenantKey: no key %q", keyID)
}

// A revoked key gets 401 on a tenant route, and its unrevoked twin (the same tenant, a second key) gets 200 on that
// route: the mode revokes one key and nothing else.
func TestFakeRevoke_RevokedKeyIs401AndItsTwinIs200(t *testing.T) {
	fw := newFakeWorker(t, fwOptions{})
	tid, key1, _ := fw.tenantWithKey("a")
	id2, key2 := fw.MintTenantKey(tid, nil)
	id1 := ""
	for _, k := range fw.keys {
		if k.secret == key1 {
			id1 = k.id
		}
	}
	if st, _, _ := fw.Do(key1, http.MethodGet, "/api/keys", nil, nil); st != 200 {
		t.Fatalf("before the revoke: %d, want 200", st)
	}
	fw.fwRevokeTenantKey(id1)
	if st, _, _ := fw.Do(key1, http.MethodGet, "/api/keys", nil, nil); st != 401 {
		t.Fatalf("a revoked key: %d, want 401", st)
	}
	if st, _, _ := fw.Do(key2, http.MethodGet, "/api/keys", nil, nil); st != 200 {
		t.Fatalf("the unrevoked twin %s: %d, want 200", id2, st)
	}
}
