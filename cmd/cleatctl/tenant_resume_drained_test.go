package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// cleat#3552 S5c-2b: `cleatctl resume-drained` against a fake worker. What is pinned is what the verb SENDS
// (exactly {"incarnation": n}), what it PRINTS (five fields, a null for each the reply lacks) and, above all,
// when it exits 0: only on a 200 that says `"guarded": true`.

const resumeDrainedTenant = "aaaaaaaa-0000-4000-8000-000000000001"

type fakeWorkerCall struct {
	method, path, auth, body string
}

func resumeDrainedWorker(t *testing.T, status int, reply string) (*httptest.Server, *[]fakeWorkerCall) {
	t.Helper()
	var calls []fakeWorkerCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, fakeWorkerCall{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(b)})
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CLEAT_URL", srv.URL)
	t.Setenv("CLEAT_API_KEY", provisionTestAuth)
	t.Setenv("CLEAT_API_KEY_FILE", "")
	return srv, &calls
}

func runResume(t *testing.T, args ...string) (code int, out map[string]any, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = runResumeDrained(context.Background(), args, &o, &e)
	if o.Len() > 0 {
		if err := json.Unmarshal(o.Bytes(), &out); err != nil {
			t.Fatalf("stdout is not one JSON object: %v: %q", err, o.String())
		}
	}
	return code, out, o.String(), e.String()
}

func TestResumeDrainedSendsTheIncarnationAndPrintsTheFiveFields(t *testing.T) {
	_, calls := resumeDrainedWorker(t, 200, `{"tenant_id":"`+resumeDrainedTenant+`","suspended":false,"fence":41,"incarnation":7,"guarded":true}`)
	code, out, _, errOut := runResume(t, resumeDrainedTenant, "--incarnation", "7")
	if code != 0 {
		t.Fatalf("exit %d on a guarded 200: %s", code, errOut)
	}
	if len(*calls) != 1 || (*calls)[0].method != "POST" || (*calls)[0].path != "/api/admin/tenants/"+resumeDrainedTenant+"/resume-drained" ||
		(*calls)[0].body != `{"incarnation":7}` || (*calls)[0].auth != "Bearer "+provisionTestAuth {
		t.Fatalf("the verb sent %+v", *calls)
	}
	want := map[string]any{"status": float64(200), "detail": nil, "guarded": true, "fence": float64(41), "incarnation": float64(7)}
	if len(out) != len(want) {
		t.Fatalf("printed %v, want exactly the five fields %v", out, want)
	}
	for k, v := range want {
		if out[k] != v {
			t.Errorf("%s = %v, want %v", k, out[k], v)
		}
	}
	// The flag may follow the tenant or precede it.
	if code, _, _, _ := runResume(t, "--incarnation", "7", resumeDrainedTenant); code != 0 {
		t.Fatalf("flag before the operand: exit %d", code)
	}
}

func TestResumeDrainedExitsNonZeroOnAnUnguardedReplyWhateverItsStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		reply  string
	}{
		"the tail miss of a worker without the route":  {404, `{"error":"not found"}`},
		"an unguarded 200 (an older worker's /resume)": {200, `{"tenant_id":"` + resumeDrainedTenant + `","suspended":false}`},
		"a 200 whose guarded is false":                 {200, `{"tenant_id":"x","suspended":false,"fence":1,"incarnation":7,"guarded":false}`},
		"a body that is not JSON":                      {200, `<html>`},
	} {
		t.Run(name, func(t *testing.T) {
			resumeDrainedWorker(t, tc.status, tc.reply)
			code, out, stdout, errOut := runResume(t, resumeDrainedTenant, "--incarnation", "7")
			if code == 0 {
				t.Fatalf("exit 0 on an unguarded reply: %s", stdout)
			}
			if out["guarded"] != false {
				t.Fatalf("printed %s, want `\"guarded\": false`", stdout)
			}
			if !strings.Contains(errOut, "not marked guarded") {
				t.Errorf("stderr does not say the reply was unguarded: %q", errOut)
			}
		})
	}
}

func TestResumeDrainedPrintsAGuardedRefusalAndExitsNonZero(t *testing.T) {
	resumeDrainedWorker(t, 409, `{"error":"the requested tenant incarnation has moved","detail":"incarnation_moved","guarded":true}`)
	code, out, _, _ := runResume(t, resumeDrainedTenant, "--incarnation", "7")
	if code == 0 || out["status"] != float64(409) || out["detail"] != "incarnation_moved" || out["guarded"] != true || out["fence"] != nil || out["incarnation"] != nil {
		t.Fatalf("exit %d, printed %v", code, out)
	}
	// Worker text is not echoed: only a machine-readable name is.
	resumeDrainedWorker(t, 409, `{"error":"x","detail":"Contains Spaces And <script>","guarded":true}`)
	if _, out, stdout, _ := runResume(t, resumeDrainedTenant, "--incarnation", "7"); out["detail"] != nil || strings.Contains(stdout, "script") {
		t.Fatalf("a detail that is not a machine name was echoed: %s", stdout)
	}
}

func TestResumeDrainedRefusesBadArgumentsBeforeAnyRequest(t *testing.T) {
	_, calls := resumeDrainedWorker(t, 200, `{}`)
	for name, args := range map[string][]string{
		"no incarnation":           {resumeDrainedTenant},
		"incarnation zero":         {resumeDrainedTenant, "--incarnation", "0"},
		"incarnation negative":     {resumeDrainedTenant, "--incarnation", "-1"},
		"incarnation not a number": {resumeDrainedTenant, "--incarnation", "x"},
		"no tenant":                {"--incarnation", "7"},
		"a tenant that is no uuid": {"acme", "--incarnation", "7"},
		"the nil tenant":           {"00000000-0000-0000-0000-000000000000", "--incarnation", "7"},
		"two tenants":              {resumeDrainedTenant, resumeDrainedTenant, "--incarnation", "7"},
		"an unknown flag":          {resumeDrainedTenant, "--incarnation", "7", "--force"},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _, _, _ := runResume(t, args...); code != 2 {
				t.Fatalf("exit %d, want 2", code)
			}
		})
	}
	if len(*calls) != 0 {
		t.Fatalf("a refused invocation made %d request(s)", len(*calls))
	}
}
