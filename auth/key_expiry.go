package auth

import (
	"errors"
	"fmt"
	"time"
)

// MaxKeyExpiry is the latest expires_at a key may be given, on every dialect (cleat#4631).
//
// ONE limit, not one per dialect, so the same request means the same thing wherever the worker runs. The binding one is MySQL's: the
// expires_at columns are timestamp(6), whose range ends 2038-01-19, and an insert past it fails with Error 1292 (22007) that the API
// presented as a server error. PostgreSQL's timestamptz and SQL Server's datetime2 hold later times, and a key valid on one dialect and
// refused on another is a worse thing to document than a limit all three share. 2038-01-01 is the cap #4629 uses for MySQL's other
// timestamp columns, kept 18 days inside the maximum for a connection's time zone.
//
// It is a REFUSAL and not a clamp. A cap would silently shorten a credential's life without telling the person who issued it.
var MaxKeyExpiry = time.Date(2038, time.January, 1, 0, 0, 0, 0, time.UTC)

// ErrKeyExpiryTooFar is wrapped by CheckKeyExpiry's error. The API maps it to 400, so a caller can tell a limit from a failure.
var ErrKeyExpiryTooFar = errors.New("auth: an api key's expires_at is later than the limit")

// CheckKeyExpiry returns nil for no expiry (a key that never expires) or an expiry no later than MaxKeyExpiry, and otherwise an error that
// wraps ErrKeyExpiryTooFar and names the limit. Every place that writes an expires_at calls it BEFORE touching the database, so no dialect
// is asked to store a time it cannot.
func CheckKeyExpiry(expiresAt *time.Time) error {
	if expiresAt == nil || !expiresAt.After(MaxKeyExpiry) {
		return nil
	}
	return fmt.Errorf("%w: expires_at %s is after %s, the latest an API key may expire on any database cleat runs on (MySQL's timestamp columns end in January 2038). "+
		"Use an earlier time, or no expiry for a key that does not expire",
		ErrKeyExpiryTooFar, expiresAt.UTC().Format(time.RFC3339), MaxKeyExpiry.Format(time.RFC3339))
}
