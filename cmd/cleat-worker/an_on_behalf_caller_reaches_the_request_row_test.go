package main

// cleat#4514 S3, task item 5: "say how you confirmed that end to end". What this MEASURES: an HTTP-origin
// update and signal that carry a verified subject, through the handler and the REAL PostgreSQL store (a
// CallerRecordingStore), leave the {"sub","obo"} document on the request row byte for byte, and the store's own
// read of it returns exactly that text. What it does NOT measure: the hop from the request row to the history
// event (the poll sites, engine/updater.go and engine/signaller.go, copy the row's text verbatim and are measured
// by engine's TestPollCaller* with a flat document), and the guest-visible read through update_caller
// (UNMEASURED here: cleat/ is outside this change). The verifier is a fake; the real one is measured in
// plugins/oauthprovider.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugins/oauthprovider"
	"github.com/google/uuid"
)

func TestAnOnBehalfCallerReachesTheRequestRowByteForByteOnPostgres(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	ctx := context.Background()
	obTenant := uuid.New() // a fresh tenant per run: tenants.name is unique and a long-lived database keeps earlier ones
	if _, err := db.Exec(`INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`, obTenant.String(), "obo-"+obTenant.String()); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	factory := engine.NewPostgresStoreFactory(db, "public")
	store, closer, err := factory.OpenStore(ctx, obTenant.String())
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer closer.Close()

	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: "obo-workflow", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	wfID := fmt.Sprintf("obo-%d", time.Now().UnixNano())
	if _, _, err := store.StartNewRun(ctx, wfID, "obo-workflow", 1, json.RawMessage(`{}`), "", obTenant.String(), 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}

	v := &fakeSubjectVerifier{result: oauthprovider.VerifiedSubject{Issuer: obIssuer, Subject: "user-1"}}
	api := callerServer(&mockStore{}, store)
	api.subjectVerifier = v
	wantDoc := `{"sub":"` + obSubject + `","obo":{"iss":"` + obIssuer + `","sub":"user-1"}}`

	serve := func(method, path, body string) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		c := auth.WithTenantID(req.Context(), obTenant)
		c = auth.WithSubject(c, obSubject)
		c = auth.WithOnBehalfGrant(c, *fullGrant())
		req = req.WithContext(c)
		req.Header.Set(subjectTokenHeader, obToken)
		rec := httptest.NewRecorder()
		api.handleWorkflows(rec, req)
		if rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d: %s", method, path, rec.Code, rec.Body.String())
		}
	}

	t.Run("update", func(t *testing.T) {
		serve(http.MethodPost, "/api/workflows/"+wfID+"/update/bump", `{"by":1}`)
		pending, err := store.GetPendingUpdateRequests(ctx, wfID)
		if err != nil || len(pending) != 1 {
			t.Fatalf("GetPendingUpdateRequests = %d request(s), %v", len(pending), err)
		}
		if got := string(pending[0].Caller); got != wantDoc {
			t.Errorf("the update request row holds caller %q, want byte for byte %q", got, wantDoc)
		}
	})
	t.Run("signal", func(t *testing.T) {
		serve(http.MethodPost, "/api/workflows/"+wfID+"/signal", `{"signal_name":"approve","payload":"{}"}`)
		d, found, err := store.PollSignal(ctx, wfID, "approve")
		if err != nil || !found {
			t.Fatalf("PollSignal = found %v, %v", found, err)
		}
		if d.Caller != wantDoc {
			t.Errorf("the signal row holds caller %q, want byte for byte %q", d.Caller, wantDoc)
		}
	})
	if v.calls != 2 {
		t.Errorf("the verifier was called %d time(s), want 2", v.calls)
	}
}
