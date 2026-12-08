package auditlog

// cleat#4550: record_event details are sealed under the plugin key when the worker runs
// --encrypt-sensitive-payloads, the chain hashes the ciphertext, and GET /audit/events opens
// the envelope. These tests use a REAL engine.PayloadEncryption wrapped by
// engine.NewPluginPayloads, not a fake: the property is that the shipped cipher round-trips
// through the chain on every dialect.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func newTestPayloads(t *testing.T) plugin.Payloads {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	enc, err := engine.NewPayloadEncryption(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatalf("NewPayloadEncryption: %v", err)
	}
	return engine.NewPluginPayloads(enc)
}

// sealedPlugin returns a plugin over e's database with the given cipher and flag.
func sealedPlugin(e *chainEnv, pay plugin.Payloads, on bool) *Plugin {
	p := e.plugin()
	p.payloads = pay
	p.sealDetailsOn = on
	return p
}

// logCapture records slog output so a test can count messages.
type logCapture struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *logCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r)
	return nil
}
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) count(msg string) (n int, rows int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.recs {
		if r.Message == msg {
			n++
			r.Attrs(func(a slog.Attr) bool {
				if a.Key == "rows" {
					rows = a.Value.Int64()
				}
				return true
			})
		}
	}
	return n, rows
}

func (c *logCapture) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var b strings.Builder
	for _, r := range c.recs {
		b.WriteString(r.Message)
		r.Attrs(func(a slog.Attr) bool { b.WriteString(" " + a.Key + "=" + a.Value.String()); return true })
		b.WriteString("\n")
	}
	return b.String()
}

type sealedGot struct {
	ID             string         `json:"id"`
	Path           string         `json:"path"`
	Metadata       map[string]any `json:"metadata"`
	MetadataSealed bool           `json:"metadata_sealed"`
	raw            map[string]json.RawMessage
}

// getSealed reads GET /audit/events and keeps which keys the row carried, so a test can tell
// an absent metadata_sealed from a false one.
func getSealed(e *chainEnv, p *Plugin, tenant uuid.UUID, target string) []sealedGot {
	e.t.Helper()
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		e.t.Fatal(err)
	}
	req := httptest.NewRequest("GET", target, nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		e.t.Fatalf("%s: status %d: %s", target, rec.Code, rec.Body.String())
	}
	var rawRows []map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &rawRows); err != nil {
		e.t.Fatalf("%s: %v", target, err)
	}
	out := make([]sealedGot, 0, len(rawRows))
	for _, rr := range rawRows {
		b, _ := json.Marshal(rr)
		var g sealedGot
		if err := json.Unmarshal(b, &g); err != nil {
			e.t.Fatal(err)
		}
		g.raw = rr
		out = append(out, g)
	}
	return out
}

func storedMetadata(e *chainEnv, tenant uuid.UUID, path string) string {
	e.t.Helper()
	var md string
	e.scan(tenant, `SELECT metadata FROM audit_events WHERE tenant_id = $1 AND path = $2`,
		[]any{tenant.String(), path}, &md)
	return md
}

func TestRecordEventSealsDetailsWhenEncryptionIsOn(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		pay := newTestPayloads(t)
		p := sealedPlugin(e, pay, true)
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		details := `{"reason":"` + marker + `"}`

		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-seal", 0), RecordEventInput{
			EventType: "prior_auth.denied", Details: json.RawMessage(details),
		}); err != nil {
			t.Fatalf("recordEvent: %v", err)
		}
		md := storedMetadata(e, tenant, "prior_auth.denied")
		if strings.Contains(md, marker) {
			t.Fatalf("the stored metadata holds the plaintext marker: %s", md)
		}
		// Parse, never compare bytes: JSONB and MySQL JSON normalise key order and whitespace.
		var env map[string]string
		if err := json.Unmarshal([]byte(md), &env); err != nil {
			t.Fatalf("stored metadata is not an object of strings: %v: %s", err, md)
		}
		if len(env) != 2 || env[sealedDetailsKey] != sealedEnvelopeVersion || env[sealedCTKey] == "" {
			t.Fatalf("stored metadata is not the envelope: %s", md)
		}
		ct, err := base64.StdEncoding.DecodeString(env[sealedCTKey])
		if err != nil {
			t.Fatal(err)
		}
		plain, err := pay.Open(recordEventCallCtx(tenant, "wf-seal", 0), ct)
		if err != nil {
			t.Fatalf("Payloads.Open: %v", err)
		}
		if string(plain) != details {
			t.Fatalf("opened = %s, want %s", plain, details)
		}
		rep := verifyStream(t, e, p, tenant, streamDomain)
		if !rep.OK() || rep.Checked != 1 {
			t.Fatalf("verify: ok=%v checked=%d break=%+v", rep.OK(), rep.Checked, rep.Break)
		}

		// An explicit {} is the non-empty string "{}": it is sealed too.
		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-seal", 1), RecordEventInput{
			EventType: "prior_auth.empty", Details: json.RawMessage(`{}`),
		}); err != nil {
			t.Fatal(err)
		}
		if _, ok := parseSealedEnvelope([]byte(storedMetadata(e, tenant, "prior_auth.empty"))); !ok {
			t.Fatalf("an explicit {} was not sealed: %s", storedMetadata(e, tenant, "prior_auth.empty"))
		}
		// Omitted details hold nothing to protect and stay {}.
		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-seal", 2), RecordEventInput{EventType: "prior_auth.none"}); err != nil {
			t.Fatal(err)
		}
		if md := storedMetadata(e, tenant, "prior_auth.none"); strings.Contains(md, sealedDetailsKey) {
			t.Fatalf("omitted details were sealed: %s", md)
		}
	})
}

func TestRecordEventFailsClosedWhenSealingIsUnavailable(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		in := RecordEventInput{EventType: "prior_auth.denied", Details: json.RawMessage(`{"reason":"` + marker + `"}`)}
		count := func() int {
			var n int
			e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1`, []any{tenant.String()}, &n)
			return n
		}

		// A nil interface, and the shape the worker really has: a non-nil wrapper over a nil encryptor.
		for label, pay := range map[string]plugin.Payloads{"nil": nil, "wrapper over nil encryptor": engine.NewPluginPayloads(nil)} {
			p := sealedPlugin(e, pay, true)
			_, err := p.recordEvent(recordEventCallCtx(tenant, "wf-fc-"+label, 0), in)
			if err == nil {
				t.Fatalf("%s: recordEvent succeeded with no cipher", label)
			}
			if label == "nil" && !errors.Is(err, errSealUnavailable) {
				t.Errorf("%s: err = %v, want errSealUnavailable", label, err)
			}
			if n := count(); n != 0 {
				t.Fatalf("%s: %d rows were written", label, n)
			}
		}

		// A ctx with no tenant scoping: the seal refuses rather than sealing under no tenant.
		p := sealedPlugin(e, newTestPayloads(t), true)
		ctx := plugin.WithCallContext(context.Background(),
			&plugin.CallContext{TenantID: tenant.String(), WorkflowID: "wf", RunID: "wf", Step: 0})
		if _, err := p.recordEvent(ctx, in); err == nil {
			t.Fatal("recordEvent succeeded with no tenant in the context")
		}
		if n := count(); n != 0 {
			t.Fatalf("%d rows were written", n)
		}
	})
}

func TestRecordEventDoesNotSealWhenTheFlagIsOff(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := sealedPlugin(e, newTestPayloads(t), false) // a cipher is available (key file set) but the flag is off
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-off", 0), RecordEventInput{
			EventType: "e.off", Details: json.RawMessage(`{"reason":"` + marker + `"}`),
		}); err != nil {
			t.Fatal(err)
		}
		if md := storedMetadata(e, tenant, "e.off"); !strings.Contains(md, marker) {
			t.Fatalf("flag off: metadata = %s, want the plaintext", md)
		}
	})
}

func TestSealRecordDetailsRefusesAnotherTenant(t *testing.T) {
	p := &Plugin{payloads: newTestPayloads(t), sealDetailsOn: true}
	a, b := uuid.New(), uuid.New()
	ctx := plugin.ForTenant(context.Background(), a)
	if _, err := p.sealRecordDetails(ctx, b, "{}"); !errors.Is(err, errSealTenantMismatch) {
		t.Fatalf("A ctx, B tenant: err = %v, want errSealTenantMismatch", err)
	}
	env, err := p.sealRecordDetails(ctx, a, "{}")
	if err != nil {
		t.Fatalf("A/A: %v", err)
	}
	if _, ok := parseSealedEnvelope([]byte(env)); !ok {
		t.Fatalf("A/A did not return an envelope: %s", env)
	}
}

func TestInitTakesTheSealFlagFromTheEnvironment(t *testing.T) {
	pay := newTestPayloads(t)
	p := &Plugin{}
	if err := p.Init(context.Background(), &plugin.Environment{EncryptSensitivePayloads: true, Payloads: pay}); err != nil {
		t.Fatal(err)
	}
	if !p.sealDetailsOn || p.payloads != pay {
		t.Fatalf("sealDetailsOn=%v payloads set=%v", p.sealDetailsOn, p.payloads == pay)
	}
	q := &Plugin{}
	if err := q.Init(context.Background(), &plugin.Environment{Payloads: pay}); err != nil {
		t.Fatal(err)
	}
	if q.sealDetailsOn {
		t.Fatal("a Payloads with the flag unset turned the seal on")
	}
}

func TestASealedDetailIsReadableThroughTheEventsRoute(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := sealedPlugin(e, newTestPayloads(t), true)
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-route", 0), RecordEventInput{
			EventType: "e.route", Details: json.RawMessage(`{"reason":"` + marker + `"}`),
		}); err != nil {
			t.Fatal(err)
		}
		got := getSealed(e, p, tenant, "/audit/events?run_id=wf-route")
		if len(got) != 1 {
			t.Fatalf("got %d rows, want 1", len(got))
		}
		if got[0].Metadata["reason"] != marker {
			t.Fatalf("metadata = %v, want the original object", got[0].Metadata)
		}
		if _, present := got[0].raw["metadata_sealed"]; present {
			t.Fatal("an opened row carries metadata_sealed")
		}
	})
}

// The documented upgrade path: plaintext rows from before the flag, sealed rows after, and a
// reader that has the key but the flag OFF (a rollback of the flag). Open is attempted on any
// envelope whatever the flag says, and a plaintext row is never mistaken for a sealed one.
func TestTheEventsRouteReadsPlaintextAndSealedRowsInOnePage(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		pay := newTestPayloads(t)
		tenant := uuid.New()
		pm, sm := "plain-"+uuid.NewString(), "sealed-"+uuid.NewString()
		off, on := sealedPlugin(e, pay, false), sealedPlugin(e, pay, true)
		if _, err := off.recordEvent(recordEventCallCtx(tenant, "wf-mix", 0), RecordEventInput{
			EventType: "e.plain", Details: json.RawMessage(`{"reason":"` + pm + `"}`)}); err != nil {
			t.Fatal(err)
		}
		if _, err := on.recordEvent(recordEventCallCtx(tenant, "wf-mix", 1), RecordEventInput{
			EventType: "e.sealed", Details: json.RawMessage(`{"reason":"` + sm + `"}`)}); err != nil {
			t.Fatal(err)
		}
		capt := &logCapture{}
		reader := sealedPlugin(e, pay, false) // flag off, working cipher
		reader.logger = slog.New(capt)
		got := getSealed(e, reader, tenant, "/audit/events?run_id=wf-mix")
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2", len(got))
		}
		for _, g := range got {
			want := map[string]string{"e.plain": pm, "e.sealed": sm}[g.Path]
			if g.Metadata["reason"] != want {
				t.Errorf("%s: metadata = %v, want reason %q", g.Path, g.Metadata, want)
			}
			if _, present := g.raw["metadata_sealed"]; present {
				t.Errorf("%s: carries metadata_sealed", g.Path)
			}
		}
		if n, _ := capt.count("audit-log: sealed details could not be opened"); n != 0 {
			t.Errorf("%d unopened-warning records, want 0", n)
		}
	})
}

func TestASealedDetailWhoseKeyIsGoneIsReturnedMarked(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		w := sealedPlugin(e, newTestPayloads(t), true)
		for i := 0; i < 2; i++ {
			if _, err := w.recordEvent(recordEventCallCtx(tenant, "wf-gone", i), RecordEventInput{
				EventType: "e.gone", Details: json.RawMessage(`{"reason":"` + marker + `"}`)}); err != nil {
				t.Fatal(err)
			}
		}
		capt := &logCapture{}
		reader := sealedPlugin(e, newTestPayloads(t), true) // a different key
		reader.logger = slog.New(capt)
		got := getSealed(e, reader, tenant, "/audit/events?run_id=wf-gone")
		if len(got) != 2 {
			t.Fatalf("got %d rows, want 2", len(got))
		}
		for _, g := range got {
			if !g.MetadataSealed {
				t.Errorf("row %s is not marked metadata_sealed", g.ID)
			}
			if g.Metadata[sealedDetailsKey] != sealedEnvelopeVersion || g.Metadata[sealedCTKey] == nil {
				t.Errorf("row %s does not carry the envelope: %v", g.ID, g.Metadata)
			}
			if b, _ := json.Marshal(g.Metadata); strings.Contains(string(b), marker) {
				t.Errorf("row %s leaks the marker", g.ID)
			}
		}
		n, rows := capt.count("audit-log: sealed details could not be opened")
		if n != 1 || rows != 2 {
			t.Errorf("warning records = %d (rows=%d), want exactly 1 with rows=2", n, rows)
		}
		var ct string
		if v, ok := got[0].Metadata[sealedCTKey].(string); ok {
			ct = v
		}
		if ct != "" && strings.Contains(capt.all(), ct) {
			t.Error("a log record carries a ciphertext")
		}
	})
}

func TestOpenMetadataKeepsTheLenientLegacyRead(t *testing.T) {
	p := &Plugin{payloads: newTestPayloads(t)}
	ctx := plugin.ForTenant(context.Background(), uuid.New())
	for _, raw := range []string{`[1,2]`, `"x"`, `not json`} {
		obj, unopened := p.openMetadata(ctx, []byte(raw))
		if obj != nil || unopened {
			t.Errorf("%q: obj=%v unopened=%v, want nil,false", raw, obj, unopened)
		}
	}
	obj, unopened := p.openMetadata(ctx, []byte(`{}`))
	if obj == nil || len(obj) != 0 || unopened {
		t.Errorf("{}: obj=%v unopened=%v, want empty,false", obj, unopened)
	}
}

func TestRecordEventRefusesTheReservedDetailsKey(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		for _, on := range []bool{false, true} {
			p := sealedPlugin(e, newTestPayloads(t), on)
			tenant := uuid.New()
			for i, d := range []string{
				`{"cleat_sealed_details":"x","ct":"y"}`,
				`{"Cleat_Sealed_Details":"payload-v1","CT":"eA=="}`,
			} {
				_, err := p.recordEvent(recordEventCallCtx(tenant, "wf-res", i), RecordEventInput{
					EventType: "e.res", Details: json.RawMessage(d)})
				if !errors.Is(err, errReservedDetailsKey) {
					t.Errorf("flag=%v %s: err = %v, want errReservedDetailsKey", on, d, err)
				}
			}
			var n int
			e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1`, []any{tenant.String()}, &n)
			if n != 0 {
				t.Errorf("flag=%v: %d rows written", on, n)
			}
		}
	})
}

func TestParseSealedEnvelopeAcceptsOnlyTheExactShape(t *testing.T) {
	good := base64.StdEncoding.EncodeToString([]byte("ciphertext"))
	if ct, ok := parseSealedEnvelope([]byte(`{"cleat_sealed_details":"payload-v1","ct":"` + good + `"}`)); !ok || string(ct) != "ciphertext" {
		t.Fatalf("the exact envelope was not accepted: ok=%v ct=%q", ok, ct)
	}
	for label, raw := range map[string]string{
		"extra key":           `{"cleat_sealed_details":"payload-v1","ct":"` + good + `","x":"1"}`,
		"wrong version":       `{"cleat_sealed_details":"payload-v2","ct":"` + good + `"}`,
		"missing ct":          `{"cleat_sealed_details":"payload-v1"}`,
		"non-string ct":       `{"cleat_sealed_details":"payload-v1","ct":5}`,
		"bad base64":          `{"cleat_sealed_details":"payload-v1","ct":"!!!"}`,
		"empty ct":            `{"cleat_sealed_details":"payload-v1","ct":""}`,
		"case-variant keys":   `{"Cleat_Sealed_Details":"payload-v1","CT":"` + good + `"}`,
		"case-variant ct key": `{"cleat_sealed_details":"payload-v1","CT":"` + good + `"}`,
		"not an object":       `[1]`,
	} {
		if _, ok := parseSealedEnvelope([]byte(raw)); ok {
			t.Errorf("%s was accepted as an envelope: %s", label, raw)
		}
	}
}

func TestASealedDetailExportsAsCiphertextAndStillVerifies(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := sealedPlugin(e, newTestPayloads(t), true)
		tenant := uuid.New()
		marker := "denied-" + uuid.NewString()
		if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-exp", 0), RecordEventInput{
			EventType: "e.exp", Details: json.RawMessage(`{"reason":"` + marker + `"}`)}); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		err := ExportTenant(context.Background(), p.db, e.d.dialect, tenant, ExportOptions{Stream: streamDomain},
			func(line []byte) error { buf.Write(line); return nil })
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		if strings.Contains(buf.String(), marker) {
			t.Fatal("the export holds the plaintext marker")
		}
		found := false
		for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
			var rec struct {
				Path     string          `json:"path"`
				Metadata json.RawMessage `json:"metadata"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Path == "e.exp" {
				found = true
				if _, ok := parseSealedEnvelope(rec.Metadata); !ok {
					t.Errorf("exported metadata is not the envelope: %s", rec.Metadata)
				}
			}
		}
		if !found {
			t.Fatal("the row is not in the export")
		}
		if rep := verifyStream(t, e, p, tenant, streamDomain); !rep.OK() {
			t.Fatalf("verify: %+v", rep.Break)
		}
	})
}

func TestASealedRecordEventIsStillDedupedByStep(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := sealedPlugin(e, newTestPayloads(t), true)
		tenant := uuid.New()
		in := RecordEventInput{EventType: "e.dedup", Details: json.RawMessage(`{"reason":"x"}`)}
		for i := 0; i < 2; i++ {
			out, err := p.recordEvent(recordEventCallCtx(tenant, "wf-dd", 0), in)
			if err != nil || !out.Recorded {
				t.Fatalf("call %d: out=%+v err=%v", i, out, err)
			}
		}
		var n int
		e.scan(tenant, `SELECT COUNT(*) FROM audit_events WHERE tenant_id = $1`, []any{tenant.String()}, &n)
		if n != 1 {
			t.Fatalf("%d rows, want 1", n)
		}
	})
}
