package auditlog

// S2 (cleat#4543): GET /audit/verify walks both chains, each reported separately and each
// checked against its own retention window. Before S2 the endpoint verified the access
// chain only; a domain chain beside it was invisible.

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

type verifyChainView struct {
	Stream  string      `json:"stream"`
	Checked int64       `json:"checked"`
	Break   *ChainBreak `json:"break"`
}

type verifyBothView struct {
	OK     bool                       `json:"ok"`
	Chains map[string]verifyChainView `json:"chains"`
}

type verifyOneView struct {
	OK      bool        `json:"ok"`
	Stream  string      `json:"stream"`
	Checked int64       `json:"checked"`
	Break   *ChainBreak `json:"break"`
}

// TestBothChainsVerifyIndependentlyWithInterleavedAppends is TASK's test (h): two chains
// appended in alternation each verify alone, the single-stream arm answers the old shape
// plus its stream, and an edit in one chain breaks only that chain's report.
func TestBothChainsVerifyIndependentlyWithInterleavedAppends(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)
		// Different counts on purpose: a swapped stream argument cannot pass as the other.
		for i := 0; i < 5; i++ {
			if i < 3 {
				appendStream(t, p, tenant, streamAccess, now.Add(time.Duration(i)*time.Second))
			}
			appendStream(t, p, tenant, streamDomain, now.Add(time.Duration(i)*time.Second))
		}

		code, body := e.get(p, tenant, "/audit/verify")
		var both verifyBothView
		if err := json.Unmarshal([]byte(body), &both); err != nil || code != 200 {
			t.Fatalf("GET /audit/verify: %d %s (%v)", code, body, err)
		}
		if !both.OK {
			t.Errorf("both untouched chains: ok false (%s)", body)
		}
		if got := both.Chains[streamAccess]; got.Checked != 3 || got.Stream != streamAccess || got.Break != nil {
			t.Errorf("the access report: %+v, want 3 checked, stream access, no break", got)
		}
		if got := both.Chains[streamDomain]; got.Checked != 5 || got.Stream != streamDomain || got.Break != nil {
			t.Errorf("the domain report: %+v, want 5 checked, stream domain, no break", got)
		}

		// The single-stream arm is measured positively: the old shape, plus its stream.
		for _, c := range []struct {
			stream string
			want   int64
		}{{streamDomain, 5}, {streamAccess, 3}} {
			code, body := e.get(p, tenant, "/audit/verify?stream="+c.stream)
			var one verifyOneView
			if err := json.Unmarshal([]byte(body), &one); err != nil || code != 200 {
				t.Fatalf("GET /audit/verify?stream=%s: %d %s (%v)", c.stream, code, body, err)
			}
			if !one.OK || one.Checked != c.want || one.Stream != c.stream {
				t.Errorf("?stream=%s: %+v, want ok, %d checked, stream %s", c.stream, one, c.want, c.stream)
			}
		}

		// Tamper with ONE domain row. seq 2 exists in both chains, so the stream predicate
		// is what keeps the access chain untouched.
		e.mustChange(tenant, `UPDATE audit_events SET path = '/edited' WHERE tenant_id = $1 AND seq = 2 AND stream = 'domain'`, tenant.String())

		code, body = e.get(p, tenant, "/audit/verify")
		both = verifyBothView{}
		if err := json.Unmarshal([]byte(body), &both); err != nil || code != 200 {
			t.Fatalf("GET /audit/verify after the edit: %d %s (%v)", code, body, err)
		}
		if both.OK {
			t.Errorf("an edited domain row: ok true (%s)", body)
		}
		if got := both.Chains[streamDomain]; got.Break == nil || got.Break.Kind != BreakEdited || got.Break.Seq != 2 {
			t.Errorf("the domain report after the edit: %+v, want a break %q at seq 2", got, BreakEdited)
		}
		if got := both.Chains[streamAccess]; got.Break != nil {
			t.Errorf("the access report after a domain edit: break %+v, want none", got.Break)
		}
	})
}

// TestVerifyWithNoParameterReportsTheDomainChain is TASK's test (i): with no parameter the
// endpoint verifies the domain chain too, not the access chain alone.
func TestVerifyWithNoParameterReportsTheDomainChain(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)
		for i := 0; i < 4; i++ {
			appendStream(t, p, tenant, streamDomain, now.Add(time.Duration(i)*time.Second))
		}

		code, body := e.get(p, tenant, "/audit/verify")
		var both verifyBothView
		if err := json.Unmarshal([]byte(body), &both); err != nil || code != 200 {
			t.Fatalf("GET /audit/verify: %d %s (%v)", code, body, err)
		}
		if !both.OK {
			t.Errorf("four intact domain rows and no access rows: ok false (%s)", body)
		}
		if got := both.Chains[streamDomain]; got.Checked != 4 || got.Stream != streamDomain {
			t.Errorf("the domain report: %+v, want 4 checked and stream domain", got)
		}
		if got := both.Chains[streamAccess]; got.Checked != 0 || got.Break != nil {
			t.Errorf("the empty access report: %+v, want 0 checked and no break", got)
		}
	})
}

// TestVerifyWithNoParameterIsCleanForBothChainsAfterRealTraffic is TASK's test (f): after
// interleaved HTTP rows, record_event rows and one pre-split access row for one tenant,
// GET /audit/verify with no parameter is clean on both chains -- and both counts are the
// counts, not merely "not zero". The three record_event calls carry distinct steps: one
// shared step would collapse them to a single domain row through the default dedup, and the
// domain count would fail for a reason unrelated to this change.
func TestVerifyWithNoParameterIsCleanForBothChainsAfterRealTraffic(t *testing.T) {
	forEachChainDialect(t, func(t *testing.T, e *chainEnv) {
		p := e.plugin()
		tenant := uuid.New()
		now := time.Now().UTC().Truncate(time.Microsecond)

		for i := 0; i < 3; i++ {
			if err := p.appendEvent(queuedAuditEvent{
				tenantID: tenant, userID: "user-1", method: "GET",
				path: fmt.Sprintf("/api/%d", i), statusCode: 200, ts: now.Add(time.Duration(i) * time.Second),
			}, false); err != nil {
				t.Fatalf("appendEvent %d: %v", i, err)
			}
			if _, err := p.recordEvent(recordEventCallCtx(tenant, "wf-verify", i),
				RecordEventInput{EventType: fmt.Sprintf("tenant.event%d", i)}); err != nil {
				t.Fatalf("recordEvent %d: %v", i, err)
			}
		}
		// A pre-split workflow row: it lives in the access chain and is counted there.
		workflowRow(e, p, tenant, "run-pre", "pre-split")

		code, body := e.get(p, tenant, "/audit/verify")
		var both verifyBothView
		if err := json.Unmarshal([]byte(body), &both); err != nil || code != 200 {
			t.Fatalf("GET /audit/verify: %d %s (%v)", code, body, err)
		}
		if !both.OK {
			t.Errorf("both chains after real traffic: ok false (%s)", body)
		}
		if got := both.Chains[streamAccess]; got.Checked != 4 || got.Stream != streamAccess || got.Break != nil {
			t.Errorf("the access report: %+v, want 4 checked (three HTTP + the pre-split row), stream access, no break", got)
		}
		if got := both.Chains[streamDomain]; got.Checked != 3 || got.Stream != streamDomain || got.Break != nil {
			t.Errorf("the domain report: %+v, want 3 checked (three record_event rows), stream domain, no break", got)
		}
	})
}
