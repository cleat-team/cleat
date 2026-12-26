package backendkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/cleat-team/cleat/plugin"
)

// legacyKeyHistoryPageSize mirrors auth.maxListedTenantKeys on the worker.
const legacyKeyHistoryPageSize = 200

// KeyGrant describes a key's optional act-on-behalf grant.
type KeyGrant struct {
	Issuer        string `json:"issuer"`
	Audience      string `json:"audience"`
	MaxAgeSeconds int64  `json:"max_age_seconds"`
}

// KeyInfo is tenant key metadata. Timestamps use the worker's wire format.
type KeyInfo struct {
	KeyID       string    `json:"key_id"`
	Description string    `json:"description"`
	CreatedAt   string    `json:"created_at"`
	Status      string    `json:"status"`
	ExpiresAt   *string   `json:"expires_at"`
	DisabledAt  *string   `json:"disabled_at"`
	Provisional bool      `json:"provisional"`
	ActOnBehalf *KeyGrant `json:"act_on_behalf"`
}

// KeyList reports the scope the worker served. Truncated indicates a
// legacy history page that reached the worker's page limit.
type KeyList struct {
	Keys      []KeyInfo `json:"keys"`
	LiveOnly  bool      `json:"live_only"`
	Truncated bool      `json:"-"`
}

// MintKeyRequest supplies optional attributes for a new tenant key.
type MintKeyRequest struct {
	Description string    `json:"description,omitempty"`
	ExpiresAt   string    `json:"expires_at,omitempty"`
	ActOnBehalf *KeyGrant `json:"act_on_behalf,omitempty"`
}

// RevokeKeyResult distinguishes a new revocation from a settled one.
type RevokeKeyResult struct {
	KeyID          string `json:"key_id"`
	Revoked        bool   `json:"revoked"`
	AlreadyRevoked bool   `json:"already_revoked"`
}

// ListKeys requests metadata with the client's tenant credential.
// A legacy worker may return a history page even when live is true.
func (c *Client) ListKeys(ctx context.Context, live bool) (KeyList, error) {
	path := "/api/keys"
	if live {
		path += "?live=true"
	}
	var list KeyList
	if err := c.keyJSON(ctx, http.MethodGet, path, nil, http.StatusOK, &list); err != nil {
		return KeyList{}, fmt.Errorf("backendkit: list keys: %w", err)
	}
	list.Truncated = !list.LiveOnly && len(list.Keys) >= legacyKeyHistoryPageSize
	return list, nil
}

// MintKey makes one mint request and returns the one-time credential
// separately from the metadata. A failed response can leave a minted key.
func (c *Client) MintKey(ctx context.Context, req MintKeyRequest) (KeyInfo, StoredKey, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return KeyInfo{}, StoredKey{}, fmt.Errorf("backendkit: encode mint request: %w", err)
	}
	var reply struct {
		Key struct {
			KeyInfo
			Secret string `json:"secret"`
		} `json:"key"`
	}
	if err := c.keyJSON(ctx, http.MethodPost, "/api/keys", bytes.NewReader(body), http.StatusCreated, &reply); err != nil {
		return KeyInfo{}, StoredKey{}, fmt.Errorf("backendkit: mint key: %w", err)
	}
	info := reply.Key.KeyInfo
	// Rotation uses Confirmed for a permanent, non-expiring credential.
	key := StoredKey{KeyID: info.KeyID, Secret: reply.Key.Secret, Confirmed: !info.Provisional && info.ExpiresAt == nil}
	if !usableKey(&key) {
		return KeyInfo{}, StoredKey{}, errors.New("backendkit: mint key: incomplete credential in success response")
	}
	return info, key, nil
}

// RevokeKey revokes one key using the client's tenant credential.
func (c *Client) RevokeKey(ctx context.Context, keyID string) (RevokeKeyResult, error) {
	var result RevokeKeyResult
	err := c.keyJSON(ctx, http.MethodDelete, "/api/keys/"+url.PathEscape(keyID), nil, http.StatusOK, &result)
	if err != nil {
		return RevokeKeyResult{}, fmt.Errorf("backendkit: revoke key: %w", err)
	}
	return result, nil
}

func (c *Client) keyJSON(ctx context.Context, method, path string, body io.Reader, want int, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	plugin.SetTraceparentFromContext(ctx, req)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		// A 307/308 must never replay a mint.
		req.GetBody = nil
	}
	resp, err := c.doRequest(req)
	if err != nil {
		switch upstreamStatus(err) {
		case http.StatusForbidden, http.StatusNotImplemented:
			return fmt.Errorf("%w: %w", ErrKeyManagementUnavailable, err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return &UpstreamStatusError{Status: resp.StatusCode}
	}
	decoder := json.NewDecoder(resp.Body)
	if decoder.Decode(out) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
		// A malformed mint response can contain the one-time secret.
		return errors.New("invalid key management response")
	}
	return nil
}

func keyConflictReason(err error) string {
	var status *UpstreamStatusError
	var reply struct {
		Reason string `json:"reason"`
	}
	if errors.As(err, &status) && status.Status == http.StatusConflict && json.Unmarshal(status.Body, &reply) == nil {
		return reply.Reason
	}
	return ""
}
