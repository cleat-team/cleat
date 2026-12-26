package backendkit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/plugin"
)

func TestAProvisionerManagesTenantQuotas(t *testing.T) {
	const path = "/api/admin/tenants/tenant%2Fid/quotas/resource%2Fname"
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	ctx := plugin.WithInboundTraceparent(context.Background(), "00-"+traceID+"-00f067aa0ba902b7-01")
	outbound := regexp.MustCompile("^00-" + traceID + "-[a-f0-9]{16}-01$")
	body := TenantQuota{LimitCount: 11, WindowSeconds: 60, Enforce: false}
	for _, tc := range []struct {
		name, method, tag, replyTag string
		code                        int
		wantErr                     error
	}{
		{"read", "GET", "", `"first,revision"`, 200, nil},
		{"create", "PUT", "", `"created"`, 200, nil},
		{"update", "PUT", `"old,revision"`, `"new"`, 200, nil},
		{"conflict", "PUT", `"old"`, "", 412, ErrQuotaConflict},
		{"required", "PUT", "weak", "", 428, ErrQuotaPreconditionRequired},
		{"missing", "GET", "", "", 404, nil},
		{"missing tag", "GET", "", "", 200, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if got := r.Header.Get("Traceparent"); !outbound.MatchString(got) {
					t.Errorf("traceparent = %q, want trace ID %q", got, traceID)
				}
				if r.Method != tc.method || r.URL.EscapedPath() != path || r.Header.Get("Authorization") != "Bearer cleat_op_quota" {
					t.Errorf("unexpected request %s %s, auth %q", r.Method, r.URL.EscapedPath(), r.Header.Get("Authorization"))
				}
				none := ""
				if tc.method == "PUT" {
					if tc.tag == "" {
						none = "*"
					}
					var got map[string]any
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil || len(got) != 3 ||
						got["limit_count"] != float64(11) || got["window_seconds"] != float64(60) || got["enforce"] != false {
						t.Errorf("body = %v, error %v", got, err)
					}
				}
				if r.Header.Get("If-Match") != tc.tag || r.Header.Get("If-None-Match") != none {
					t.Errorf("unexpected conditional headers %v", r.Header)
				}
				if tc.replyTag != "" {
					w.Header().Set("ETag", tc.replyTag)
				}
				w.WriteHeader(tc.code)
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer srv.Close()
			p := NewProvisioner(New(srv.URL, WithAPIKey("cleat_op_quota")))
			var got TenantQuota
			var tag string
			var err error
			if tc.method == "GET" {
				got, tag, err = p.GetTenantQuota(ctx, "tenant/id", "resource/name")
			} else {
				got, tag, err = p.SetTenantQuota(ctx, "tenant/id", "resource/name", body, tc.tag)
			}
			if calls.Load() != 1 {
				t.Errorf("quota method made %d requests", calls.Load())
			}
			switch {
			case tc.code != 200:
				var status *UpstreamStatusError
				if !errors.As(err, &status) || status.Status != tc.code || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
					t.Errorf("error = %v, want upstream %d and sentinel %v", err, tc.code, tc.wantErr)
				}
			case tc.replyTag == "":
				if err == nil {
					t.Error("accepted a response without an ETag")
				}
			default:
				if err != nil || got != body || tag != tc.replyTag {
					t.Errorf("received %+v, tag %q, error %v", got, tag, err)
				}
			}
		})
	}
}
