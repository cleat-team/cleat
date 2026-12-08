package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strings"
	"testing"
)

// cleat#4553, slice 1b. A sealed state is a fresh ciphertext on every write, so the trigger's `OLD.query_state IS DISTINCT FROM NEW.query_state` cannot tell a changed state from an
// unchanged one. query_state_digest can, and a writer that omits it or binds it to the wrong ciphertext must cost a redundant row and never a lost one.

func headHasHMAC(t *testing.T, db *sql.DB, runID string) bool {
	t.Helper()
	var has bool
	if err := db.QueryRow(`SELECT last_state_hmac IS NOT NULL FROM workflow_change_heads WHERE run_id = $1`, runID).Scan(&has); err != nil {
		t.Fatalf("reading the head of %s: %v", runID, err)
	}
	return has
}

func storedCiphertext(t *testing.T, db *sql.DB, runID string) (ct string, digest sql.NullString) {
	t.Helper()
	if err := db.QueryRow(`SELECT query_state::text, query_state_digest FROM workflow_payloads WHERE id = $1`, runID).Scan(&ct, &digest); err != nil {
		t.Fatalf("reading the stored state of %s: %v", runID, err)
	}
	return ct, digest
}

// TestASealedStateWithoutADigestOrWithAStaleOneStillEmits: the control comes FIRST, because every emit stores that write's hmac in the head and a digest-less or stale-bound write stores
// NULL, so a control placed after one could never suppress.
func TestASealedStateWithoutADigestOrWithAStaleOneStillEmits(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_digest", true)
	enableFeed(t, db, schema)
	ctx := context.Background()
	r := newClaimedRun(t, ctx, store, "digest")
	s1 := map[string]string{"k": "one"}
	s2 := map[string]string{"k": "two"}
	pub := func(what string, s map[string]string) int {
		return stepRows(t, db, r.ID, what, func() error { return store.PublishQueryState(ctx, r.ID, "w-feed", r.Gen, s) })
	}
	tc, err := store.tenantCipherForWrite()
	if err != nil || tc == nil {
		t.Fatalf("PRECONDITION FAILED: no tenant cipher: %v", err)
	}
	// rawWrite is a statement of the kind an operator or an old binary might issue: new ciphertext of S2, with the digest the caller chooses.
	rawWrite := func(what string, digest any) int {
		sealed, _, err := sealQueryStateForStorage(string(marshalQueryState(s2)), tc)
		if err != nil {
			t.Fatal(err)
		}
		return stepRows(t, db, r.ID, what, func() error {
			_, err := db.Exec(`UPDATE workflow_payloads SET query_state = $2, query_state_digest = $3 WHERE id = $1`, r.ID, sealed, digest)
			return err
		})
	}

	// Phase 1, the control: must give 0.
	if n := pub("publish S1", s1); n != 1 {
		t.Fatalf("PRECONDITION FAILED: the first publish added %d row(s), want 1", n)
	}
	if n := pub("publish S2", s2); n != 1 {
		t.Fatalf("PRECONDITION FAILED: the second publish added %d row(s), want 1", n)
	}
	if !headHasHMAC(t, db, r.ID) {
		t.Fatal("PRECONDITION FAILED: the head holds no hmac after a digested write, so the control below could not suppress")
	}
	ct1, _ := storedCiphertext(t, db, r.ID)
	if n := pub("publish S2 again", s2); n != 0 {
		t.Errorf("CONTROL: publishing the same sealed state again added %d row(s), want 0", n)
	}
	if ct2, _ := storedCiphertext(t, db, r.ID); ct2 == ct1 {
		t.Error("PRECONDITION FAILED: the stored ciphertext did not change on the repeat, so the WHEN clause never saw a difference and the control proves nothing about the digest")
	}

	// Phase 2, the known-positives: each must give 1.
	if n := rawWrite("a raw write of S2 with NO digest", nil); n != 1 {
		t.Errorf("a changed ciphertext with no digest added %d row(s), want 1: a writer that omits the digest must cost a redundant row, not a lost one", n)
	}
	if headHasHMAC(t, db, r.ID) {
		t.Error("the head still holds an hmac after a digest-less write; it must be cleared so a later write cannot be suppressed against a state the feed did not see")
	}
	if n := pub("publish S2 to re-arm", s2); n != 1 {
		t.Errorf("the publish after a digest-less write added %d row(s), want 1 (the head had no hmac to match)", n)
	}
	if !headHasHMAC(t, db, r.ID) {
		t.Fatal("PRECONDITION FAILED: the head holds no hmac after a digested write")
	}
	_, prevDigest := storedCiphertext(t, db, r.ID)
	if !prevDigest.Valid {
		t.Fatal("PRECONDITION FAILED: the publish stored no digest")
	}
	// The hmac half is right (same plaintext), but the binding names the PREVIOUS ciphertext.
	if n := rawWrite("a raw write of S2 with a digest bound to the previous ciphertext", prevDigest.String); n != 1 {
		t.Errorf("a changed ciphertext with a STALE digest added %d row(s), want 1: the binding names the previous ciphertext, so the hmac must not be trusted", n)
	}
}

// TestTheDigestHasTheBindingAndHmacShape: the unit-level facts the trigger relies on.
func TestTheDigestHasTheBindingAndHmacShape(t *testing.T) {
	enc, err := NewPayloadEncryption(validKey(t))
	if err != nil {
		t.Fatal(err)
	}
	tcA, err := enc.forTenant("aaaaaaaa-0000-4000-8000-000000004553")
	if err != nil {
		t.Fatal(err)
	}
	tcB, err := enc.forTenant("bbbbbbbb-0000-4000-8000-000000004553")
	if err != nil {
		t.Fatal(err)
	}
	plain := string(marshalQueryState(map[string]string{"k": "v"}))
	s1, d1, err := sealQueryStateForStorage(plain, tcA)
	if err != nil || !d1.Valid {
		t.Fatalf("seal 1: %v valid=%v", err, d1.Valid)
	}
	s2, d2, err := sealQueryStateForStorage(plain, tcA)
	if err != nil || !d2.Valid {
		t.Fatalf("seal 2: %v", err)
	}
	if s1 == s2 {
		t.Fatal("PRECONDITION FAILED: two seals of one plaintext are identical, so the nonce is not fresh")
	}
	split := func(d string) (string, string) {
		parts := strings.SplitN(d, ":", 2)
		if len(parts) != 2 {
			t.Fatalf("a digest does not have the <binding>:<hmac> shape")
		}
		return parts[0], parts[1]
	}
	b1, h1 := split(d1.String)
	b2, h2 := split(d2.String)
	if h1 != h2 {
		t.Error("the same plaintext under one tenant gave two different hmacs")
	}
	if b1 == b2 {
		t.Error("two different ciphertexts gave the same binding")
	}
	// The binding is sha256 of the base64 text inside the JSON string, which is what the trigger recomputes from `query_state #>> '{}'`.
	text := strings.Trim(s1, `"`)
	sum := sha256.Sum256([]byte(text))
	if b1 != hex.EncodeToString(sum[:]) {
		t.Error("the binding is not sha256 of the sealed text")
	}
	_, dB, err := sealQueryStateForStorage(plain, tcB)
	if err != nil {
		t.Fatal(err)
	}
	if _, hB := split(dB.String); hB == h1 {
		t.Error("two tenants gave the same hmac for one plaintext")
	}
	plainSum := sha256.Sum256([]byte(plain))
	if h1 == hex.EncodeToString(plainSum[:]) {
		t.Error("the hmac is the plain SHA-256 of the plaintext: it is not keyed")
	}
	// Plaintext (no cipher): no digest.
	if _, d, err := sealQueryStateForStorage(plain, nil); err != nil || d.Valid {
		t.Errorf("an unsealed state produced a digest (valid=%v, err=%v)", d.Valid, err)
	}
}
