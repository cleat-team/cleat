package main

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4136. A signal sent from inside a workflow is keyed "wfsend\x00<run>\x00<step>..." (engine.signalSendKey), and the HTTP signal endpoint's key is the
// raw Idempotency-Key header. The two share idempotency_keys, so the in-workflow keys stay out of an HTTP caller's reach only if a header value cannot carry a
// NUL. Go's HTTP server is what refuses one; this measures that on the worker's own handler over a real connection, because a handler called directly with a
// header map (httptest.NewRequest) never goes through the server's header validation and would pass whatever the server did.

type countingReceiptStore struct {
	*receiptStore
	calls int
}

func (c *countingReceiptStore) DeliverSignalReceipt(ctx context.Context, wf, name, payload, key string) (engine.SignalReceipt, error) {
	c.calls++
	return c.receiptStore.DeliverSignalReceipt(ctx, wf, name, payload, key)
}

func TestAnIdempotencyKeyWithANulNeverReachesTheSignalStore(t *testing.T) {
	post := func(t *testing.T, srv *httptest.Server, keyValue string) string {
		t.Helper()
		conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 5*time.Second)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		body := `{"signal_name":"approve","payload":"{}"}`
		fmt.Fprintf(conn, "POST /api/workflows/wf-old/signal HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: %d\r\nIdempotency-Key: %s\r\nConnection: close\r\n\r\n%s", len(body), keyValue, body)
		status, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			t.Fatalf("read the status line: %v", err)
		}
		return strings.TrimSpace(status)
	}

	for _, c := range []struct {
		name, key  string
		wantStatus string
		wantCalls  int
	}{
		// The known-positive: the same request with an ordinary key reaches the store, so a 400 below is the NUL's doing and not the harness's.
		{"CONTROL: an ordinary key is delivered", "key-1", "HTTP/1.1 200 OK", 1},
		{"a key holding a NUL is refused by the server", "a\x00b", "HTTP/1.1 400 Bad Request", 0},
		{"a key that starts the in-workflow namespace is refused too", "wfsend\x00run-1\x002\x00", "HTTP/1.1 400 Bad Request", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := &countingReceiptStore{receiptStore: &receiptStore{mockStore: &mockStore{}, receipt: engine.SignalReceipt{DeliveredTo: "wf-old"}}}
			api := &apiServer{store: store, worker: newTestWorker(store.mockStore), maxBodySize: 1 << 20, factory: &fakeStoreFactory{fallback: store}}
			srv := httptest.NewServer(http.HandlerFunc(api.handleWorkflows))
			defer srv.Close()
			if got := post(t, srv, c.key); got != c.wantStatus {
				t.Fatalf("status line %q, want %q", got, c.wantStatus)
			}
			if store.calls != c.wantCalls {
				t.Fatalf("the signal store was asked to deliver %d time(s), want %d: a header value with a NUL must never reach it", store.calls, c.wantCalls)
			}
		})
	}
}
