package backendkit

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// cleat#4552. GetWorkflowStateVersioned reads a run's published state with the version it was read at, and can ask the worker to wait for a version.
// What is pinned: the exact query the worker sees (a version of 0 is SENT, not dropped as "unset"), what comes back, and that each refusal is a sentinel a caller can branch on.
func TestGetWorkflowStateVersionedSendsTheWaitAndReturnsTheVersion(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"state":{"status":"in_review"},"state_version":4}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTPClient: srv.Client()}

	zero := int64(0)
	wait := 1500 * time.Millisecond
	for _, tc := range []struct {
		name  string
		opts  QueryStateOptions
		query string
	}{
		{"no options sends nothing", QueryStateOptions{}, ""},
		{"a version of 0 is sent", QueryStateOptions{MinStateVersion: &zero}, "min_state_version=0"},
		{"a version and a wait", QueryStateOptions{MinStateVersion: &zero, Wait: &wait}, "min_state_version=0&wait_ms=1500"},
		{"a wait without a version is not sent", QueryStateOptions{Wait: &wait}, ""},
	} {
		got, err := c.GetWorkflowStateVersioned(context.Background(), "wf-1", tc.opts)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if gotQuery != tc.query {
			t.Errorf("%s: the worker saw query %q, want %q", tc.name, gotQuery, tc.query)
		}
		if !got.HasVersion || got.StateVersion != 4 || got.State["status"] != "in_review" {
			t.Errorf("%s: got %+v, want version 4 and the published state", tc.name, got)
		}
	}
}

func TestAWorkerThatSendsNoVersionIsNotReadAsVersionZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"state":{"a":"b"}}`))
	}))
	defer srv.Close()
	got, err := (&Client{BaseURL: srv.URL, HTTPClient: srv.Client()}).GetWorkflowStateVersioned(context.Background(), "wf-1", QueryStateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.HasVersion {
		t.Errorf("an older worker sent no state_version and the client reports HasVersion with %d: absent is not 0", got.StateVersion)
	}
}

func TestTheRefusalsOfAVersionWaitAreSentinelsACallerCanBranchOn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		is     error
		isNot  error
	}{
		{"not reached", 409, `{"error":"x","detail":"state_version_not_reached","state_version":2}`, ErrStateVersionNotReached, ErrStateVersionUnreachable},
		{"unreachable", 409, `{"error":"x","detail":"state_version_unreachable","state_version":2}`, ErrStateVersionUnreachable, ErrStateVersionNotReached},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		min := int64(5)
		_, err := (&Client{BaseURL: srv.URL, HTTPClient: srv.Client()}).GetWorkflowStateVersioned(context.Background(), "wf-1", QueryStateOptions{MinStateVersion: &min})
		srv.Close()
		if !errors.Is(err, tc.is) {
			t.Errorf("%s: %v is not %v", tc.name, err, tc.is)
		}
		if errors.Is(err, tc.isNot) {
			t.Errorf("%s: %v is also %v: the two refusals must be told apart, one clears and one never does", tc.name, err, tc.isNot)
		}
		var up *UpstreamStatusError
		if !errors.As(err, &up) || up.Status != 409 {
			t.Errorf("%s: the status is not recoverable from %v", tc.name, err)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":"x","detail":"state_version_waiters_exceeded"}`))
	}))
	defer srv.Close()
	min := int64(5)
	_, err := (&Client{BaseURL: srv.URL, HTTPClient: srv.Client()}).GetWorkflowStateVersioned(context.Background(), "wf-1", QueryStateOptions{MinStateVersion: &min})
	var up *UpstreamStatusError
	if !errors.As(err, &up) || up.Status != 429 {
		t.Errorf("a 429 is %v, want an *UpstreamStatusError with Status 429", err)
	}
	if errors.Is(err, ErrStateVersionNotReached) || errors.Is(err, ErrStateVersionUnreachable) {
		t.Errorf("a 429 says nothing about the run, and was read as a refusal about its version: %v", err)
	}
}
