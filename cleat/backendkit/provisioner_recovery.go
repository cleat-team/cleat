package backendkit

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"
)

// ErrRecoveryKeyLapsed means the worker definitively rejected the recovery
// credential before a replacement was available to resume.
var ErrRecoveryKeyLapsed = errors.New("backendkit: recovery key lapsed")

// RecoveryKey holds the credential issued by the admin recovery-key route.
type RecoveryKey struct {
	KeyID, Secret string
}

// Format redacts the secret under every fmt verb.
func (k RecoveryKey) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "backendkit.RecoveryKey{KeyID:%q, Secret:<redacted>}", k.KeyID)
}

// LogValue redacts the secret when the key is logged as an attribute.
func (k RecoveryKey) LogValue() slog.Value {
	return slog.GroupValue(slog.String("key_id", k.KeyID), slog.String("secret", "<redacted>"))
}

// AdoptRecoveryKey stores an authorized recovery credential before rotating
// it to a permanent key. A recently completed adoption returns nil without
// contacting the worker or writing the store. The context must have a deadline.
func (p *Provisioner) AdoptRecoveryKey(ctx context.Context, tenantID string, ks KeyStore, base *Client, rk RecoveryKey, opt RotateOptions) error {
	return p.adoptRecoveryKey(ctx, tenantID, ks, base, rk, opt, time.Now)
}

func (p *Provisioner) adoptRecoveryKey(ctx context.Context, id string, ks KeyStore, base *Client, rk RecoveryKey, opt RotateOptions, clock func() time.Time) error {
	opt, err := rotationOptions(ctx, "AdoptRecoveryKey", id, ks, base, opt)
	if err != nil {
		return err
	}
	key := &StoredKey{KeyID: rk.KeyID, Secret: rk.Secret, Recovery: true}
	if !usableKey(key) {
		return errors.New("backendkit: AdoptRecoveryKey requires a complete recovery credential")
	}

	r := keyRotation{id: id, store: ks, base: base, verifyTimeout: opt.VerifyTimeout, recoveryID: rk.KeyID}
	intentID := rand.Text()
	bound := false
	for ctx.Err() == nil {
		rec, err := ks.Load(ctx, id)
		if err != nil {
			return err
		}
		switch {
		case slices.Contains(rec.Consumed, rk.KeyID):
			return nil
		case storedKeyID(rec.Current) == rk.KeyID && rec.Current.Recovery:
			// Resume with the credential already held by the store.
		case rec.Retiring == rk.KeyID && rec.RetiringRecovery:
			if !usableKey(rec.Current) {
				return tenantKeyLost(rec)
			}
			return r.retire(ctx, rec)
		case bound:
			return ErrRotationSuperseded
		default:
			var retry bool
			rec, retry, err = r.installRecovery(ctx, rec, key)
			if retry {
				continue
			}
			if err != nil {
				return err
			}
		}

		bound = true
		if rec.Pending == nil && rec.Retiring == "" && usableKey(rec.Current) {
			// Check for a lapse before writing a rotation lease.
			if err := r.probeRecovery(ctx, rec.Current); upstreamStatus(err) == http.StatusUnauthorized {
				if err := r.checkUnauthorized(ctx, rec, false); err != nil {
					return err
				}
				return ErrRecoveryKeyLapsed
			} else if err != nil {
				return err
			}
		}
		retry, err := r.rotateSnapshot(ctx, rec, intentID, opt.Lease, clock)
		if !retry {
			return err
		}
		if err := waitHandshakeRetry(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (r keyRotation) installRecovery(ctx context.Context, rec KeyRecord, key *StoredKey) (KeyRecord, bool, error) {
	seen := make(map[string]bool, 3)
	var retiring *StoredKey
	// Promotion stores only the Retiring ID. The input can authenticate
	// that ID when it matches, as can a matching Current or Pending.
	if rec.Retiring == key.KeyID {
		retiring = key
	}
	for _, named := range []*StoredKey{rec.Current, rec.Pending, retiring} {
		if storedKeyID(named) == "" || seen[named.KeyID] {
			continue
		}
		if !usableKey(named) {
			return KeyRecord{}, false, fmt.Errorf("backendkit: cannot probe incomplete stored key %q", named.KeyID)
		}
		seen[named.KeyID] = true
		err := r.probeRecovery(ctx, named)
		if err == nil {
			return KeyRecord{}, false, ErrRotationSuperseded
		}
		if upstreamStatus(err) != http.StatusUnauthorized {
			return KeyRecord{}, false, err
		}
	}
	if moved, err := r.recoveryVersionMoved(ctx, rec.Version); moved || err != nil {
		return KeyRecord{}, moved, err
	}

	err := r.probeRecovery(ctx, key)
	if upstreamStatus(err) == http.StatusUnauthorized {
		if moved, err := r.recoveryVersionMoved(ctx, rec.Version); moved || err != nil {
			return KeyRecord{}, moved, err
		}
		return KeyRecord{}, false, ErrRecoveryKeyLapsed
	}
	if err != nil {
		return KeyRecord{}, false, err
	}

	next, result, err := r.swap(ctx, rec, KeyRecord{Current: key})
	return next, result == rotationRejected || result == rotationMoved, err
}

func (r keyRotation) recoveryVersionMoved(ctx context.Context, version uint64) (bool, error) {
	now, err := r.store.Load(ctx, r.id)
	return err == nil && now.Version != version, err
}

func (r keyRotation) probeRecovery(ctx context.Context, key *StoredKey) error {
	probe, cancel := context.WithTimeout(ctx, r.verifyTimeout)
	defer cancel()
	return tenantKeyRequest(probe, r.client(key), http.MethodGet, "/api/keys")
}
