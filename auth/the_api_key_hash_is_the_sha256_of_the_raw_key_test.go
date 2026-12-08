package auth

import (
	"bytes"
	"crypto/sha256"
	"testing"
)

// HashAPIKey has to be the reviewed sink and nothing else. If it returned the
// raw key, or a different digest, no test in cmd/cleat-worker would notice: the
// liveness tests inject a fake resolver that ignores the bytes it is given. The
// failure that would reach production is a worker logging "does not resolve"
// for a perfectly live key on every boot.
func TestHashAPIKeyIsTheSHA256OfTheRawKey(t *testing.T) {
	// The placeholder .gitleaks.toml allowlists; the value's shape is
	// irrelevant here, only that a key goes in and a digest comes out.
	const key = "cleat_sk_testvalidkey123"
	want := sha256.Sum256([]byte(key))

	got := HashAPIKey(key)
	if !bytes.Equal(got, want[:]) {
		t.Fatalf("HashAPIKey(%q) = %x, want SHA-256 %x", key, got, want[:])
	}
	if bytes.Equal(got, []byte(key)) {
		t.Fatal("HashAPIKey returned the raw key; a lookup hash must not be the value itself")
	}
}
