package notifications

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// clew#1356 F-4: a delivery carries X-Webhook-Timestamp (Unix seconds of THIS attempt) and
// X-Webhook-Signature-V2, the HMAC-SHA256 of "<timestamp>" + "." + body, so a receiver can refuse
// a captured request replayed later. X-Webhook-Signature (V1) stays the HMAC of the body alone.

// assertSignedAttempt checks one received request against the wire contract and returns the
// timestamp it carried. body is the bytes the receiver read, never the payload the test sent:
// PostgreSQL's JSONB re-serialises a payload. The HMACs are recomputed here with crypto/hmac
// rather than through production code, so this does not agree with a bug it shares.
func assertSignedAttempt(t *testing.T, label, secret string, h http.Header, body []byte) int64 {
	t.Helper()
	tsHeader := h.Get("X-Webhook-Timestamp")
	n, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != tsHeader {
		t.Errorf("%s: X-Webhook-Timestamp=%q, want canonical decimal Unix seconds", label, tsHeader)
	}
	v2 := hmac.New(sha256.New, []byte(secret))
	v2.Write([]byte(tsHeader + "." + string(body)))
	if want := "sha256=" + hex.EncodeToString(v2.Sum(nil)); h.Get("X-Webhook-Signature-V2") != want {
		t.Errorf("%s: X-Webhook-Signature-V2=%q, want %q (HMAC over %q + \".\" + body)",
			label, h.Get("X-Webhook-Signature-V2"), want, tsHeader)
	}
	v1 := hmac.New(sha256.New, []byte(secret))
	v1.Write(body)
	if want := "sha256=" + hex.EncodeToString(v1.Sum(nil)); h.Get("X-Webhook-Signature") != want {
		t.Errorf("%s: X-Webhook-Signature=%q, want the HMAC of the body alone %q", label, h.Get("X-Webhook-Signature"), want)
	}
	return n
}

// setWebhookAttemptNow replaces the attempt clock for one test and restores it.
func setWebhookAttemptNow(t *testing.T, f func() time.Time) {
	t.Helper()
	prev := webhookAttemptNow
	webhookAttemptNow = f
	t.Cleanup(func() { webhookAttemptNow = prev })
}

type capturedRequest struct {
	header http.Header
	body   []byte
}

func TestADeliverySignsTheAttemptTimeWithTheBody(t *testing.T) {
	const secret = "attempt-time-secret"
	const payload = `{"n":1}`

	// run sends one pending delivery with the given payload through a real sweep and returns what
	// the receiver saw.
	setup := func(t *testing.T) (sweep func(payload string) capturedRequest) {
		p, store := setupTestPlugin(t)
		handler := buildHandler(t, p, store)
		var mu sync.Mutex
		var last capturedRequest
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			last = capturedRequest{header: r.Header.Clone(), body: b}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)
		id := createTestWebhook(t, handler, srv.URL, secret)
		return func(payload string) capturedRequest {
			t.Helper()
			past := time.Now().UTC().Add(-time.Hour)
			store.mu.Lock()
			store.deliveries = append(store.deliveries, &testDelivery{
				id: uuid.New(), webhookID: id, eventType: "test.event", payload: []byte(payload),
				status: "pending", nextAttemptAt: &past, createdAt: past,
			})
			store.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, succeeded, _, err := p.processDeliveries(ctx, ctx); err != nil || succeeded != 1 {
				t.Fatalf("processDeliveries: succeeded=%d err=%v", succeeded, err)
			}
			mu.Lock()
			defer mu.Unlock()
			return last
		}
	}

	t.Run("InjectedClock", func(t *testing.T) {
		sweep := setup(t)
		const t1 = int64(1_800_000_000)
		const t2 = t1 + 3600
		setWebhookAttemptNow(t, func() time.Time { return time.Unix(t1, 0) })
		first := sweep(payload)
		setWebhookAttemptNow(t, func() time.Time { return time.Unix(t2, 0) })
		second := sweep(payload)

		if !bytes.Equal(first.body, second.body) {
			t.Fatalf("UNMEASURED: the two sweeps sent different bodies %q and %q", first.body, second.body)
		}
		if got := assertSignedAttempt(t, "first", secret, first.header, first.body); got != t1 {
			t.Errorf("first attempt carried timestamp %d, want %d", got, t1)
		}
		if got := assertSignedAttempt(t, "second", secret, second.header, second.body); got != t2 {
			t.Errorf("second attempt carried timestamp %d, want %d", got, t2)
		}
		if first.header.Get("X-Webhook-Signature-V2") == second.header.Get("X-Webhook-Signature-V2") {
			t.Errorf("the same body at two times carried one V2 signature %q: the timestamp is not covered",
				first.header.Get("X-Webhook-Signature-V2"))
		}
		if first.header.Get("X-Webhook-Signature") != second.header.Get("X-Webhook-Signature") {
			t.Errorf("V1 changed with the time (%q vs %q); it must stay the HMAC of the body alone",
				first.header.Get("X-Webhook-Signature"), second.header.Get("X-Webhook-Signature"))
		}
	})

	t.Run("RealClock", func(t *testing.T) {
		sweep := setup(t)
		before := time.Now().Unix()
		got := sweep(payload)
		after := time.Now().Unix()
		ts := assertSignedAttempt(t, "real clock", secret, got.header, got.body)
		if ts < before || ts > after {
			t.Errorf("X-Webhook-Timestamp=%d, want within [%d, %d], the clock read before and after the sweep", ts, before, after)
		}
	})
}
