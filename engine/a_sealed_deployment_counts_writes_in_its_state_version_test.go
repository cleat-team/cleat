package engine

import (
	"context"
	"testing"
)

// cleat#4552, review of the first push. On PostgreSQL with --encrypt-sensitive-payloads every write seals query_state afresh, with a random nonce, so the version's comparison
// (the old value against the new one) is between two ciphertexts that never match: the version counts WRITES there, not changes. The docs and the engine comment say so; this pins
// it, and pins the control beside it (the same writes on a deployment that does not seal), so a change that made sealed comparison stable, or broke the plain one, goes red here and
// the docs are read again. Neither half is a promise the number makes to a waiter, which only needs "never goes down": see the note in query_state_version.go.
func TestOnASealedDeploymentTheStateVersionCountsWritesAndOnAPlainOneItCountsChanges(t *testing.T) {
	db := testDB(t)
	t.Cleanup(func() { db.Close() })
	enc, err := NewPayloadEncryption(validKey(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	for _, c := range []struct {
		name             string
		factory          *PostgresStoreFactory
		sealed           bool
		wantAfterEmpty   int64 // the first publish is an EMPTY state
		wantAfterFirst   int64 // then {status: open}
		wantAfterRepeat  int64 // then {status: open} again
		wantAfterChanged int64 // then {status: closed}
	}{
		{"sealing on (--encrypt-sensitive-payloads)", NewPostgresStoreFactory(db, "public").WithEncryption(enc, true), true, 1, 2, 3, 4},
		{"sealing off (the control)", NewPostgresStoreFactory(db, "public"), false, 0, 1, 1, 2},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			store, lease, err := c.factory.OpenStore(ctx, DefaultTenantUUID)
			if err != nil {
				t.Fatalf("OpenStore: %v", err)
			}
			t.Cleanup(func() { _ = lease.Close() })
			id := newIntentWorkflow(t, ctx, store, "qsv-sealed")
			wf, err := claimSpecific(t, ctx, store, id, "w-qsv-sealed")
			if err != nil {
				t.Fatalf("PRECONDITION FAILED: claim: %v", err)
			}
			steps := []struct {
				what  string
				state map[string]string
				want  int64
			}{
				{"an empty state published first", map[string]string{}, c.wantAfterEmpty},
				{"the first non-empty state", map[string]string{"status": "open"}, c.wantAfterFirst},
				{"the same state again", map[string]string{"status": "open"}, c.wantAfterRepeat},
				{"a different state", map[string]string{"status": "closed"}, c.wantAfterChanged},
			}
			for _, s := range steps {
				if err := store.PublishQueryState(ctx, id, "w-qsv-sealed", wf.Generation, s.state); err != nil {
					t.Fatalf("PRECONDITION FAILED: publish %v: %v", s.state, err)
				}
				if got := versionOf(t, ctx, store, id); got != s.want {
					t.Errorf("sealed=%v: after %s the version is %d, want %d", c.sealed, s.what, got, s.want)
				}
			}
		})
	}
}
