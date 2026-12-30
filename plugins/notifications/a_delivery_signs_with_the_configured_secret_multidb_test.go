package notifications

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// TestSendWebhookDeliversWithTheConfiguredSecret is cleat#1992/#2172's
// end-to-end pin across all three real dialects: create a webhook through the
// real route, trigger a delivery through the real host function, sweep the
// real delivery loop, and check the signature a real HTTP receiver saw.
// cleat-review on #2198 found this exact path broken on two of the three
// dialects, and this test found a third and fourth on its own -- none caught
// by the two packages' in-memory fake-driver suites (which bind by ordinal
// and accept any SQL string that matches their own pattern, regardless of
// what a real database does with it):
//
//   - MySQL: POST /webhooks' INSERT reused $6 for both created_at and
//     updated_at. plugin.Rebind rebinds MySQL's `?` positionally, so two
//     placeholder OCCURRENCES need two arguments -- reusing one argument for
//     both left the statement expecting 7 values and receiving 6, and every
//     create failed outright ("expected 7 arguments, got 6").
//   - SQL Server: sendWebhook's ownership check used `SELECT EXISTS(SELECT 1
//     FROM ...)` as a top-level select expression, which is valid PostgreSQL
//     and MySQL but not T-SQL -- no delivery could ever be queued on MSSQL.
//   - MySQL: queryDueDeliveries compared a microsecond-precision column
//     against a bare `now()`, which MySQL truncates to whole seconds -- see
//     the NOW(6) comment on queryDueDeliveries in background.go.
//   - SQL Server: processDeliveries scanned the payload column straight into
//     deliveryRow.Payload (a json.RawMessage). go-mssqldb returns NVARCHAR as
//     a Go string, and database/sql has no fast-path conversion from a string
//     driver.Value into a named []byte type -- every due delivery's scan
//     failed, was logged, and was skipped, so attempted stayed 0 forever. See
//     plugin.JSONColumn's doc comment; processDeliveries now scans through it.
//
// THE SWEEP IS A SINGLE CALL, ASSERTED SAME-TICK, NOT POLLED. This used to
// poll for up to 10s, because next_attempt_at was set from the TEST
// PROCESS's clock (Go's time.Now(), on the host) while the due-delivery
// WHERE clause compared against the DATABASE SERVER's own clock (SQL
// now()/NOW(6)/SYSUTCDATETIME(), inside a Docker container) -- two different
// clocks, and a container reading even a few milliseconds behind the host's
// would make a freshly-created delivery read as "not yet due" on a single
// synchronous sweep. cleat-review's re-check on #2198 measured that skew at
// ~35ms on MySQL and asked for ONE clock: sendWebhook and markRetrying now
// stamp next_attempt_at with the DATABASE's own clock (nowSQLExpr,
// background.go), the same clock queryDueDeliveries compares it against --
// see that function's doc comment. With one clock, a delivery created a
// moment ago is due on the very first sweep, by construction, and polling
// would only have hidden a regression back to two clocks behind a retry
// loop -- which is exactly what happened before this comment was written:
// the original polling version of this test could not have caught a
// same-tick regression, only an eventual-delivery one. The single call
// below is that catch: if next_attempt_at is ever stamped with the app
// clock again (or MySQL's NOW(6) reverts to a bare now(), truncating away
// the microseconds this same check depends on), the first sweep sees the
// delivery as not-yet-due and this assertion fails, where a polling loop
// would have silently retried past it.
func TestSendWebhookDeliversWithTheConfiguredSecret(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)

			ctx := context.Background()
			dialect := plugin.Dialect(string(be.Dialect))
			quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

			testutil.SetupFullSchema(t, be.DB, be.Dialect)

			p := &Plugin{
				dialect:    dialect,
				logger:     quiet,
				httpClient: &http.Client{Timeout: 5 * time.Second},
			}
			if err := plugin.RunMigrations(ctx, be.DB, dialect, nil,
				[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}); err != nil {
				t.Fatalf("migrations: %v", err)
			}

			// A REAL SecretStore, sealed under a fixed test key -- same shape
			// as plugins/webhookingest's retired-secret and cross-tenant
			// multi-dialect tests, reproduced here for the same reason
			// (importing that package back would cycle).
			key := make([]byte, 32)
			for i := range key {
				key[i] = 0x5a
			}
			ring, err := engine.NewKeyRing(engine.VersionedKey{Version: 1, Key: key})
			if err != nil {
				t.Fatalf("build key ring: %v", err)
			}
			secretStore := engine.NewSecretStoreWithRing(be.DB, string(dialect), ring)
			p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: dialect}
			p.secrets = engine.NewPluginSecrets(secretStore)

			tenantID := uuid.MustParse(engine.DefaultTenantUUID)
			tenantCtx := auth.WithTenantID(context.Background(), tenantID)

			// A real HTTP receiver, so the signature checked below is the one
			// deliver() actually sent over the wire, not one recomputed
			// against internal state that could agree with a bug in the same
			// way it agrees with itself.
			var receivedBody []byte
			var receivedSig string
			var receivedHeader http.Header
			receiverDone := make(chan struct{}, 1)
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				receivedBody, _ = io.ReadAll(r.Body)
				receivedSig = r.Header.Get("X-Webhook-Signature")
				receivedHeader = r.Header.Clone()
				w.WriteHeader(http.StatusOK)
				receiverDone <- struct{}{}
			}))
			defer receiver.Close()

			const rawSecret = "delivery-pin-secret"
			createBody := fmt.Sprintf(`{"url":%q,"secret":%q,"events":["test.event"]}`, receiver.URL, rawSecret)
			createReq := httptest.NewRequest("POST", "/webhooks", strings.NewReader(createBody)).WithContext(tenantCtx)
			createRec := httptest.NewRecorder()
			p.handleCreateWebhook(createRec, createReq)
			if createRec.Code != http.StatusCreated {
				t.Fatalf("create webhook: want 201, got %d: %s", createRec.Code, createRec.Body.String())
			}
			var created map[string]any
			if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
				t.Fatalf("decode create response: %v", err)
			}
			webhookID := created["id"].(string)

			// Trigger the delivery through the real host function, exactly as
			// a running workflow would -- not seeded directly into
			// webhook_delivery, which would prove nothing about sendWebhook's
			// own ownership check (the SQL Server bug above).
			cc := &plugin.CallContext{
				TenantID:   tenantID.String(),
				WorkflowID: "wf-test",
			}
			// auth.WithTenantID, not a bare context.Background(): in
			// production, engine.pluginCallContext bridges a workflow's
			// tenant into BOTH plugin.CallContext (which sendWebhook itself
			// reads) and the internal tenantctx SQLDBAdapter's tenantTx uses
			// to scope the connection for row-level security -- see
			// engine/plugindb_tenant.go's doc comment on beginTenantTx. A
			// bare context.Background() only supplies the first, which is
			// enough on PostgreSQL (be.DB here is a superuser connection,
			// exempt from RLS regardless) but not on SQL Server, which has no
			// such exemption: the row is genuinely invisible without the
			// session context set, indistinguishable from "not found".
			sendCtx := plugin.WithCallContext(auth.WithTenantID(context.Background(), tenantID), cc)
			const payload = `{"hello":"world"}`
			input := fmt.Sprintf(`{"webhook_id":%q,"event_type":"test.event","payload":%s}`, webhookID, payload)
			if _, err := p.sendWebhook(sendCtx, input); err != nil {
				t.Fatalf("sendWebhook: %v", err)
			}

			// sweepCtx carries the same AcrossAllTenants marking Run()
			// applies (background.go's own comment on why): deliver()'s
			// webhook_config lookup has no tenant predicate of its own --
			// the delivery row does not know its tenant until that lookup
			// runs -- and on PostgreSQL/SQL Server that means it needs the
			// cross-tenant bypass, not a plain unmarked context, to get past
			// row-level security at all. baseCtx (unmarked ctx) is still
			// what deliver() builds its per-tenant Secrets.ForTenant call
			// from, same as Run().
			sweepCtx := plugin.AcrossAllTenants(ctx, "test: multidb delivery sweep")

			// A SINGLE call, not a loop -- see the doc comment above the
			// test. sendWebhook and queryDueDeliveries now agree on one
			// clock, so the delivery created a moment ago must already be
			// due; polling here would mask exactly the regression this
			// assertion exists to catch.
			sweepStart := time.Now().Unix()
			attempted, succeeded, failed, err := p.processDeliveries(sweepCtx, ctx)
			sweepEnd := time.Now().Unix()
			if err != nil {
				t.Fatalf("processDeliveries: %v", err)
			}
			if succeeded != 1 {
				t.Fatalf("delivery was not swept as due on the SAME TICK it was created "+
					"(attempted=%d succeeded=%d failed=%d) -- next_attempt_at and the "+
					"due-delivery check have gone back to comparing two different clocks; "+
					"see the doc comment above this test",
					attempted, succeeded, failed)
			}
			if failed != 0 {
				t.Fatalf("delivery attempt failed instead of succeeding: attempted=%d succeeded=%d failed=%d",
					attempted, succeeded, failed)
			}

			select {
			case <-receiverDone:
			case <-time.After(5 * time.Second):
				t.Fatal("receiver was never called")
			}

			// Compare decoded JSON, not raw bytes: Postgres stores payload as
			// jsonb and re-serialises it on the way back out (a space after
			// each colon), so a byte-for-byte comparison fails on a value
			// that is semantically identical to what was sent. MySQL and SQL
			// Server round-trip the text unchanged, which is why this only
			// showed up on one of three dialects.
			var gotPayload, wantPayload map[string]any
			if err := json.Unmarshal(receivedBody, &gotPayload); err != nil {
				t.Fatalf("receiver body is not valid JSON: %v (%q)", err, receivedBody)
			}
			if err := json.Unmarshal([]byte(payload), &wantPayload); err != nil {
				t.Fatalf("test payload is not valid JSON: %v", err)
			}
			if !reflect.DeepEqual(gotPayload, wantPayload) {
				t.Fatalf("receiver body: got %q, want (decoded) %v", receivedBody, wantPayload)
			}

			mac := hmac.New(sha256.New, []byte(rawSecret))
			mac.Write(receivedBody)
			wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
			if receivedSig != wantSig {
				t.Errorf("signature %q does not match the secret set via the admin route (want %q)",
					receivedSig, wantSig)
			}

			// clew#1356 F-4: V2 signs the attempt time with the body, with the same secret, and V1 is
			// unchanged. The timestamp is read from the sweep's own clock, so it lies between the two
			// reads that bracket the sweep.
			if ts := assertSignedAttempt(t, "delivery", rawSecret, receivedHeader, receivedBody); ts < sweepStart || ts > sweepEnd {
				t.Errorf("X-Webhook-Timestamp=%d, want within [%d, %d], the clock read before and after the sweep", ts, sweepStart, sweepEnd)
			}

			// GET /webhooks/{id}/deliveries, through the real route. cleat-review's
			// re-check on #2198 found this 500ing on MSSQL with "Incorrect syntax
			// near 'LIMIT'" -- handleListDeliveries built its row limit as a
			// literal "LIMIT $N", which is not valid T-SQL. Fixed with
			// plugin.LimitClause, the same helper #2191 used for /audit/events;
			// exercised here so a regression back to a literal LIMIT fails this
			// test rather than shipping unseen a second time.
			listReq := httptest.NewRequest("GET", "/webhooks/"+webhookID+"/deliveries", nil).WithContext(tenantCtx)
			listReq.SetPathValue("id", webhookID)
			listRec := httptest.NewRecorder()
			p.handleListDeliveries(listRec, listReq)
			if listRec.Code != http.StatusOK {
				t.Fatalf("list deliveries: want 200, got %d: %s", listRec.Code, listRec.Body.String())
			}
			var deliveries []map[string]any
			if err := json.Unmarshal(listRec.Body.Bytes(), &deliveries); err != nil {
				t.Fatalf("decode deliveries list: %v", err)
			}
			if len(deliveries) != 1 {
				t.Fatalf("deliveries list: got %d entries, want 1: %s", len(deliveries), listRec.Body.String())
			}
			if deliveries[0]["status"] != "delivered" {
				t.Errorf("delivery status in list: got %v, want %q", deliveries[0]["status"], "delivered")
			}

			// cleat#2219: the list assertion above only ever exercised a
			// SUCCESSFUL delivery's fields. A failed/retrying delivery's
			// response_body (the reason an operator would read through this
			// same route to know WHY a delivery has not gone through) was
			// covered only by cleat-review's own probe on #2198, never by a
			// committed test -- so a regression that stopped carrying
			// response_body through handleListDeliveries' scan (or through
			// retryOrFail/markRetrying's own column) would ship unseen.
			//
			// A second webhook, pointed at a receiver that always answers
			// 500: deliver() builds retryOrFail's reason as
			// "HTTP %d: %s" (resp.StatusCode, respBody) (background.go), and
			// with a fresh delivery's attempt_count at 0, retryOrFail's
			// newCount (1) is below its ceiling (10), so this goes through
			// markRetrying, not markFailed -- status "retrying", exercising
			// the same column markRetrying's own clock fix (and this file's
			// same-tick sweep) touches, not a dead-end "failed" path.
			const failureBody = "simulated downstream failure"
			failingReceiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.ReadAll(r.Body) //nolint:errcheck // test receiver, draining is enough
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte(failureBody))
			}))
			defer failingReceiver.Close()

			failCreateBody := fmt.Sprintf(`{"url":%q,"secret":%q,"events":["test.event"]}`, failingReceiver.URL, rawSecret)
			failCreateReq := httptest.NewRequest("POST", "/webhooks", strings.NewReader(failCreateBody)).WithContext(tenantCtx)
			failCreateRec := httptest.NewRecorder()
			p.handleCreateWebhook(failCreateRec, failCreateReq)
			if failCreateRec.Code != http.StatusCreated {
				t.Fatalf("create failing webhook: want 201, got %d: %s", failCreateRec.Code, failCreateRec.Body.String())
			}
			var failCreated map[string]any
			if err := json.Unmarshal(failCreateRec.Body.Bytes(), &failCreated); err != nil {
				t.Fatalf("decode create response (failing webhook): %v", err)
			}
			failWebhookID := failCreated["id"].(string)

			failInput := fmt.Sprintf(`{"webhook_id":%q,"event_type":"test.event","payload":%s}`, failWebhookID, payload)
			if _, err := p.sendWebhook(sendCtx, failInput); err != nil {
				t.Fatalf("sendWebhook (failing): %v", err)
			}

			// Same single-call sweep as above: both the due-delivery check
			// and this one agree on the database clock, so the new delivery
			// is already due.
			attempted2, succeeded2, failed2, err := p.processDeliveries(sweepCtx, ctx)
			if err != nil {
				t.Fatalf("processDeliveries (failing): %v", err)
			}
			// processDeliveries' own switch (background.go) only increments
			// succeeded on "delivered" and failed on "failed" -- "retrying"
			// (this scenario's outcome, attempt_count 0 -> 1, below the
			// ceiling of 10) increments neither.
			if attempted2 != 1 || succeeded2 != 0 || failed2 != 0 {
				t.Fatalf("expected the failing delivery to be attempted once and marked "+
					"'retrying' (attempted=1 succeeded=0 failed=0; processDeliveries counts "+
					"neither succeeded nor failed for a 'retrying' outcome): "+
					"got attempted=%d succeeded=%d failed=%d",
					attempted2, succeeded2, failed2)
			}

			failListReq := httptest.NewRequest("GET", "/webhooks/"+failWebhookID+"/deliveries", nil).WithContext(tenantCtx)
			failListReq.SetPathValue("id", failWebhookID)
			failListRec := httptest.NewRecorder()
			p.handleListDeliveries(failListRec, failListReq)
			if failListRec.Code != http.StatusOK {
				t.Fatalf("list deliveries (failing): want 200, got %d: %s", failListRec.Code, failListRec.Body.String())
			}
			var failDeliveries []map[string]any
			if err := json.Unmarshal(failListRec.Body.Bytes(), &failDeliveries); err != nil {
				t.Fatalf("decode deliveries list (failing): %v", err)
			}
			if len(failDeliveries) != 1 {
				t.Fatalf("deliveries list (failing): got %d entries, want 1: %s", len(failDeliveries), failListRec.Body.String())
			}
			if failDeliveries[0]["status"] != "retrying" {
				t.Errorf("failing delivery status in list: got %v, want %q", failDeliveries[0]["status"], "retrying")
			}
			gotBody, _ := failDeliveries[0]["response_body"].(string)
			if !strings.Contains(gotBody, "500") || !strings.Contains(gotBody, failureBody) {
				t.Errorf("failing delivery response_body in list: got %q, want it to mention the "+
					"500 status and %q (retryOrFail's reason = \"HTTP %%d: %%s\")", gotBody, failureBody)
			}
		})
	}
}
