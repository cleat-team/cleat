package main

// The held-after-authentication harness (cleat#3552 S5e). It answers one question for the guarded routes: what
// does a request that AUTHENTICATED as incarnation I1 do when the tenant is dropped and recreated as I2 before
// the handler runs?
//
// It holds a request after the auth chain has resolved the key and before the handler runs, by handing
// composeAuthChain an `inner` that signals, blocks, and then calls the real router. It adds no hook to the
// serving path: composeAuthChain is the function main.go calls, and its inner handler is a parameter already.
//
// A request is held only when it carries the harness's header, so a probe sent through the same chain while
// another request is held is not held. S5e-2 and S5e-3 reuse this for the guarded schedule routes and
// cancel-guarded; the router they pass is whatever serves the route (the core mux, or a mux that also serves
// the plugin's).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
)

// heldHeader marks the requests the harness holds.
const heldHeader = "X-Cleat-Test-Hold"

// heldSeen is what the inner handler saw on the context of a held request: the state the auth chain left for
// the handler, before the handler ran.
type heldSeen struct {
	Incarnation    int64
	HasIncarnation bool
}

type heldChain struct {
	Handler http.Handler

	t       *testing.T
	release chan struct{}
	once    sync.Once
}

// newHeldChain composes the real auth chain around an inner that holds marked requests, then serves router.
// router is any http.Handler; mux is the mux the chain matches public patterns against (the one the router
// serves from), exactly as composeAuthChain takes it. The hold is released at cleanup if the test did not.
func newHeldChain(t *testing.T, router http.Handler, mux *http.ServeMux, c authChain) *heldChain {
	t.Helper()
	h := &heldChain{t: t, release: make(chan struct{})}
	t.Cleanup(h.Release)
	h.Handler = composeAuthChain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(heldHeader) == "" {
			router.ServeHTTP(w, r)
			return
		}
		seen := heldSeen{}
		seen.Incarnation, seen.HasIncarnation = auth.TenantIncarnationFromContext(r.Context())
		if c, ok := r.Context().Value(heldResolvedKey{}).(chan heldSeen); ok {
			c <- seen
		}
		select {
		case <-h.release:
		case <-r.Context().Done():
			return
		}
		router.ServeHTTP(w, r)
	}), mux, c)
	return h
}

// Release lets every held request through. Safe to call twice.
func (h *heldChain) Release() { h.once.Do(func() { close(h.release) }) }

type heldResolvedKey struct{}

// heldRequest is one request that has been sent through a heldChain.
type heldRequest struct {
	t    *testing.T
	done chan struct{}
	rec  *httptest.ResponseRecorder
	Seen heldSeen
}

// Hold sends req through the chain and returns once the chain has authenticated it and the inner handler is
// holding it. The wait is bounded by the test's own deadline, and by 30 seconds: a chosen hang bound that
// decides no assertion, so a request that never reaches the inner handler fails the test instead of hanging
// it. The request has NOT been answered when Hold returns; NoReplyYet checks that.
func (h *heldChain) Hold(req *http.Request) *heldRequest {
	h.t.Helper()
	req.Header.Set(heldHeader, "1")
	resolved := make(chan heldSeen, 1)
	req = req.WithContext(context.WithValue(req.Context(), heldResolvedKey{}, resolved))
	r := &heldRequest{t: h.t, done: make(chan struct{}), rec: httptest.NewRecorder()}
	go func() {
		defer close(r.done)
		h.Handler.ServeHTTP(r.rec, req)
	}()
	bound := 30 * time.Second
	if d, ok := h.t.Deadline(); ok {
		if left := time.Until(d); left < bound {
			bound = left
		}
	}
	select {
	case r.Seen = <-resolved:
	case <-r.done:
		h.t.Fatalf("UNMEASURED: the request was answered %d before it reached the inner handler, so it was never held: %s", r.rec.Code, r.rec.Body.String())
	case <-time.After(bound):
		h.t.Fatalf("UNMEASURED: the request did not reach the inner handler within %v", bound)
	}
	return r
}

// NoReplyYet fails the test when the held request has already been answered.
func (r *heldRequest) NoReplyYet() {
	r.t.Helper()
	select {
	case <-r.done:
		r.t.Fatalf("the held request was answered before release: %d %s", r.rec.Code, r.rec.Body.String())
	default:
	}
}

// Wait returns the reply once the request has been answered, bounded as Hold is.
func (r *heldRequest) Wait() *httptest.ResponseRecorder {
	r.t.Helper()
	bound := 30 * time.Second
	if d, ok := r.t.Deadline(); ok {
		if left := time.Until(d); left < bound {
			bound = left
		}
	}
	select {
	case <-r.done:
	case <-time.After(bound):
		r.t.Fatalf("UNMEASURED: the held request was not answered within %v of its release", bound)
	}
	return r.rec
}
