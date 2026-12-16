package backendkit

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrRotationInProgress means another holder has an unexpired intent.
	ErrRotationInProgress = errors.New("backendkit: rotation in progress")
	// ErrRotationSuperseded means the record moved or a versioned write lost.
	ErrRotationSuperseded = errors.New("backendkit: rotation superseded")
	// ErrRotationFailed means Pending was definitively rejected and cleared,
	// or Pending aliases Current and requires reconciliation.
	ErrRotationFailed = errors.New("backendkit: rotation failed")
	// ErrRotationKeyLimit means the worker refused to mint at its live key cap.
	ErrRotationKeyLimit = errors.New("backendkit: rotation key limit")
)

// workerLiveKeyLimit mirrors auth.MaxLiveTenantKeys. The worker's key_limit
// reason indicates this cap was reached, even on a truncated history page.
const workerLiveKeyLimit = 25

// RotationKeyLimitError describes the cap refusal and the cleanup preceding it.
type RotationKeyLimitError struct {
	Live, Revoked int
	Truncated     bool
}

func (e *RotationKeyLimitError) Error() string {
	return fmt.Sprintf("%v: tenant holds %d live keys, cleanup revoked %d abandoned rotation keys (listing truncated: %t); revoke an unused key",
		ErrRotationKeyLimit, e.Live, e.Revoked, e.Truncated)
}

func (e *RotationKeyLimitError) Unwrap() error { return ErrRotationKeyLimit }

// RotateOptions bounds a liveness probe and controls when another replica
// may take over. Zero defaults to 10 seconds and three probe timeouts.
type RotateOptions struct {
	VerifyTimeout time.Duration
	Lease         time.Duration
}

// RotateKey replaces a stored tenant credential or finishes a durable rotation.
// ctx must have a deadline. base supplies the endpoint and transport for tenant
// requests. Callers may retry after an intent expires or after reloading a
// superseded record.
func (p *Provisioner) RotateKey(ctx context.Context, tenantID string, ks KeyStore, base *Client, opt RotateOptions) error {
	return p.rotateKey(ctx, tenantID, ks, base, opt, time.Now)
}

func (p *Provisioner) rotateKey(ctx context.Context, id string, ks KeyStore, base *Client, opt RotateOptions, clock func() time.Time) error {
	opt, err := rotationOptions(ctx, "RotateKey", id, ks, base, opt)
	if err != nil {
		return err
	}

	r := keyRotation{id: id, store: ks, base: base, verifyTimeout: opt.VerifyTimeout}
	intentID := rand.Text()
	for ctx.Err() == nil {
		rec, err := ks.Load(ctx, id)
		if err != nil {
			return fmt.Errorf("backendkit: load rotation record: %w", err)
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

func rotationOptions(ctx context.Context, operation, id string, ks KeyStore, base *Client, opt RotateOptions) (RotateOptions, error) {
	if id == "" || ks == nil || base == nil {
		return opt, errors.New("backendkit: " + operation + " requires a tenant ID, key store and base client")
	}
	if _, ok := ctx.Deadline(); !ok {
		return opt, errors.New("backendkit: " + operation + " requires a context deadline")
	}
	if opt.Lease < 0 || opt.VerifyTimeout < 0 {
		return opt, errors.New("backendkit: " + operation + " requires nonnegative timeouts")
	}
	if opt.VerifyTimeout == 0 {
		opt.VerifyTimeout = 10 * time.Second
	}
	if opt.Lease == 0 {
		if opt.VerifyTimeout > math.MaxInt64/3 {
			return opt, errors.New("backendkit: default rotation lease overflows")
		}
		opt.Lease = 3 * opt.VerifyTimeout
	}

	return opt, nil
}

// rotateSnapshot retries only a rejected intent acquisition. The caller
// dispatches again using the newly loaded record.
func (r keyRotation) rotateSnapshot(ctx context.Context, rec KeyRecord, intentID string, lease time.Duration, clock func() time.Time) (bool, error) {
	if !usableKey(rec.Current) {
		return false, tenantKeyLost(rec)
	}
	if !rec.Current.Confirmed && !rec.Current.Recovery {
		return false, errors.New("backendkit: RotateKey requires a confirmed Current or a Recovery Current")
	}
	if rec.Retiring != "" {
		return false, r.retire(ctx, rec)
	}
	if rec.Pending != nil && rec.Pending.KeyID == rec.Current.KeyID {
		return false, fmt.Errorf("%w: Pending key ID equals Current key ID", ErrRotationFailed)
	}
	now := clock()
	if rec.Rotation != nil && rec.Rotation.Expires.After(now) {
		return false, ErrRotationInProgress
	}
	generation, err := nextRotationVersion(rec.Version)
	if err != nil {
		return false, err
	}
	// Acquiring the intent must leave a version for publishing Pending.
	if rec.Pending == nil {
		if _, err := nextRotationVersion(generation); err != nil {
			return false, err
		}
	}
	next := rec
	next.Rotation = &RotationIntent{ID: intentID, Generation: generation, Expires: now.Add(lease)}
	acquired, result, err := r.swap(ctx, rec, next)
	if result == rotationRejected {
		return true, err
	}
	if err != nil {
		return false, err
	}
	if acquired.Pending != nil {
		return false, r.verifyAndPromote(ctx, acquired, &rec)
	}
	return false, r.mintAndPublish(ctx, acquired, rec.Rotation)
}

type keyRotation struct {
	id            string
	store         KeyStore
	base          *Client
	verifyTimeout time.Duration
	recoveryID    string
}

func (r keyRotation) client(key *StoredKey) *Client {
	return deriveTenantClient(r.base, r.id, key.Secret)
}

func (r keyRotation) mintAndPublish(ctx context.Context, rec KeyRecord, priorIntent *RotationIntent) error {
	client := r.client(rec.Current)
	list, err := client.ListKeys(ctx, true)
	if err != nil {
		return r.beforePublishError(ctx, rec, priorIntent, err)
	}
	revoked := 0
	for _, key := range list.Keys {
		if !rotationOrphan(rec, key) {
			continue
		}
		result, err := client.RevokeKey(ctx, key.KeyID)
		if upstreamStatus(err) == http.StatusNotFound {
			continue
		}
		if err != nil {
			return r.beforePublishError(ctx, rec, priorIntent, fmt.Errorf("backendkit: rotation cleanup: %w", err))
		}
		if result.Revoked && !result.AlreadyRevoked {
			revoked++
		}
	}

	description := fmt.Sprintf("%sg%d:%s", rotationDescriptionPrefix, rec.Rotation.Generation, rec.Rotation.ID)
	info, key, err := client.MintKey(ctx, MintKeyRequest{Description: description})
	if keyConflictReason(err) == "key_limit" {
		limit := &RotationKeyLimitError{Live: workerLiveKeyLimit, Revoked: revoked, Truncated: list.Truncated}
		return r.release(ctx, rec, nil, errors.Join(limit, err))
	}
	if err != nil {
		return r.beforePublishError(ctx, rec, priorIntent, err)
	}
	if !key.Confirmed || info.Status != "active" || info.DisabledAt != nil || key.KeyID == rec.Current.KeyID {
		return errors.New("backendkit: mint key: invalid replacement metadata")
	}

	next := rec
	next.Pending = &key
	published, result, err := r.swap(ctx, rec, next)
	if result == rotationRejected {
		latest, loadErr := r.store.Load(ctx, r.id)
		if loadErr == nil && !recordNamesKey(latest, key.KeyID) {
			// Only an observed CAS rejection authorizes disposal. A 401
			// here cannot diagnose loss of the newer record's credential.
			_, revokeErr := client.RevokeKey(ctx, key.KeyID)
			if upstreamStatus(revokeErr) == http.StatusUnauthorized {
				return errors.Join(err, r.checkUnauthorized(ctx, rec, false))
			}
		}
		return errors.Join(err, loadErr)
	}
	if err != nil {
		return err
	}
	return r.verifyAndPromote(ctx, published, nil)
}

func recordNamesKey(rec KeyRecord, id string) bool {
	return id == storedKeyID(rec.Current) || id == storedKeyID(rec.Pending) || id == rec.Retiring
}

func rotationOrphan(rec KeyRecord, key KeyInfo) bool {
	if key.Status != "active" || key.KeyID == "" || recordNamesKey(rec, key.KeyID) {
		return false
	}
	marker, ok := strings.CutPrefix(key.Description, rotationDescriptionPrefix+"g")
	if !ok {
		return false
	}
	generation, id, ok := strings.Cut(marker, ":")
	if !ok || id == "" {
		return false
	}
	n, err := strconv.ParseUint(generation, 10, 64)
	return err == nil && n > 0 && n < rec.Rotation.Generation
}

func (r keyRotation) beforePublishError(ctx context.Context, rec KeyRecord, prior *RotationIntent, err error) error {
	switch {
	case upstreamStatus(err) == http.StatusUnauthorized:
		if moved := r.checkUnauthorized(ctx, rec, false); moved != nil {
			return moved
		}
		if r.recoveryID != "" {
			next := rec
			next.Rotation = prior
			if _, _, err := r.swap(ctx, rec, next); err != nil {
				return err
			}
			return ErrRecoveryKeyLapsed
		}
		return tenantKeyLost(rec)
	case errors.Is(err, ErrKeyManagementUnavailable):
		return r.release(ctx, rec, prior, err)
	default:
		// Keep the lease after an uncertain worker response. The next
		// generation can sweep eligible abandoned keys after expiry.
		return err
	}
}

func (r keyRotation) verifyAndPromote(ctx context.Context, rec KeyRecord, resumedFrom *KeyRecord) error {
	if !usableKey(rec.Pending) {
		return errors.New("backendkit: rotation Pending credential is incomplete")
	}
	probe, cancel := context.WithTimeout(ctx, r.verifyTimeout)
	err := tenantKeyRequest(probe, r.client(rec.Pending), http.MethodGet, "/api/keys")
	cancel()
	switch {
	case upstreamStatus(err) == http.StatusUnauthorized:
		if moved := r.checkUnauthorized(ctx, rec, true); moved != nil {
			return moved
		}
		next := rec
		next.Pending, next.Rotation = nil, nil
		if _, _, err := r.swap(ctx, rec, next); err != nil {
			return err
		}
		return ErrRotationFailed
	case errors.Is(err, ErrKeyManagementUnavailable) && resumedFrom != nil:
		return r.release(ctx, rec, resumedFrom.Rotation, err)
	case err != nil:
		return fmt.Errorf("backendkit: verify rotation key: %w", err)
	}

	next := rec
	current := *rec.Pending
	current.Confirmed, current.Recovery = true, false
	next.Current, next.Pending, next.Retiring = &current, nil, rec.Current.KeyID
	next.RetiringRecovery = rec.Current.Recovery
	// rec is the exact published or resumed snapshot verified above.
	promoted, _, err := r.swap(ctx, rec, next)
	if err != nil {
		return err
	}
	return r.retire(ctx, promoted)
}

func (r keyRotation) retire(ctx context.Context, rec KeyRecord) error {
	if rec.Retiring == rec.Current.KeyID {
		return errors.New("backendkit: Retiring key ID equals Current key ID")
	}
	err := retireTenantKey(ctx, r.base, r.id, rec)
	if upstreamStatus(err) == http.StatusUnauthorized {
		if moved := r.checkUnauthorized(ctx, rec, false); moved != nil {
			return moved
		}
		return tenantKeyLost(rec)
	}
	if err != nil {
		return fmt.Errorf("backendkit: retire rotation key: %w", err)
	}
	next := rec
	next.Retiring, next.Rotation = "", nil
	latest, result, err := r.swap(ctx, rec, next)
	if result == rotationRejected {
		var loadErr error
		latest, loadErr = r.store.Load(ctx, r.id)
		if loadErr != nil {
			return errors.Join(err, loadErr)
		}
	}
	if (result == rotationRejected || result == rotationMoved) && r.recoveryID == "" &&
		sameStoredKey(latest.Current, next.Current) &&
		latest.Pending == nil && latest.Retiring == "" && latest.Rotation == nil {
		return nil
	}
	if (result == rotationRejected || result == rotationMoved) &&
		r.recoveryID != "" && slices.Contains(latest.Consumed, r.recoveryID) {
		return nil
	}
	return err
}

func (r keyRotation) checkUnauthorized(ctx context.Context, before KeyRecord, pending bool) error {
	now, err := r.store.Load(ctx, r.id)
	if err != nil {
		return fmt.Errorf("backendkit: reload after unauthorized rotation request: %w", err)
	}
	expected, actual := before.Current, now.Current
	if pending {
		expected, actual = before.Pending, now.Pending
	}
	if now.Version != before.Version || !sameStoredKey(actual, expected) {
		return ErrRotationSuperseded
	}
	return nil
}

func (r keyRotation) release(ctx context.Context, rec KeyRecord, prior *RotationIntent, cause error) error {
	next := rec
	next.Rotation = prior
	_, result, err := r.swap(ctx, rec, next)
	if result == rotationRejected {
		_, loadErr := r.store.Load(ctx, r.id)
		err = errors.Join(err, loadErr)
	}
	if err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

type rotationWriteResult int

const (
	rotationUnresolved rotationWriteResult = iota
	rotationCommitted
	rotationRejected
	rotationMoved
)

func nextRotationVersion(version uint64) (uint64, error) {
	if version == math.MaxUint64 {
		return 0, errors.New("backendkit: rotation key record version exhausted")
	}
	return version + 1, nil
}

// swap uses the version of the snapshot that authorized the write. After a
// lost reply only an exact next snapshot establishes that the write committed.
func (r keyRotation) swap(ctx context.Context, before, next KeyRecord) (KeyRecord, rotationWriteResult, error) {
	version, err := nextRotationVersion(before.Version)
	if err != nil {
		return KeyRecord{}, rotationUnresolved, err
	}
	next = nextKeyRecord(before, next)
	next.Version = version
	won, err := r.store.CompareAndSwap(ctx, r.id, before.Version, next)
	if err == nil {
		if won {
			return next, rotationCommitted, nil
		}
		return KeyRecord{}, rotationRejected, ErrRotationSuperseded
	}
	writeErr := fmt.Errorf("backendkit: write rotation record: %w", err)
	now, loadErr := r.store.Load(ctx, r.id)
	if loadErr != nil {
		return KeyRecord{}, rotationUnresolved, errors.Join(writeErr, loadErr)
	}
	if sameKeyRecord(now, next) {
		return now, rotationCommitted, nil
	}
	if !sameKeyRecord(now, before) {
		return now, rotationMoved, errors.Join(ErrRotationSuperseded, writeErr)
	}
	return KeyRecord{}, rotationUnresolved, writeErr
}
