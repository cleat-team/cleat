package schedulecoverage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// defaultAdmissionTimeout bounds one admission call. It is a chosen bound, not a
// measurement: one attempt, no retry, because a covered request that cannot be admitted in
// this time is withheld, which is the safe answer.
const defaultAdmissionTimeout = 3 * time.Second

// AdmissionGrant is what Admit returns: the opaque handle and the four ids the controller
// bound it to. Redeem sends both back, and the controller refuses a tuple that is not the
// handle's own.
type AdmissionGrant struct {
	ID     string
	Permit Permit
}

// AdmissionRefusedError is a refusal the controller answered (HTTP status and code).
type AdmissionRefusedError struct {
	Status int
	Code   string
}

func (e *AdmissionRefusedError) Error() string {
	if e.Code == "" {
		return fmt.Sprintf("coverage admission refused with HTTP %d", e.Status)
	}
	return fmt.Sprintf("coverage admission refused with HTTP %d (%s)", e.Status, e.Code)
}

// AdmissionClient is the worker's admit, redeem and release client. It presents the
// per-lineage ADMISSION token, never the enrollment token: the two credentials open
// different routes and are refused when equal.
type AdmissionClient struct {
	base    string
	token   string
	http    *http.Client
	timeout time.Duration
}

// NewAdmissionClient validates the controller URL as NewClient does (plaintext only to
// loopback). Its errors never echo the URL or the token.
func NewAdmissionClient(rawURL, token string) (*AdmissionClient, error) {
	if token == "" {
		return nil, errors.New("the admission token is empty")
	}
	u, err := controllerURL(rawURL)
	if err != nil {
		return nil, err
	}
	u.Path, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/"), "", ""
	return &AdmissionClient{base: u.String(), token: token, timeout: defaultAdmissionTimeout,
		http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// call sends one request. It returns the decoded body and status, or an error only when
// no answer was obtained.
func (c *AdmissionClient) call(ctx context.Context, path string, body any) (AdmissionResponse, int, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return AdmissionResponse{}, 0, errors.New("could not build the admission request")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return AdmissionResponse{}, 0, errors.New("could not build the admission request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// A *url.Error carries the URL; report only that the call failed.
		return AdmissionResponse{}, 0, errors.New("the coverage controller could not be reached")
	}
	defer resp.Body.Close()
	var out AdmissionResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return out, resp.StatusCode, nil
}

func (c *AdmissionClient) refusal(resp AdmissionResponse, status int) error {
	return &AdmissionRefusedError{Status: status, Code: resp.Code}
}

// Admit asks to be admitted under the lineage the alias names.
func (c *AdmissionClient) Admit(ctx context.Context, alias string) (AdmissionGrant, error) {
	resp, status, err := c.call(ctx, AdmissionsPath, AdmitRequest{Alias: alias})
	if err != nil {
		return AdmissionGrant{}, err
	}
	if status != http.StatusOK || resp.Status != "ok" {
		return AdmissionGrant{}, c.refusal(resp, status)
	}
	if resp.AdmissionID == "" || resp.Permit == nil {
		return AdmissionGrant{}, errors.New("the coverage controller's admission answer is incomplete")
	}
	var ids [4]uuid.UUID
	for i, s := range []string{resp.Permit.DeploymentID, resp.Permit.LineageID, resp.Permit.IncarnationID, resp.Permit.GenerationID} {
		id, perr := uuid.Parse(s)
		if perr != nil || id == uuid.Nil {
			return AdmissionGrant{}, errors.New("the coverage controller's admission answer carries an id that is not a UUID")
		}
		ids[i] = id
	}
	return AdmissionGrant{ID: resp.AdmissionID, Permit: Permit{Deployment: ids[0], Lineage: ids[1], Incarnation: ids[2], Generation: ids[3]}}, nil
}

// Redeem asks the controller whether the grant is still the lineage's live generation.
// nil means yes; *AdmissionRefusedError means the controller said no.
func (c *AdmissionClient) Redeem(ctx context.Context, g AdmissionGrant) error {
	resp, status, err := c.call(ctx, RedeemPath, AdmissionRequest{AdmissionID: g.ID, Permit: *permitBody(g.Permit)})
	if err != nil {
		return err
	}
	if status != http.StatusOK || resp.Status != "ok" {
		return c.refusal(resp, status)
	}
	return nil
}

// Release ends the grant. It is idempotent on the controller; a refusal is an error.
func (c *AdmissionClient) Release(ctx context.Context, g AdmissionGrant) error {
	resp, status, err := c.call(ctx, ReleasePath, ReleaseRequest{AdmissionID: g.ID})
	if err != nil {
		return err
	}
	if status != http.StatusOK || resp.Status != "ok" {
		return c.refusal(resp, status)
	}
	return nil
}
