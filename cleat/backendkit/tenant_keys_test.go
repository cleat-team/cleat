package backendkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

func TestTenantKeyWire(t *testing.T) {
	const trace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	const credential = "one-time-test-value"
	ctx := plugin.WithInboundTraceparent(context.Background(), trace)
	outbound := regexp.MustCompile(`^00-4bf92f3577b34da6a3ce929d0e0e4736-[a-f0-9]{16}-01$`)
	client := &Client{BaseURL: "http://worker.test", APIKey: "tenant-test-value", HTTPClient: &http.Client{Transport: rotationTransport(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "Bearer tenant-test-value" || !outbound.MatchString(req.Header.Get("traceparent")) {
			t.Error("request lost tenant authentication or parent trace")
		}
		switch req.Method {
		case http.MethodGet:
			if req.URL.RequestURI() != "/api/keys?live=true" {
				t.Error("live list sent wrong path or query")
			}
			return rotationResponse(200, map[string]any{"live_only": true, "keys": []map[string]any{{"key_id": "key", "status": "active", "secret": credential}}})
		case http.MethodPost:
			body, err := io.ReadAll(req.Body)
			if err != nil || req.URL.RequestURI() != "/api/keys" || req.Header.Get("Content-Type") != "application/json" ||
				string(body) != `{"description":"example","act_on_behalf":{"issuer":"app","audience":"tenant","max_age_seconds":60}}` {
				t.Error("incorrect mint path, content type or optional attributes")
			}
			return rotationResponse(201, map[string]any{"key": map[string]any{"key_id": "key", "secret": credential, "status": "active"}})
		case http.MethodDelete:
			if req.URL.RequestURI() != "/api/keys/slash%2Fspaces%20%3F" {
				t.Error("revoke did not escape key ID, or sent a query")
			}
			return rotationResponse(200, map[string]any{"key_id": "key", "revoked": true, "already_revoked": true})
		}
		return rotationResponse(405, nil)
	})}}
	list, err := client.ListKeys(ctx, true)
	if err != nil || !list.LiveOnly || list.Truncated || len(list.Keys) != 1 || list.Keys[0].KeyID != "key" ||
		strings.Contains(fmt.Sprintf("%+v", list), credential) {
		t.Error("list did not decode a credential-free live page")
	}
	info, key, err := client.MintKey(ctx, MintKeyRequest{Description: "example", ActOnBehalf: &KeyGrant{Issuer: "app", Audience: "tenant", MaxAgeSeconds: 60}})
	if err != nil || info.Status != "active" || key.KeyID != "key" || key.Secret != credential || !key.Confirmed ||
		strings.Contains(fmt.Sprintf("%+v %#v %s", info, key, key), credential) {
		t.Error("mint did not decode or redact the one-time credential")
	}
	deleted, err := client.RevokeKey(ctx, "slash/spaces ?")
	if err != nil || deleted.KeyID != "key" || !deleted.Revoked || !deleted.AlreadyRevoked {
		t.Error("revoke did not decode the worker result")
	}
}

func TestTenantKeyHistoryThreshold(t *testing.T) {
	for _, tc := range []struct {
		count     int
		live      bool
		truncated bool
	}{{199, false, false}, {200, false, true}, {200, true, false}} {
		t.Run(fmt.Sprintf("%d/%t", tc.count, tc.live), func(t *testing.T) {
			client := &Client{BaseURL: "http://worker.test", HTTPClient: &http.Client{Transport: rotationTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.RequestURI() != "/api/keys" {
					t.Error("default list sent a query")
				}
				return rotationResponse(200, KeyList{Keys: make([]KeyInfo, tc.count), LiveOnly: tc.live})
			})}}
			page, err := client.ListKeys(context.Background(), false)
			if err != nil || page.Truncated != tc.truncated || page.LiveOnly != tc.live || len(page.Keys) != tc.count {
				t.Error("history page truncation or scope misclassified")
			}
		})
	}
}

func TestTenantKeyRefusalsAndMalformedSuccess(t *testing.T) {
	const credential = "sensitive-test-value"
	for _, tc := range []struct {
		name, method, body string
		status, wantStatus int
		reason             string
	}{
		{"forbidden", "GET", `{"error":"authenticate the worker"}`, 403, 403, ""},
		{"unimplemented", "POST", `{"error":"configure key management"}`, 501, 501, ""},
		{"cap", "POST", `{"reason":"key_limit"}`, 409, 409, "key_limit"},
		{"last", "DELETE", `{"reason":"last_key"}`, 409, 409, "last_key"},
		{"missing", "DELETE", `{}`, 404, 404, ""},
		{"wrong_mint_status", "POST", `{"key":{"key_id":"key","secret":"` + credential + `"}}`, 200, 200, ""},
		{"wrong_list_status", "GET", `{"keys":[]}`, 201, 201, ""},
		{"wrong_revoke_status", "DELETE", `{}`, 204, 204, ""},
		{"missing_id", "POST", `{"key":{"secret":"` + credential + `"}}`, 201, 0, ""},
		{"missing_secret", "POST", `{"key":{"key_id":"key"}}`, 201, 0, ""},
		{"malformed", "POST", `{"key":{"secret":"` + credential + `"`, 201, 0, ""},
		{"trailing_json", "POST", `{"key":{"key_id":"key","secret":"` + credential + `"}}{}`, 201, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &Client{BaseURL: "http://worker.test", HTTPClient: &http.Client{Transport: rotationTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					body, err := io.ReadAll(req.Body)
					if err != nil || string(body) != "{}" {
						t.Error("empty mint included optional attributes")
					}
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
			})}}
			ctx := context.Background()
			var err error
			switch tc.method {
			case "GET":
				_, err = client.ListKeys(ctx, false)
			case "POST":
				_, _, err = client.MintKey(ctx, MintKeyRequest{})
			case "DELETE":
				_, err = client.RevokeKey(ctx, "key")
			}
			if err == nil || strings.Contains(err.Error(), credential) || upstreamStatus(err) != tc.wantStatus ||
				keyConflictReason(err) != tc.reason {
				t.Fatal("incorrectly classified key error or exposed credential")
			}
			if tc.status == 403 || tc.status == 501 {
				if !errors.Is(err, ErrKeyManagementUnavailable) || !strings.Contains(err.Error(), tc.body) {
					t.Error("unavailable lost sentinel or worker message")
				}
			}
		})
	}
}

func TestTenantKeyMintDoesNotReplayRedirect(t *testing.T) {
	for _, code := range []int{307, 308} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				requests.Add(1)
				if req.URL.Path == "/api/keys" {
					http.Redirect(w, req, "/second-mint", code)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"key":{"key_id":"key","secret":"one-time-test-value"}}`)
			}))
			defer server.Close()
			client := &Client{BaseURL: server.URL, HTTPClient: server.Client()}
			_, _, err := client.MintKey(context.Background(), MintKeyRequest{})
			if upstreamStatus(err) != code || requests.Load() != 1 {
				t.Errorf("redirect status = %d, requests = %d, want %d and one request", upstreamStatus(err), requests.Load(), code)
			}
		})
	}
}
