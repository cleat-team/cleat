package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// cleat#4631. An API key's expires_at past MaxKeyExpiry is refused with one limit on every dialect, before a database is asked to store it:
// MySQL's timestamp(6) ends in January 2038 and answered a later time with Error 1292, which the API presented as a server error.

func TestCheckKeyExpiryRefusesOnlyWhatIsLaterThanTheLimit(t *testing.T) {
	at := func(d time.Duration) *time.Time { v := MaxKeyExpiry.Add(d); return &v }
	for name, tc := range map[string]struct {
		in      *time.Time
		refused bool
	}{
		"no expiry (a key that never expires)": {nil, false},
		"a key expiring next year":             {func() *time.Time { v := time.Now().AddDate(1, 0, 0); return &v }(), false},
		"exactly the limit":                    {at(0), false},
		"one nanosecond before it":             {at(-time.Nanosecond), false},
		"one nanosecond after it":              {at(time.Nanosecond), true},
		"one second after it":                  {at(time.Second), true},
		"a century out":                        {at(100 * 365 * 24 * time.Hour), true},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckKeyExpiry(tc.in)
			if tc.refused != (err != nil) {
				t.Fatalf("CheckKeyExpiry(%v) = %v, refused should be %v", tc.in, err, tc.refused)
			}
			if err != nil && !errors.Is(err, ErrKeyExpiryTooFar) {
				t.Errorf("the refusal does not wrap ErrKeyExpiryTooFar, so a caller cannot tell a limit from a failure: %v", err)
			}
		})
	}
}

func TestTheRefusalNamesTheTimeAndTheLimit(t *testing.T) {
	late := time.Date(2045, time.March, 4, 5, 6, 7, 0, time.UTC)
	err := CheckKeyExpiry(&late)
	if err == nil {
		t.Fatal("PRECONDITION FAILED: 2045 was accepted, so this measures nothing")
	}
	for _, want := range []string{"2045-03-04T05:06:07Z", "2038-01-01T00:00:00Z", "MySQL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal lacks %q: %v", want, err)
		}
	}
	// A time in another zone is judged by the instant it names, and shown in UTC.
	est := time.FixedZone("EST", -5*3600)
	justInside := time.Date(2037, time.December, 31, 23, 0, 0, 0, est) // 2038-01-01T04:00Z: after the limit
	if CheckKeyExpiry(&justInside) == nil {
		t.Error("an expiry written in a zone west of UTC that is after the limit as an instant was accepted")
	}
}

// Each store entry that writes an expires_at refuses BEFORE it touches the database. The stores here have no database at all: if the check were missing,
// the call would reach the nil *sql.DB and panic, so a pass means the refusal came first, on every dialect's spelling.
func TestEveryStoreEntryRefusesALateExpiryBeforeItAsksTheDatabase(t *testing.T) {
	late := MaxKeyExpiry.Add(24 * time.Hour)
	for _, dialect := range []string{DialectPostgres, DialectMySQL, DialectMSSQL} {
		t.Run(dialect, func(t *testing.T) {
			ts := &TenantStore{dialect: dialect}
			if _, _, err := ts.MintKey(context.Background(), uuid.New(), "late", &late, nil); !errors.Is(err, ErrKeyExpiryTooFar) {
				t.Errorf("MintKey = %v, want ErrKeyExpiryTooFar", err)
			}
			if err := ts.CreateOAuthAPIKey(context.Background(), uuid.New(), "late", "raw", late, "oauth"); !errors.Is(err, ErrKeyExpiryTooFar) {
				t.Errorf("CreateOAuthAPIKey = %v, want ErrKeyExpiryTooFar", err)
			}
			opStore := &OperatorStore{dialect: dialect}
			if _, err := opStore.CreateOperatorKey(context.Background(), "raw", OperatorKeySpec{Description: "late", ExpiresAt: &late, Scopes: []string{ScopeAdmin}}); !errors.Is(err, ErrKeyExpiryTooFar) {
				t.Errorf("CreateOperatorKey = %v, want ErrKeyExpiryTooFar", err)
			}
		})
	}
}
