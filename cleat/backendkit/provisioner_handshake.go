package backendkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

var (
	// ErrConcurrentProvision means a competing write prevented key publication.
	ErrConcurrentProvision = errors.New("backendkit: concurrent tenant provisioning")
	// ErrTenantKeyLost means a keyless replay could not settle the stored credential.
	ErrTenantKeyLost = errors.New("backendkit: tenant key lost")
	// ErrKeyManagementUnavailable means the worker refused tenant key management.
	ErrKeyManagementUnavailable = errors.New("backendkit: key management unavailable")
	// ErrRecoveryInProgress means Current is reserved for recovery adoption.
	ErrRecoveryInProgress = errors.New("backendkit: tenant key recovery in progress")
)

const rotationDescriptionPrefix = "backendkit-rotation:"

// TenantKeyLostError carries the distinct key IDs held in the local record.
type TenantKeyLostError struct {
	KeyIDs []string
}

func (e *TenantKeyLostError) Error() string {
	return fmt.Sprintf("%v (key IDs: %q)", ErrTenantKeyLost, e.KeyIDs)
}

// Unwrap makes the loss match ErrTenantKeyLost.
func (e *TenantKeyLostError) Unwrap() error { return ErrTenantKeyLost }

func tenantKeyLost(rec KeyRecord) error {
	detail := &TenantKeyLostError{}
	seen := map[string]bool{"": true}
	for _, id := range []string{storedKeyID(rec.Current), storedKeyID(rec.Pending), rec.Retiring} {
		if !seen[id] {
			detail.KeyIDs = append(detail.KeyIDs, id)
			seen[id] = true
		}
	}
	return detail
}

func storedKeyID(key *StoredKey) string {
	if key == nil {
		return ""
	}
	return key.KeyID
}

func usableKey(key *StoredKey) bool {
	return key != nil && key.KeyID != "" && key.Secret != ""
}

// EnsureAndConfirm replays tenant provisioning, publishes any provisional key
// to ks before confirming it, and verifies a stored key on keyless replays.
// The context must have a deadline to bound retries. The operator client and
// base must reach the same logical worker. Tenant requests use base's endpoint
// and transport and authenticate with the credential loaded from ks.
func (p *Provisioner) EnsureAndConfirm(ctx context.Context, req TenantRequest, ks KeyStore, base *Client) (Tenant, error) {
	if err := validateTenantRequest(req); err != nil {
		return Tenant{}, err
	}
	if ks == nil || base == nil {
		return Tenant{}, errors.New("backendkit: EnsureAndConfirm requires a key store and a base client")
	}
	if _, ok := ctx.Deadline(); !ok {
		return Tenant{}, errors.New("backendkit: EnsureAndConfirm requires a context deadline")
	}
	if strings.HasPrefix(req.KeyDescription, rotationDescriptionPrefix) {
		return Tenant{}, errors.New("backendkit: reserved rotation key description prefix")
	}

	id := req.TenantID
	for ctx.Err() == nil {
		rec, err := ks.Load(ctx, id)
		if err != nil {
			return Tenant{}, err
		}
		if rec.Current != nil && rec.Current.Recovery {
			return Tenant{}, ErrRecoveryInProgress
		}
		if rec.Retiring != "" && usableKey(rec.Current) {
			next, restart, err := finishRetirement(ctx, ks, id, base, rec)
			if err != nil {
				return Tenant{}, err
			}
			if restart {
				continue
			}
			rec = next
		}

		tenant, key, err := p.EnsureTenant(ctx, req)
		if err != nil {
			return Tenant{}, err
		}
		if key != nil {
			next := KeyRecord{Current: &StoredKey{KeyID: key.KeyID, Secret: key.Secret}}
			if !usableKey(next.Current) {
				return Tenant{}, errors.New("backendkit: provisioning returned an incomplete key")
			}
			var won bool
			rec, won, err = handshakeSwap(ctx, ks, id, rec, next, publishKey)
			if err != nil {
				return Tenant{}, err
			}
			if !won {
				return Tenant{}, ErrConcurrentProvision
			}
		} else {
			if !usableKey(rec.Current) {
				return Tenant{}, tenantKeyLost(rec)
			}
			restart, err := probeCurrent(ctx, ks, id, base, rec)
			if err != nil {
				return Tenant{}, err
			}
			if restart {
				continue
			}
			if rec.Current.Confirmed {
				return tenant, nil
			}
		}

		err = retryHandshake(ctx, true, func() error {
			return p.ConfirmKey(ctx, id, rec.Current.KeyID)
		})
		if errors.Is(err, ErrNoProvisionalKey) {
			if key == nil {
				return Tenant{}, tenantKeyLost(rec)
			}
			continue
		}
		if err != nil {
			return Tenant{}, err
		}
		next := rec
		marked := *rec.Current
		marked.Confirmed = true
		next.Current = &marked
		if _, _, err := handshakeSwap(ctx, ks, id, rec, next, markConfirmed); err != nil {
			return Tenant{}, err
		}
		return tenant, nil
	}
	return Tenant{}, ctx.Err()
}

func finishRetirement(ctx context.Context, ks KeyStore, id string, base *Client, rec KeyRecord) (KeyRecord, bool, error) {
	err := retireTenantKey(ctx, base, id, rec)
	if upstreamStatus(err) == http.StatusUnauthorized {
		restart, err := reloadAfterUnauthorized(ctx, ks, id, rec)
		return rec, restart, err
	}
	if err != nil {
		return KeyRecord{}, false, err
	}
	next := rec
	next.Retiring = ""
	next.Rotation = nil
	stored, won, err := handshakeSwap(ctx, ks, id, rec, next, clearRetirement)
	return stored, !won, err
}

// retireTenantKey settles an already removed key as well as a successful DELETE.
func retireTenantKey(ctx context.Context, base *Client, id string, rec KeyRecord) error {
	client := deriveTenantClient(base, id, rec.Current.Secret)
	err := tenantKeyRequest(ctx, client, http.MethodDelete, "/api/keys/"+url.PathEscape(rec.Retiring))
	if upstreamStatus(err) == http.StatusNotFound {
		return nil
	}
	return err
}

func probeCurrent(ctx context.Context, ks KeyStore, id string, base *Client, rec KeyRecord) (bool, error) {
	client := deriveTenantClient(base, id, rec.Current.Secret)
	err := retryHandshake(ctx, false, func() error {
		return tenantKeyRequest(ctx, client, http.MethodGet, "/api/keys")
	})
	if upstreamStatus(err) != http.StatusUnauthorized {
		return false, err
	}
	restart, err := reloadAfterUnauthorized(ctx, ks, id, rec)
	if err != nil || restart {
		return restart, err
	}
	return false, tenantKeyLost(rec)
}

func reloadAfterUnauthorized(ctx context.Context, ks KeyStore, id string, rec KeyRecord) (bool, error) {
	now, err := ks.Load(ctx, id)
	if err != nil {
		return false, err
	}
	return now.Version != rec.Version || now.Current == nil ||
		now.Current.KeyID != rec.Current.KeyID || now.Current.Secret != rec.Current.Secret, nil
}

// tenantKeyRequest forwards any trace supplied by the caller on the probe and
// retirement requests. The operator POSTs still use the shared doJSON path,
// where propagation is deferred until it can be applied across that helper's callers.
func tenantKeyRequest(ctx context.Context, client *Client, method, path string) error {
	req, err := http.NewRequestWithContext(ctx, method, client.BaseURL+path, nil)
	if err != nil {
		return err
	}
	plugin.SetTraceparentFromContext(ctx, req)
	resp, err := client.doRequest(req)
	if err != nil {
		switch upstreamStatus(err) {
		case http.StatusForbidden, http.StatusNotImplemented:
			return fmt.Errorf("%w: %w", ErrKeyManagementUnavailable, err)
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return &UpstreamStatusError{Status: resp.StatusCode}
	}
	return nil
}

func upstreamStatus(err error) int {
	var status *UpstreamStatusError
	if errors.As(err, &status) {
		return status.Status
	}
	return 0
}

func retryHandshake(ctx context.Context, confirm bool, call func() error) error {
	for ctx.Err() == nil {
		err := call()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		status := upstreamStatus(err)
		var timeout net.Error
		var transport *url.Error
		retry := status >= 500 && status <= 599 && !errors.Is(err, ErrKeyManagementUnavailable) ||
			errors.As(err, &timeout) && timeout.Timeout() ||
			confirm && errors.As(err, &transport)
		if !retry {
			return err
		}
		if err := waitHandshakeRetry(ctx); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func waitHandshakeRetry(ctx context.Context) error {
	timer := time.NewTimer(10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type handshakeWrite int

const (
	clearRetirement handshakeWrite = iota
	publishKey
	markConfirmed
)

// handshakeSwap distinguishes a known loss from an unresolved write error.
// A matching reread establishes the write. A missing row cannot establish
// publication or a final mark, but a version beyond the publication
// generation still proves that another write occurred.
func handshakeSwap(ctx context.Context, ks KeyStore, id string, before, next KeyRecord, write handshakeWrite) (KeyRecord, bool, error) {
	next = nextKeyRecord(before, next)
	won, err := ks.CompareAndSwap(ctx, id, before.Version, next)
	next.Version = before.Version + 1
	if err == nil {
		return next, won, nil
	}
	now, loadErr := ks.Load(ctx, id)
	if loadErr != nil {
		return KeyRecord{}, false, errors.Join(err, loadErr)
	}
	if sameKeyRecord(now, next) {
		return now, true, nil
	}
	empty := KeyRecord{Version: now.Version}
	if (write == clearRetirement && !sameKeyRecord(now, before)) ||
		(write == publishKey && now.Version > before.Version && now.Version-before.Version > 1) ||
		(now.Version > before.Version && !sameKeyRecord(now, empty)) {
		return now, false, nil
	}
	return KeyRecord{}, false, err
}

func sameKeyRecord(a, b KeyRecord) bool {
	if a.Version != b.Version || a.Retiring != b.Retiring || a.RetiringRecovery != b.RetiringRecovery ||
		!slices.Equal(a.Consumed, b.Consumed) ||
		!sameStoredKey(a.Current, b.Current) || !sameStoredKey(a.Pending, b.Pending) {
		return false
	}
	if a.Rotation == nil || b.Rotation == nil {
		return a.Rotation == b.Rotation
	}
	return a.Rotation.ID == b.Rotation.ID && a.Rotation.Generation == b.Rotation.Generation &&
		a.Rotation.Expires.Equal(b.Rotation.Expires)
}

func sameStoredKey(a, b *StoredKey) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
