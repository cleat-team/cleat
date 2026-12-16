package backendkit

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"
)

// KeyRecord holds a tenant's current credential and any unfinished rotation.
// JSON encoding includes credentials for persistence. Treat encoded records
// and JSON-encoded wrappers containing them as credentials.
type KeyRecord struct {
	Version          uint64
	Current          *StoredKey
	Pending          *StoredKey
	Retiring         string
	RetiringRecovery bool
	Rotation         *RotationIntent
	// Consumed holds the newest eight completed recovery key IDs, oldest first.
	Consumed []string
}

// StoredKey holds a credential. Confirmed indicates permanence on the worker.
// Recovery identifies a provisional recovery key reserved for adoption.
// JSON encoding retains Secret for durable storage.
type StoredKey struct {
	KeyID, Secret string
	Confirmed     bool
	Recovery      bool
}

// RotationIntent identifies the holder of a rotation lease.
type RotationIntent struct {
	ID         string
	Generation uint64
	Expires    time.Time
}

// KeyStore atomically replaces detached record snapshots per tenant.
// Load returns an empty payload for a missing row, with the retained version
// (zero before the first write). CompareAndSwap returns false, nil on a stale
// expectation. A matching write ignores next.Version and atomically stores the
// replacement and expect+1. The version survives row loss and must never wrap.
// A write error can mean the replacement committed. Stores must detach their
// state from both supplied and returned snapshots, including pointer and slice fields.
type KeyStore interface {
	Load(ctx context.Context, tenantID string) (KeyRecord, error)
	CompareAndSwap(ctx context.Context, tenantID string, expect uint64, next KeyRecord) (bool, error)
}

// Format redacts the credential under every fmt verb.
func (k StoredKey) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "backendkit.StoredKey{KeyID:%q, Secret:<redacted>, Confirmed:%t, Recovery:%t}", k.KeyID, k.Confirmed, k.Recovery)
}

// LogValue redacts the secret when the key is logged as an attribute.
func (k StoredKey) LogValue() slog.Value {
	return slog.GroupValue(slog.String("key_id", k.KeyID), slog.String("secret", "<redacted>"),
		slog.Bool("confirmed", k.Confirmed), slog.Bool("recovery", k.Recovery))
}

// LogValue redacts both credentials when the record is logged as an attribute.
func (r KeyRecord) LogValue() slog.Value {
	attrs := []slog.Attr{slog.Uint64("version", r.Version), slog.String("retiring", r.Retiring),
		slog.Bool("retiring_recovery", r.RetiringRecovery), slog.Any("consumed", r.Consumed)}
	if r.Current != nil {
		attrs = append(attrs, slog.Attr{Key: "current", Value: r.Current.LogValue()})
	}
	if r.Pending != nil {
		attrs = append(attrs, slog.Attr{Key: "pending", Value: r.Pending.LogValue()})
	}
	if r.Rotation != nil {
		attrs = append(attrs, slog.Any("rotation", r.Rotation))
	}
	return slog.GroupValue(attrs...)
}

// nextKeyRecord carries the recovery history through every replacement.
func nextKeyRecord(before, next KeyRecord) KeyRecord {
	next.Consumed = slices.Clone(before.Consumed)
	if before.RetiringRecovery && before.Retiring != "" && next.Retiring != before.Retiring {
		next.Consumed = append(next.Consumed, before.Retiring)
		if len(next.Consumed) > 8 {
			next.Consumed = slices.Clone(next.Consumed[len(next.Consumed)-8:])
		}
	}
	if next.Retiring == "" {
		next.RetiringRecovery = false
	}
	return next
}
