package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cleat-team/cleat/plugin"
)

const tenantProvisionRoute = "/api/admin/tenants"
const tenantReplyLimit = 1 << 20

type tenantProvisionClient struct {
	base *url.URL
	key  string
	http *http.Client
}

func newTenantProvisionClient(rawURL string) (*tenantProvisionClient, error) {
	rawURL = strings.TrimSpace(rawURL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("worker URL must be an absolute HTTP or HTTPS URL with a host")
	}
	if u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(rawURL, "#") {
		return nil, errors.New("worker URL must not contain userinfo, a query, or a fragment")
	}
	key := os.Getenv("CLEAT_API_KEY")
	if path := os.Getenv("CLEAT_API_KEY_FILE"); path != "" {
		b, err := readTenantOperatorCredential(path)
		if err != nil {
			return nil, errors.New("could not read CLEAT_API_KEY_FILE")
		}
		key = string(b)
	}
	key = strings.TrimSpace(key)
	// Match net/http's rejection of control bytes in header values.
	if key == "" || strings.IndexFunc(key, func(r rune) bool {
		return (r < ' ' && r != '\t') || r == 0x7f
	}) >= 0 {
		return nil, errors.New("set CLEAT_API_KEY_FILE or CLEAT_API_KEY to a valid operator credential")
	}
	return &tenantProvisionClient{
		base: u,
		key:  key,
		http: &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func readTenantOperatorCredential(path string) ([]byte, error) {
	// Resolve configured symlinks, including mounted secrets, before confining
	// the read to the resolved directory.
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(target))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Base(target))
}

func (c *tenantProvisionClient) post(ctx context.Context, route string, payload any) (int, []byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, errors.New("could not encode the worker request")
	}
	endpoint := c.base.Scheme + "://" + c.base.Host + strings.TrimRight(c.base.EscapedPath(), "/") + route
	//nolint:gosec // G704: the endpoint is the worker URL the operator named (--worker-url or CLEAT_URL), validated in newTenantProvisionClient to an absolute http(s) URL with a host, no userinfo, query or fragment; posting to it is the verb's purpose.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return 0, nil, errors.New("could not construct the worker request")
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	plugin.SetTraceparentFromContext(ctx, req)
	//nolint:gosec // G704: the same operator-named worker URL as the request built above; redirects are refused by the client.
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, errors.New("worker request failed")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, tenantReplyLimit+1))
	if err != nil || len(body) > tenantReplyLimit {
		return resp.StatusCode, nil, errors.New("could not read a bounded worker reply")
	}
	return resp.StatusCode, body, nil
}

// Worker error text can contain arbitrary response data. Only emit local
// messages selected by status and the route's known error codes.
func tenantRefusal(status int, body []byte, confirm bool) string {
	var reply struct {
		Reason string `json:"reason"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(body, &reply) == nil && status == http.StatusConflict {
		if confirm && reply.Reason == "no_provisional_key" {
			return "this key was replaced or lapsed; provision again with a free --key-out"
		}
		if !confirm {
			if strings.HasPrefix(reply.Error, "refusing to create a tenant: this worker connects as ") {
				return "the worker refused to create a tenant because its connection bypasses row-level security"
			}
			switch reply.Reason {
			case "name_taken":
				return "name_taken: the tenant name is already in use"
			case "tenant_differs":
				return "tenant_differs: the existing tenant has a different name or organization"
			case "tenant_exists":
				return "tenant_exists: the tenant already exists"
			case "tenant_id_dropped":
				return "tenant_id_dropped: this tenant ID was dropped and cannot be reused"
			}
		}
	}
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "the worker refused the operator credential or its access to this route"
	case http.StatusNotFound:
		if !confirm && reply.Error == "org not found" {
			return "organization not found"
		}
	case http.StatusNotImplemented:
		return "tenant provisioning is unavailable on this worker"
	}
	if reason := http.StatusText(status); reason != "" {
		return reason
	}
	return "unexpected HTTP status"
}
