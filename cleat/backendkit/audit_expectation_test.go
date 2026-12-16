package backendkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/internal/auditexpect"
)

const checkedTenant = "tenant/fixture"
const checkedPath = "/api/admin/tenants/tenant%2Ffixture/drop-checked"
const checkedHash = "abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd"

func checkedPlan() TenantDropPlan {
	id := int64(7)
	return TenantDropPlan{Incarnation: &id}
}

func TestCheckedDropPlanDecode(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int64
		bad  bool
	}{
		{`{}`, 0, false},
		{`{"incarnation":null}`, 0, false},
		{`{"incarnation":7}`, 7, false},
		{`{"incarnation":"7"}`, 0, true},
		{`{"incarnation":7.5}`, 0, true},
		{`{"incarnation":9223372036854775808}`, 0, true},
	} {
		var got TenantDropPlan
		err := json.Unmarshal([]byte(tc.body), &got)
		if (err != nil) != tc.bad || (!tc.bad && planIncarnation(got) != tc.want) {
			t.Errorf("%s decoded as %+v, %v", tc.body, got, err)
		}
		if tc.want == 0 && !tc.bad && got.Incarnation != nil {
			t.Errorf("%s should decode as nil incarnation", tc.body)
		}
	}
}

func TestCheckedDropLocalRefusals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected %s request to %s", r.Method, r.URL.Path)
		w.WriteHeader(500)
	}))
	defer srv.Close()
	p := NewProvisioner(New(srv.URL))
	badPlan := checkedPlan()
	*badPlan.Incarnation = -1
	for _, plan := range []TenantDropPlan{{}, {Incarnation: new(int64)}, badPlan} {
		for _, d := range []AuditDisposition{ExpectAudit(AuditExpectation{}, plan), AcceptAuditLoss().ForPlan(plan)} {
			if _, err := p.DropTenant(t.Context(), checkedTenant, d); !errors.Is(err, ErrCheckedDropUnavailable) {
				t.Errorf("missing or nonpositive incarnation: %v", err)
			}
		}
	}
	for _, d := range []AuditDisposition{{}, (AuditDisposition{}).ForPlan(checkedPlan())} {
		if _, err := p.DropTenant(t.Context(), checkedTenant, d); !errors.Is(err, ErrNoAuditDisposition) {
			t.Errorf("zero audit disposition: %v", err)
		}
	}
	d := ExpectAudit(AuditExpectation{UnchainedLoss: "invalid"}, checkedPlan())
	if _, err := p.DropTenant(t.Context(), checkedTenant, d); err == nil || !strings.Contains(err.Error(), "unchained_loss") {
		t.Errorf("invalid expectation: %v", err)
	}
}

func TestCheckedDropRequests(t *testing.T) {
	checkpoint := fmt.Sprintf(`{"type":"checkpoint","tenant_id":"tenant","stream":"access","head_seq":41,"head_hash":%q,"events":20,"unchained":2}`, checkedHash)
	e, err := AuditExpectationFromExports(map[string]io.Reader{"s1": strings.NewReader(checkpoint)})
	if err != nil {
		t.Fatal(err)
	}
	e = e.AcceptUnchainedLoss()
	header, err := auditexpect.EncodeHeader(e)
	if err != nil {
		t.Fatal(err)
	}
	plan := checkedPlan()
	expected := ExpectAudit(e, plan)
	boundLoss := AcceptAuditLoss().ForPlan(plan)
	e.Schemas[0].Streams[0].Seq++
	*plan.Incarnation = 99
	for _, tc := range []struct {
		name, method, path, incarnation, expect, loss, match string
		disposition                                          AuditDisposition
	}{
		{"expect", "POST", checkedPath, "7", header, "", "matched", expected.ForPlan(plan)},
		{"bound loss", "POST", checkedPath, "7", "", "accepted", "none", boundLoss},
		{"legacy loss", "DELETE", "/api/admin/tenants/tenant%2Ffixture", "", "", "accepted", "", AcceptAuditLoss()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != tc.method || r.URL.EscapedPath() != tc.path || r.ContentLength != 0 ||
					r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("X-Confirm") != checkedTenant ||
					!singleDropHeader(r.Header, "X-Tenant-Incarnation", tc.incarnation) ||
					!singleDropHeader(r.Header, "X-Audit-Expect", tc.expect) ||
					!singleDropHeader(r.Header, "X-Audit-Loss", tc.loss) {
					t.Errorf("wrong request: %s %s, headers %v", r.Method, r.URL.EscapedPath(), r.Header)
				}
				if tc.match == "" {
					fmt.Fprint(w, `{"tenant_id":"tenant/fixture","dropped":true}`)
					return
				}
				fmt.Fprintf(w, `{"tenant_id":"tenant/fixture","dropped":true,"incarnation":7,"audit_expectation":%q,"audit_unchained_loss":2,"audit_chains":[{"schema":"s1","stream":"access","seq":41,"hash":%q,"events":20}]}`, tc.match, checkedHash)
			}))
			defer srv.Close()
			p := NewProvisioner(New(srv.URL, WithAPIKey("fixture-key")))
			got, err := p.DropTenant(t.Context(), checkedTenant, tc.disposition)
			if err != nil || calls.Load() != 1 || !got.Dropped || got.TenantID != checkedTenant {
				t.Fatalf("drop = %+v, %v after %d requests", got, err, calls.Load())
			}
			if tc.match == "" {
				if got.Incarnation != nil || got.AuditChains != nil || got.AuditExpectation != "" || got.AuditUnchainedLoss != 0 {
					t.Fatalf("legacy reply decoded with new values: %+v", got)
				}
				return
			}
			wantChains := []AuditChain{{Schema: "s1", Stream: "access", Seq: 41, Hash: checkedHash, Events: 20}}
			if got.Incarnation == nil || *got.Incarnation != 7 || got.AuditExpectation != tc.match ||
				got.AuditUnchainedLoss != 2 || !reflect.DeepEqual(got.AuditChains, wantChains) {
				t.Fatalf("checked reply mismatch: %+v", got)
			}
		})
	}
}

func singleDropHeader(headers http.Header, name, want string) bool {
	values := headers.Values(name)
	if want == "" {
		return len(values) == 0
	}
	return len(values) == 1 && values[0] == want
}

func TestCheckedDropRefusals(t *testing.T) {
	const unavailable = "backendkit: this worker does not serve drop-checked, the incarnation-bound drop route; nothing was deleted"
	for _, tc := range []struct {
		name, body string
		status     int
		want       error
		boundLoss  bool
	}{
		{"k7 old worker", `{"error":"not found"}`, 404, ErrCheckedDropUnavailable, false},
		{"k9d old worker bound loss", `{"error":"not found"}`, 404, ErrCheckedDropUnavailable, true},
		{"k11 tenant missing", `{"error":"not found","reason":"tenant_not_found"}`, 404, ErrTenantNotFound, false},
		{"k11 other", `{"reason":"other"}`, 404, ErrUnexpectedNotFound, false},
		{"k11 forbidden", `{}`, 403, ErrCheckedDropForbidden, true},
		{"empty reason", `{"reason":""}`, 404, ErrUnexpectedNotFound, false},
		{"null reason", `{"reason":null}`, 404, ErrUnexpectedNotFound, false},
		{"invalid reason", `{"reason":21}`, 404, ErrUnexpectedNotFound, false},
		{"wrong case reason", `{"Reason":"tenant_not_found"}`, 404, ErrUnexpectedNotFound, false},
		{"duplicate reason", `{"reason":"tenant_not_found","reason":"tenant_not_found"}`, 404, ErrUnexpectedNotFound, false},
		{"trailing JSON", `{"error":"not found"} {}`, 404, ErrUnexpectedNotFound, false},
		{"malformed", `{"reason":`, 404, ErrUnexpectedNotFound, false},
		{"short HTTP body", `{"error":"not found"}`, 404, ErrUnexpectedNotFound, false},
		{"truncated", `{"error":"not found"}` + strings.Repeat(" ", doRequestErrorBodyLimit) + `{"reason":"other"}`, 404, ErrUnexpectedNotFound, false},
		{"incarnation moved", `{"reason":"incarnation_moved"}`, 409, ErrIncarnationMoved, true},
		{"audit moved", `{"reason":"audit_moved"}`, 409, nil, false},
		{"audit unchained", `{"reason":"audit_unchained"}`, 409, nil, false},
		{"requiring redirect", `{}`, 307, nil, false},
		{"internal error", `{}`, 500, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.EscapedPath() != checkedPath {
					t.Errorf("unexpected %s %s", r.Method, r.URL.EscapedPath())
					// The legacy worker would accept a DELETE even with an incarnation.
					fmt.Fprint(w, `{"dropped":true}`)
					return
				}
				w.Header().Set("Location", "/api/admin/tenants/tenant%2Ffixture")
				if tc.name == "short HTTP body" {
					w.Header().Set("Content-Length", fmt.Sprint(len(tc.body)+30))
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			p := NewProvisioner(New(srv.URL))
			d := ExpectAudit(AuditExpectation{}, checkedPlan())
			if tc.boundLoss {
				d = AcceptAuditLoss().ForPlan(checkedPlan())
			}
			_, err := p.DropTenant(t.Context(), checkedTenant, d)
			if calls.Load() != 1 {
				t.Errorf("got %d requests, want 1", calls.Load())
			}
			for _, sentinel := range []error{ErrTenantNotFound, ErrUnexpectedNotFound, ErrCheckedDropUnavailable, ErrCheckedDropForbidden, ErrIncarnationMoved} {
				if errors.Is(err, sentinel) != (tc.want == sentinel) {
					t.Errorf("unexpected mapping for %v: %v", sentinel, err)
				}
			}
			if tc.want == ErrCheckedDropUnavailable && (err == nil || err.Error() != unavailable) {
				t.Errorf("old-worker error = %v", err)
			}
			var status *UpstreamStatusError
			if !errors.As(err, &status) || status.Status != tc.status || string(status.Body) != tc.body[:min(len(tc.body), doRequestErrorBodyLimit)] {
				t.Fatalf("upstream response lost: %v", err)
			}
		})
	}
}

func TestCheckedDropTransportError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Close()
	_, err := NewProvisioner(New(srv.URL)).DropTenant(t.Context(), checkedTenant, ExpectAudit(AuditExpectation{}, checkedPlan()))
	var status *UpstreamStatusError
	if err == nil || errors.As(err, &status) || errors.Is(err, ErrCheckedDropUnavailable) {
		t.Fatalf("transport error = %v", err)
	}
}
