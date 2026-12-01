package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
)

// ErrPromiseAlreadySettled is returned when a promise that exists and is already settled is settled again with a DIFFERENT outcome (another status, or another value). The first
// outcome stands. A repeat of the same outcome is not an error (cleat#4662).
//
// Every statement that settles a promise carries `AND status = 'pending'`. Before that, a second settle matched the settled row and rewrote it: a replayed update completion whose
// handler read something that is not durable (its own clock, a random number) replaced the value the caller had already read.
var ErrPromiseAlreadySettled = errors.New("promise already settled")

// settleRefusal says what a guarded settle that changed no row returns, given what one read of the row found.
//
//   - found is false: the promise is absent, ErrPromiseNotFound as before (#818).
//   - found, with the same status and the same value as the one wanted: nil, a harmless repeat.
//   - found otherwise: ErrPromiseAlreadySettled.
//
// A value that compares unequal only because the store re-encoded it (1.0 against 1, for example) gets ErrPromiseAlreadySettled; that errs safe, because the stored value is the
// one kept and the caller is told so. For "resolved" the values are JSON texts and are compared as values (sameJSONValue); for "rejected" they are plain text.
func settleRefusal(what, promiseID string, found bool, storedStatus, storedValue, wantStatus, wantValue string) error {
	if !found {
		return fmt.Errorf("%s %s: %w", what, promiseID, ErrPromiseNotFound)
	}
	if storedStatus == wantStatus {
		same := storedValue == wantValue
		if wantStatus == "resolved" {
			same = sameJSONValue(storedValue, wantValue)
		}
		if same {
			return nil
		}
	}
	return fmt.Errorf("%s %s: %w (it is %s)", what, promiseID, ErrPromiseAlreadySettled, storedStatus)
}

// sameJSONValue reports whether two JSON texts are the same value, whatever their key order and whitespace. The bytes alone cannot answer that: PostgreSQL keeps the plaintext
// the caller sealed (original key order and spacing) and MySQL's `longtext` keeps the text as given, so two writes of one value can differ in bytes. Both are decoded with
// UseNumber and compared with reflect.DeepEqual. If either does not decode, the bytes are compared.
func sameJSONValue(a, b string) bool {
	if a == b {
		return true
	}
	var va, vb any
	da := json.NewDecoder(bytes.NewReader([]byte(a)))
	da.UseNumber()
	db := json.NewDecoder(bytes.NewReader([]byte(b)))
	db.UseNumber()
	if da.Decode(&va) != nil || db.Decode(&vb) != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

// settledPromiseOutcome turns the result of the existence read that follows a guarded combined settle (UpdateOutcomeStore) that changed no promise row into the settle's answer:
// a promise that is absent is ErrPromiseNotFound, a read that failed is that failure, and one that is present was settled already, which is nil (leaveSettledPromise says why).
func settledPromiseOutcome(readErr error, what, promiseID string) (settledAlready bool, err error) {
	switch {
	case readErr == nil:
		return true, nil
	case errors.Is(readErr, sql.ErrNoRows):
		return false, fmt.Errorf("%s %s: %w", what, promiseID, ErrPromiseNotFound)
	default:
		return false, fmt.Errorf("%s %s: reading the promise that was not updated: %w", what, promiseID, readErr)
	}
}

// logSettledPromise is settledPromiseOutcome plus the WARN that says the first outcome stands; the three stores share it.
func logSettledPromise(ctx context.Context, log *slog.Logger, readErr error, what, promiseID string) error {
	settled, err := settledPromiseOutcome(readErr, what, promiseID)
	if settled {
		log.WarnContext(ctx, "the promise was already settled; its first outcome stands", "promise_id", promiseID)
	}
	return err
}
