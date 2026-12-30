package schedulecoverage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Client retry policy. All three are chosen bounds, not measurements.
const (
	// defaultRequestTimeout is the budget before the per-target allowance below.
	defaultRequestTimeout = 10 * time.Second
	defaultInitialBackoff = 250 * time.Millisecond
	defaultMaxBackoff     = 5 * time.Second
)

// TerminalError is a refusal that retrying cannot fix: the worker must exit.
type TerminalError struct {
	Status int
	Reason string
}

func (e *TerminalError) Error() string {
	if e.Status == 0 {
		return "coverage enrollment refused: " + e.Reason
	}
	return fmt.Sprintf("coverage enrollment refused with HTTP %d: %s", e.Status, e.Reason)
}

// TimeoutError means the controller never answered "committed" in time.
type TimeoutError struct{ Pending []string }

func (e *TimeoutError) Error() string {
	return "coverage enrollment did not complete before the deadline; marks still pending for: " + strings.Join(e.Pending, ", ")
}

// Client is the worker's enrollment client.
type Client struct {
	endpoint       string
	token          string
	http           *http.Client
	requestTimeout time.Duration
	// perTarget is added to requestTimeout once per engine alias named in a request,
	// because the controller writes the marks one after another and each may take up to
	// DefaultMarkTimeout; a fixed budget would cancel a sharded request of three or more
	// targets before its last mark whenever the marks are slow but succeed.
	perTarget      time.Duration
	initialBackoff time.Duration
	maxBackoff     time.Duration
}

// NewClient validates the controller URL. It refuses plaintext to a non-loopback host,
// because the bearer would cross the network in clear. Its errors never echo the URL
// (it may carry userinfo) or the token.
func NewClient(rawURL, token string) (*Client, error) {
	if token == "" {
		return nil, errors.New("the enrollment token is empty")
	}
	u, err := controllerURL(rawURL)
	if err != nil {
		return nil, err
	}
	u.Path, u.RawQuery, u.Fragment = strings.TrimRight(u.Path, "/")+EnrollPath, "", ""
	return &Client{
		endpoint: u.String(), token: token,
		http:           &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		requestTimeout: defaultRequestTimeout, perTarget: DefaultMarkTimeout, initialBackoff: defaultInitialBackoff, maxBackoff: defaultMaxBackoff,
	}, nil
}

// controllerURL validates the controller URL for both clients. Its errors never echo the
// URL (it may carry userinfo).
func controllerURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil, errors.New("the coverage controller URL is not a valid URL")
	}
	if u.User != nil {
		return nil, errors.New("the coverage controller URL must not carry credentials")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return nil, errors.New("the coverage controller URL is plaintext http to a non-loopback host: use https, or front the controller with a TLS terminator")
		}
	default:
		return nil, errors.New("the coverage controller URL scheme must be http or https")
	}
	return u, nil
}

func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// retriable statuses: the controller or a proxy in front of it is momentarily unable.
func retriable(status int) bool {
	return status == http.StatusServiceUnavailable || status == http.StatusBadGateway || status == http.StatusGatewayTimeout
}

// Enroll sends one request. It returns the response, the HTTP status (0 on a network
// error) and an error only for a failure to get an answer.
func (c *Client) Enroll(ctx context.Context, req EnrollRequest) (EnrollResponse, int, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return EnrollResponse{}, 0, err
	}
	rctx, cancel := context.WithTimeout(ctx, c.requestTimeout+time.Duration(len(req.EngineAliases))*c.perTarget)
	defer cancel()
	hreq, err := http.NewRequestWithContext(rctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return EnrollResponse{}, 0, errors.New("could not build the enrollment request")
	}
	hreq.Header.Set("Authorization", "Bearer "+c.token)
	hreq.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(hreq)
	if err != nil {
		// A *url.Error carries the URL; report only that the call failed.
		return EnrollResponse{}, 0, errors.New("the coverage controller could not be reached")
	}
	defer resp.Body.Close()
	var out EnrollResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	return out, resp.StatusCode, nil
}

// EnrollUntilCommitted retries until the controller answers "committed" for every
// requested alias. 503, 502, 504 and network errors retry with backoff until the
// deadline (then *TimeoutError). Every other status is terminal (*TerminalError): a
// supervisor restart is a new boot, and that is the place to retry a refusal. The
// returned response is the committed one.
func (c *Client) EnrollUntilCommitted(ctx context.Context, req EnrollRequest, timeout time.Duration, logf func(msg string, args ...any)) (EnrollResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	backoff := c.initialBackoff
	var pending []string
	for attempt := 1; ; attempt++ {
		resp, status, err := c.Enroll(ctx, req)
		switch {
		case err == nil && status == http.StatusOK:
			if err := checkCommitted(req, resp); err != nil {
				return resp, &TerminalError{Status: status, Reason: err.Error()}
			}
			return resp, nil
		case err == nil && !retriable(status):
			reason := resp.Reason
			if reason == "" {
				reason = http.StatusText(status)
			}
			return resp, &TerminalError{Status: status, Reason: reason}
		}
		pending = pendingAliases(req, resp)
		if logf != nil {
			logf("coverage enrollment not complete; retrying", "kind", req.Kind, "attempt", attempt, "http_status", status, "pending", pending)
		}
		select {
		case <-ctx.Done():
			return resp, &TimeoutError{Pending: pending}
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, c.maxBackoff)
	}
}

func checkCommitted(req EnrollRequest, resp EnrollResponse) error {
	if resp.Status != StatusCommitted {
		return fmt.Errorf("HTTP 200 carried status %q, not %q", resp.Status, StatusCommitted)
	}
	got := map[string]bool{}
	for _, m := range resp.Marks {
		if m.Committed {
			got[m.Alias] = true
		}
	}
	for _, a := range req.EngineAliases {
		if !got[a] {
			return fmt.Errorf("the response does not show a committed mark for alias %q", truncate(a))
		}
	}
	if _, err := uuid.Parse(resp.EventID); err != nil {
		return errors.New("the response carries no valid event_id")
	}
	return nil
}

func pendingAliases(req EnrollRequest, resp EnrollResponse) []string {
	done := map[string]bool{}
	for _, m := range resp.Marks {
		if m.Committed {
			done[m.Alias] = true
		}
	}
	var out []string
	for _, a := range req.EngineAliases {
		if !done[a] {
			out = append(out, a)
		}
	}
	return out
}
