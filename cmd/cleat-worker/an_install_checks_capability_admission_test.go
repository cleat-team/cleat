package main

// cleat#5260: POST /api/libraries/{library}/install runs capability admission.
//
// The store does the check (engine/an_install_checks_capability_admission_test.go measures it on
// both dialects). What the route owns, and what these cases pin, is: that it hands the store the
// REAL deriver (a nil one runs no admission at all, so a handler that forgot it would pass every
// store test), how each refusal is answered, that a record's driver text never reaches a body, and
// what a success says when a member's set could not be judged.
//
// The last test drives the whole route as the least-privilege application login on both dialects.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// captureSlog routes the default logger to a buffer for the test.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// newPOSTAs is one authenticated POST as a tenant.
func newPOSTAs(path, body string, tenant uuid.UUID) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	return req.WithContext(auth.WithSubject(auth.WithTenantID(req.Context(), tenant), "key-of-"+tenant.String()[:8]))
}

func installBody(t *testing.T, m *installerMock) (int, map[string]any, string) {
	t.Helper()
	rec := installRoute(t, newInstallAPI(m), "/api/libraries/lib/install", `{"bundle_version":"1"}`, true)
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the body is not a JSON object: %v: %s", err, rec.Body.String())
	}
	return rec.Code, body, rec.Body.String()
}

func TestTheInstallHandlerHandsTheStoreTheRealDeriver(t *testing.T) {
	m := &installerMock{mockStore: &mockStore{}}
	if rec := installRoute(t, newInstallAPI(m), "/api/libraries/lib/install", `{"bundle_version":"1"}`, true); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if len(m.reqs) != 1 || m.reqs[0].RequiredCapabilities == nil {
		t.Fatalf("the install request carried no RequiredCapabilities: a nil deriver runs NO admission, so every refusal below would be unreachable in production: %+v", m.reqs)
	}
	derive := m.reqs[0].RequiredCapabilities

	ids, reason, err := derive(capGuest(t, "lib.core", "cleat_complete"))
	if err != nil || reason != "" || len(ids) != 1 || ids[0] != "call.cleat_complete" {
		t.Errorf("a core member importing cleat_complete derived %v, %q, %v; want [call.cleat_complete]", ids, reason, err)
	}
	ids, reason, err = derive(capComponentHeader())
	if err != nil || len(ids) != 0 || reason == "" {
		t.Errorf("a component derived %v, %q, %v; want no ids and the unmeasured reason", ids, reason, err)
	}
}

func TestAnInstallAnswersEachCapabilityRefusalInTheDeploysVocabulary(t *testing.T) {
	t.Run("a missing call is a 422 naming the member, with a detail that sorts first", func(t *testing.T) {
		unmet := &engine.UnmetLibraryCapabilitiesError{Library: "lib", BundleVersion: "1", Missing: []engine.MissingLibraryCapability{
			{ID: "call.a", Code: engine.CapabilityCodeTierLacks, Detail: "no worker", RequiredBy: `member "lib.m" version 2 of library "lib"`},
			{ID: "call.b", Code: engine.CapabilityCodeDisabledByDeployment, Detail: "disabled by x", RequiredBy: `member "lib.n" version 1 of library "lib"`},
		}}
		m := &installerMock{mockStore: &mockStore{}, err: fmt.Errorf("install library: %w", unmet)}
		rec := installRoute(t, newInstallAPI(m), "/api/libraries/lib/install", `{"bundle_version":"1","allow_missing_capabilities":true}`, true)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status %d, want 422: %s", rec.Code, rec.Body.String())
		}
		raw := rec.Body.String()
		if !strings.HasPrefix(raw, `{"detail":"library_capabilities_unmet",`) {
			t.Errorf("the body does not start with the detail: a client that keeps only the first bytes could not classify it: %.80s", raw)
		}
		var body struct {
			Detail  string           `json:"detail"`
			Error   string           `json:"error"`
			Missing []map[string]any `json:"missing_capabilities"`
			Code    *string          `json:"code"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Missing) != 2 {
			t.Fatalf("missing = %v, want both entries", body.Missing)
		}
		for _, e := range body.Missing {
			keys := make([]string, 0, len(e))
			for k := range e {
				keys = append(keys, k)
			}
			if len(keys) != 4 || e["id"] == nil || e["code"] == nil || e["detail"] == nil || e["required_by"] == nil {
				t.Errorf("an entry has keys %v, want exactly id, code, detail, required_by", keys)
			}
		}
		if body.Missing[0]["required_by"] != `member "lib.m" version 2 of library "lib"` {
			t.Errorf("the first entry does not name its member: %v", body.Missing[0])
		}
		if !strings.Contains(body.Error, `"lib.m"`) || !strings.Contains(body.Error, "no override on an install") {
			t.Errorf("error = %q, want it to name the member and say there is no override", body.Error)
		}
		if strings.Contains(body.Error, "allow_missing_capabilities") {
			t.Errorf("error = %q advertises a flag the install does not honour", body.Error)
		}
		if body.Code != nil {
			t.Errorf("a top-level code %q: the deploy writes none", *body.Code)
		}
	})

	t.Run("an unreadable record is a 501 with a fixed sentence and its cause only in the log", func(t *testing.T) {
		logs := captureSlog(t)
		cause := fmt.Errorf("%w: pq: database secret-db-name does not exist", engine.ErrCapabilityRecordUnavailable)
		m := &installerMock{mockStore: &mockStore{}, err: fmt.Errorf("install library: %w", cause)}
		code, body, raw := installBody(t, m)
		if code != http.StatusNotImplemented || body["detail"] != "capability_admission_unavailable" {
			t.Fatalf("status %d body %s, want 501 capability_admission_unavailable", code, raw)
		}
		if strings.Contains(raw, "secret-db-name") {
			t.Errorf("the driver text reached the body: %s", raw)
		}
		if !strings.Contains(logs.String(), "secret-db-name") {
			t.Errorf("the cause was not logged: %s", logs.String())
		}
	})

	t.Run("a set that cannot be derived is a 501 that names the member and is not the record's fault", func(t *testing.T) {
		logs := captureSlog(t)
		m := &installerMock{mockStore: &mockStore{}, err: fmt.Errorf("install library: %w", &engine.LibraryMemberRequiredSetError{Name: "lib.broken", Version: 3, Err: errors.New("registry gone")})}
		code, body, raw := installBody(t, m)
		if code != http.StatusNotImplemented || body["detail"] != "capability_required_set_unavailable" {
			t.Fatalf("status %d body %s, want 501 capability_required_set_unavailable", code, raw)
		}
		if msg, _ := body["error"].(string); !strings.Contains(msg, `"lib.broken" version 3`) || !strings.Contains(msg, "fault in the server") {
			t.Errorf("the body does not name the member and call it a server fault: %s", raw)
		}
		if strings.Contains(raw, "registry gone") || !strings.Contains(logs.String(), "registry gone") {
			t.Errorf("the cause belongs in the log and not the body: body %s log %s", raw, logs.String())
		}
	})
}

func TestAnInstallSaysWhenAMembersSetWasNotJudged(t *testing.T) {
	t.Run("an unmeasured member: the deploy's payload on the 200 and one WARN per member", func(t *testing.T) {
		logs := captureSlog(t)
		m := &installerMock{mockStore: &mockStore{}, result: engine.InstallLibraryResult{
			Library: "lib", BundleVersion: "1",
			Members: []engine.InstalledLibraryMember{{Name: "lib.a", Version: 1, Exposure: engine.ExposureAuth}, {Name: "lib.b", Version: 2, Exposure: engine.ExposureAuth}},
			CapabilityCheck: &engine.CapabilityCheckPayload{Status: "unmeasured",
				Reason: `member "lib.a" version 1: component import listing not implemented; member "lib.b" version 2: component import listing not implemented`},
			UnmeasuredMembers: []engine.UnmeasuredLibraryMember{
				{Name: "lib.a", Version: 1, Reason: "component import listing not implemented"},
				{Name: "lib.b", Version: 2, Reason: "component import listing not implemented"},
			},
		}}
		code, body, raw := installBody(t, m)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, raw)
		}
		cc, _ := body["capability_check"].(map[string]any)
		if len(cc) != 2 || cc["status"] != "unmeasured" || !strings.Contains(fmt.Sprint(cc["reason"]), `member "lib.b" version 2`) {
			t.Errorf("capability_check = %v, want the deploy's {status, reason} naming both members", body["capability_check"])
		}
		warns := 0
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, "unmeasured capability set") {
				warns++
				if !strings.Contains(line, "member=lib.a") && !strings.Contains(line, "member=lib.b") {
					t.Errorf("a WARN does not name its member: %s", line)
				}
			}
		}
		if warns != 2 {
			t.Errorf("%d WARN lines, want one per unmeasured member (2): %s", warns, logs.String())
		}
	})

	t.Run("nothing unmeasured: no capability_check key and no WARN", func(t *testing.T) {
		logs := captureSlog(t)
		m := &installerMock{mockStore: &mockStore{}, result: engine.InstallLibraryResult{Library: "lib", BundleVersion: "1"}}
		code, body, raw := installBody(t, m)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, raw)
		}
		if _, present := body["capability_check"]; present {
			t.Errorf("capability_check is present on a fully judged install: %s", raw)
		}
		if strings.Contains(logs.String(), "unmeasured") {
			t.Errorf("a WARN for an install that judged everything: %s", logs.String())
		}
	})
}

// TestAnInstallChecksCapabilityAdmissionAsTheAppLogin drives the route through the real route table,
// the real store factory and the least-privilege application login, with members published as
// the operator publishes them and the REAL deriver reading their bytes. The pool record is read on
// the install's own transaction as cleat_app, which is a claim about two grants and about the table
// having no row policy: this test is what measures it.
func TestAnInstallChecksCapabilityAdmissionAsTheAppLogin(t *testing.T) {
	for _, dialect := range []string{auth.DialectPostgres, auth.DialectMSSQL} {
		dialect := dialect
		t.Run(dialect, func(t *testing.T) {
			ctx := context.Background()
			owner := testutil.TestDB(t, testutil.Dialect(dialect))
			testutil.SetupFullSchema(t, owner, testutil.Dialect(dialect))

			const capTable = "admin.registered_capabilities"
			var appDSN, driver, whoami, p1, denyRead, restoreRead, now string
			var factory engine.StoreFactory
			var edialect engine.Dialect
			switch dialect {
			case auth.DialectPostgres:
				appDSN = pgAppRoleDSN(t, owner, testutil.PostgresTestDSN())
				driver, whoami, edialect, p1, now = "postgres", `SELECT current_user`, engine.DialectPostgres, "$1", "now()"
				denyRead = `REVOKE SELECT ON admin.registered_capabilities FROM cleat_app`
				restoreRead = `GRANT SELECT ON admin.registered_capabilities TO cleat_app`
			default:
				appDSN = mssqlAppRoleDSN(t, owner, os.Getenv("CLEAT_TEST_MSSQL"))
				driver, whoami, edialect, p1, now = "sqlserver", `SELECT USER_NAME()`, engine.DialectMSSQL, "@p1", "SYSUTCDATETIME()"
				denyRead = `DENY SELECT ON admin.registered_capabilities TO cleat_app_role`
				// REVOKE, not GRANT: the DENY sits on top of the schema-level grant (a separate row), so
				// REVOKE lifts only the DENY. A GRANT would leave the DENY in force.
				restoreRead = `REVOKE SELECT ON admin.registered_capabilities FROM cleat_app_role`
			}
			app, err := sql.Open(driver, appDSN)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { app.Close() })
			if dialect == auth.DialectPostgres {
				factory = engine.NewPostgresStoreFactory(app, "public")
			} else {
				factory = engine.NewMSSQLStoreFactory(appDSN)
			}

			// PREMISE, asserted: the connection is cleat_app, and it cannot create a table.
			var me string
			if err := app.QueryRowContext(ctx, whoami).Scan(&me); err != nil || me != "cleat_app" {
				t.Fatalf("UNMEASURED: the connection is %q (%v), not cleat_app", me, err)
			}
			if _, err := app.ExecContext(ctx, `CREATE TABLE zz_5260_probe (x int)`); err == nil {
				_, _ = owner.Exec(`DROP TABLE IF EXISTS zz_5260_probe`)
				t.Fatalf("UNMEASURED: cleat_app could create a table, so it is not the least-privilege login this test exists to use")
			}

			const unserved, served = "cleat_t5260_unserved", "cleat_t5260_served"
			tenant := uuid.New()
			suffix := uuid.NewString()[:8]
			publish := func(library, bundle, name string, wasm []byte) {
				t.Helper()
				if _, err := engine.PublishLibraryBundle(ctx, owner, edialect, engine.PublishLibraryRequest{
					Library: library, BundleVersion: bundle, PublishedBy: "operator@example.com",
					Members: []engine.PublishLibraryMember{{Name: library + "." + name, Version: 1, WasmBytes: wasm, ABIVersion: 1, MinVersion: 1}},
				}); err != nil {
					t.Fatalf("UNMEASURED: publish %s@%s: %v", library, bundle, err)
				}
			}
			libs := map[string]string{
				"unserved":  "lib-5260-u-" + suffix,
				"component": "lib-5260-c-" + suffix,
				"served":    "lib-5260-s-" + suffix,
			}
			publish(libs["unserved"], "1", "core", capGuest(t, libs["unserved"]+".core", unserved))
			publish(libs["component"], "1", "comp", capComponentHeader())
			publish(libs["served"], "1", "core", capGuest(t, libs["served"]+".core", served))

			forgetRecord := func() {
				_, _ = owner.Exec(`DELETE FROM ` + capTable + ` WHERE capability_id LIKE 'call.cleat_t5260_%'`)
			}
			scoped := func(fn func(c *sql.Conn)) {
				c, err := owner.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				if dialect == auth.DialectMSSQL {
					_, _ = c.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenant.String())
				}
				fn(c)
			}
			forgetRecord()
			t.Cleanup(func() {
				_, _ = owner.Exec(restoreRead)
				forgetRecord()
				scoped(func(c *sql.Conn) {
					_, _ = c.ExecContext(ctx, `DELETE FROM tenant_library_installs WHERE tenant_id = `+p1, tenant.String())
					_, _ = c.ExecContext(ctx, `DELETE FROM workflow_defs WHERE tenant_id = `+p1, tenant.String())
				})
				for _, lib := range libs {
					_, _ = owner.Exec(`DELETE FROM library.bundle_members WHERE library = ` + sqlLit(lib))
					_, _ = owner.Exec(`DELETE FROM library.bundles WHERE library = ` + sqlLit(lib))
					_, _ = owner.Exec(`DELETE FROM library.members WHERE library = ` + sqlLit(lib))
				}
			})
			// Recorded as served the way a worker's registration records it: a served row carries no disabling source.
			if _, err := owner.ExecContext(ctx, `INSERT INTO `+capTable+` (capability_id, state, disabled_by, first_seen_at, last_seen_at) VALUES (`+p1+`, 'served', '', `+now+`, `+now+`)`, "call."+served); err != nil {
				t.Fatalf("UNMEASURED: record %s as served: %v", served, err)
			}

			api := newTestAPIServer(&mockStore{})
			api.factory = factory
			count := func(q string, args ...any) int {
				t.Helper()
				var n int
				if err := owner.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
					t.Fatalf("UNMEASURED: %q: %v", q, err)
				}
				return n
			}
			defRows := func() int {
				n := 0
				scoped(func(c *sql.Conn) {
					if err := c.QueryRowContext(ctx, `SELECT count(*) FROM workflow_defs WHERE tenant_id = `+p1, tenant.String()).Scan(&n); err != nil {
						t.Fatalf("UNMEASURED: count definitions: %v", err)
					}
				})
				return n
			}
			overrides := func() int { return count(`SELECT count(*) FROM admin.capability_admission_overrides`) }
			records := func() int { return count(`SELECT count(*) FROM ` + capTable) }
			post := func(library, body string) (int, map[string]any, string) {
				t.Helper()
				mux := registerRoutes(http.NewServeMux(), api)
				req := newPOSTAs("/api/libraries/"+library+"/install", body, tenant)
				rec := serveLibraryRead(mux, req)
				var parsed map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
				return rec.Code, parsed, rec.Body.String()
			}

			// (a) A core member importing a call nobody serves: 422 naming it, nothing written.
			code, body, raw := post(libs["unserved"], `{"bundle_version":"1"}`)
			if code != http.StatusUnprocessableEntity || body["detail"] != "library_capabilities_unmet" ||
				!strings.Contains(raw, "call."+unserved) || !strings.Contains(raw, libs["unserved"]+".core") {
				t.Fatalf("%s: (a) status %d body %s, want 422 library_capabilities_unmet naming call.%s and its member", dialect, code, raw, unserved)
			}
			if n := defRows(); n != 0 {
				t.Errorf("%s: (a) a refused install left %d definition rows", dialect, n)
			}

			// (b) The deploy's flag does not exist here: same refusal, no override recorded.
			overridesBefore := overrides()
			code, body, raw = post(libs["unserved"], `{"bundle_version":"1","allow_missing_capabilities":true}`)
			if code != http.StatusUnprocessableEntity || body["detail"] != "library_capabilities_unmet" {
				t.Errorf("%s: (b) allow_missing_capabilities changed the answer: %d %s", dialect, code, raw)
			}
			if defRows() != 0 || overrides() != overridesBefore {
				t.Errorf("%s: (b) the flag wrote definitions or an override row (overrides %d -> %d)", dialect, overridesBefore, overrides())
			}

			// (c) A component member: admitted unmeasured, WARNed, rows written, nothing recorded.
			logs := captureSlog(t)
			recordsBefore := records()
			overridesBefore = overrides()
			code, body, raw = post(libs["component"], `{"bundle_version":"1"}`)
			if code != http.StatusOK {
				t.Fatalf("%s: (c) status %d: %s", dialect, code, raw)
			}
			cc, _ := body["capability_check"].(map[string]any)
			member := libs["component"] + ".comp"
			if cc["status"] != "unmeasured" || !strings.Contains(fmt.Sprint(cc["reason"]), fmt.Sprintf("member %q version 1", member)) ||
				!strings.Contains(fmt.Sprint(cc["reason"]), "component import listing not implemented") {
				t.Errorf("%s: (c) capability_check = %v, want unmeasured naming the member and the component reason", dialect, body["capability_check"])
			}
			if n := strings.Count(logs.String(), "member="+member); n != 1 || !strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("%s: (c) %d WARN lines name the member, want exactly 1: %s", dialect, n, logs.String())
			}
			if n := defRows(); n != 1 {
				t.Errorf("%s: (c) %d definition rows, want 1: an unmeasured member is installed", dialect, n)
			}
			if records() != recordsBefore || overrides() != overridesBefore {
				t.Errorf("%s: (c) an unmeasured member wrote to the pool record or the override record", dialect)
			}

			// (d) A core member whose call IS served: 200 and no capability_check.
			code, body, raw = post(libs["served"], `{"bundle_version":"1"}`)
			if code != http.StatusOK {
				t.Fatalf("%s: (d) status %d: %s", dialect, code, raw)
			}
			if _, present := body["capability_check"]; present {
				t.Errorf("%s: (d) capability_check on a fully judged install: %s", dialect, raw)
			}
			if n := defRows(); n != 2 {
				t.Errorf("%s: (d) %d definition rows, want 2", dialect, n)
			}

			// (e) The grant taken from the login: a bundle with something to check is a 501 that
			// writes nothing, rather than an answer from a record nobody could read.
			if _, err := owner.Exec(denyRead); err != nil {
				t.Fatalf("UNMEASURED: could not take the read away: %v", err)
			}
			before := defRows()
			code, body, raw = post(libs["unserved"], `{"bundle_version":"1"}`)
			if _, err := owner.Exec(restoreRead); err != nil {
				t.Fatalf("could not give the read back: %v", err)
			}
			if code != http.StatusNotImplemented || body["detail"] != "capability_admission_unavailable" {
				t.Errorf("%s: (e) status %d body %s, want 501 capability_admission_unavailable", dialect, code, raw)
			}
			if defRows() != before {
				t.Errorf("%s: (e) a 501 left definition rows behind", dialect)
			}
			// After the restore the same install is the 422 again: the 501 was the missing grant's.
			if code, _, raw := post(libs["unserved"], `{"bundle_version":"1"}`); code != http.StatusUnprocessableEntity {
				t.Errorf("%s: (e) after the grant came back the install answered %d %s, want 422: the restore did not restore", dialect, code, raw)
			}
		})
	}
}
