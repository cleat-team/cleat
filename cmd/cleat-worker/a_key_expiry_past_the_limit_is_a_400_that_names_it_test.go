package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
)

// cleat#4631: POST /api/keys with an expires_at past the limit every dialect can store answers 400 and names the limit, on every dialect, instead of the
// server error MySQL's timestamp column turned it into. The store is a fake, so the same answer is what PostgreSQL and SQL Server callers get.
func TestAKeyExpiryPastTheLimitIsA400ThatNamesTheLimitAndNeverReachesTheStore(t *testing.T) {
	f, fk := buildKeysHTTP(t)
	late := auth.MaxKeyExpiry.Add(time.Second).UTC().Format(time.RFC3339)
	w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey, `{"expires_at":"`+late+`"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("an expiry one second past the limit = %d %s, want 400", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{late, "2038-01-01T00:00:00Z", "MySQL"} {
		if !strings.Contains(body, want) {
			t.Errorf("the 400 lacks %q: %s", want, body)
		}
	}
	if strings.Contains(body, "auth:") {
		t.Errorf("the 400 leaks the package's error prefix: %s", body)
	}
	if fk.mintCalls != 0 {
		t.Errorf("the store was asked to mint %d times for an expiry it cannot hold", fk.mintCalls)
	}
}

// The boundary, so the limit is not read as "any 2038 date" or "any date this decade": exactly the limit is a key; the day before is a key.
func TestAKeyMayExpireOnTheLimitAndNotAfterIt(t *testing.T) {
	f, fk := buildKeysHTTP(t)
	for _, tc := range []struct {
		at   time.Time
		want int
	}{
		{auth.MaxKeyExpiry, http.StatusCreated},
		{auth.MaxKeyExpiry.AddDate(0, 0, -1), http.StatusCreated},
		{auth.MaxKeyExpiry.Add(time.Second), http.StatusBadRequest},
	} {
		before := fk.mintCalls
		w := doBody(f, http.MethodPost, "/api/keys", f.tenantAKey, `{"expires_at":"`+tc.at.Format(time.RFC3339)+`"}`)
		if w.Code != tc.want {
			t.Errorf("expires_at %s = %d %s, want %d", tc.at.Format(time.RFC3339), w.Code, w.Body.String(), tc.want)
		}
		if (tc.want == http.StatusCreated) != (fk.mintCalls == before+1) {
			t.Errorf("expires_at %s: the store was asked %d time(s)", tc.at.Format(time.RFC3339), fk.mintCalls-before)
		}
	}
}
