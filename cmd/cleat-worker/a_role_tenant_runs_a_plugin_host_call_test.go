//go:build cgo

package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/wasm"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const roleTenantCreatePath = "/api/admin/tenants"

func TestRoleTenantRunsAPluginHostCall(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "role_http")
	adminURL, runtimeURL, runtime, dsnFile := roleTenantTestConnections(t, db)
	store := engine.NewPostgresStore(runtime)
	resolver, err := auth.NewTenantStoreForDialect(runtime, auth.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	secret := bytes.Repeat([]byte{42}, plugin.TenantRoleSecretMinBytes)
	f, _ := buildProvisionHTTP(t, slotAround)
	f.api.tenantIsolation = isolationRole
	f.api.provisioner = tenantProvisionerFor(auth.DialectPostgres, store, resolver)
	f.api.tenantCreationGuard = newTenantCreationGuard(runtime)
	f.api.roleCreate = configureRoleTenantTest(t, runtime, dsnFile, secret)

	var logs syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	// An instrumented wrapper keeps using the installed function. Counting
	// invocations separately catches a redundant ALTER even with the same key.
	execRoleTenantSQL(t, db, `
INSERT INTO admin.orgs (org_id, name) VALUES (gen_random_uuid(), 'role test');
CREATE SEQUENCE admin.role_creation_calls MINVALUE 0 START 0;
SELECT setval('admin.role_creation_calls', 0);
ALTER FUNCTION admin.create_tenant_role(uuid, text) RENAME TO original_create_tenant_role;
CREATE FUNCTION admin.create_tenant_role(id uuid, password text) RETURNS text
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM nextval('admin.role_creation_calls');
    CASE (SELECT display_name FROM admin.tenants WHERE tenant_id = id)
    WHEN 'null role' THEN RETURN NULL;
    WHEN 'sensitive error' THEN RAISE EXCEPTION 'role fixture error %', password;
    ELSE RETURN admin.original_create_tenant_role(id, password);
    END CASE;
END;
$$;
REVOKE ALL ON FUNCTION admin.create_tenant_role(uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.create_tenant_role(uuid, text) TO cleat_app;
`)

	newTenant := func(t *testing.T) uuid.UUID {
		t.Helper()
		id := uuid.New()
		t.Cleanup(func() {
			execRoleTenantSQL(t, db, "DROP SCHEMA IF EXISTS "+pq.QuoteIdentifier(plugin.TenantSchemaName(id.String()))+" CASCADE")
			dropRoleTenantTestLogin(t, db, plugin.TenantRoleName(id.String()))
		})
		return id
	}
	post := func(id uuid.UUID, display string) *httptest.ResponseRecorder {
		*f.noted = notedTarget{}
		return doBody(f.chainFixture, http.MethodPost, roleTenantCreatePath, f.provisionKey,
			`{"tenant_id":"`+id.String()+`","org_name":"role test","display_name":"`+display+`"}`)
	}
	confirm := func(id uuid.UUID, key string, status int) {
		t.Helper()
		w := doBody(f.chainFixture, http.MethodPost, roleTenantCreatePath+"/"+id.String()+"/confirm", f.provisionKey, `{"key_id":"`+key+`"}`)
		if w.Code != status {
			t.Fatalf("confirm status = %d, want %d", w.Code, status)
		}
	}
	checkAbsent := func(t *testing.T, id uuid.UUID) {
		t.Helper()
		var present bool
		err := db.QueryRow(`SELECT EXISTS (SELECT FROM admin.tenants WHERE tenant_id = $1)
 OR EXISTS (SELECT FROM admin.tenant_api_keys WHERE tenant_id = $1)
 OR EXISTS (SELECT FROM admin.tenant_roles WHERE tenant_id = $1)
 OR EXISTS (SELECT FROM pg_roles WHERE rolname = $2)
 OR EXISTS (SELECT FROM pg_namespace WHERE nspname = $3)`,
			id.String(), plugin.TenantRoleName(id.String()), plugin.TenantSchemaName(id.String())).Scan(&present)
		if err != nil || present {
			t.Fatalf("failed create left state or could not be checked (%v)", err)
		}
	}
	checkNoLeak := func(t *testing.T, id uuid.UUID, w *httptest.ResponseRecorder) {
		t.Helper()
		password, _ := plugin.TenantRolePassword(secret, id.String())
		for _, value := range []string{password, plugin.TenantRoleName(id.String())} {
			if strings.Contains(w.Body.String(), value) || strings.Contains(logs.String(), value) {
				t.Fatal("database role credential or name reached HTTP or worker logs")
			}
		}
	}

	t.Run("provisioning connection uses the engine schema", func(t *testing.T) {
		const schema = "role_provisioning_configured"
		execRoleTenantSQL(t, db, "CREATE SCHEMA "+schema)
		provision, err := openTenantRoleProvisionDB(context.Background(), runtime, dsnFile, schema)
		if err != nil {
			t.Fatal(err)
		}
		defer provision.Close()
		var current string
		if err := provision.QueryRow("SELECT current_schema()").Scan(&current); err != nil || current != schema {
			t.Fatal("provisioning connection lost the configured engine schema")
		}
	})

	t.Run("workflow and replay", func(t *testing.T) {
		id := newTenant(t)
		w := post(id, "first")
		issued := readRoleTenantReply(t, w, http.StatusCreated)
		checkNoLeak(t, id, w)
		var registered bool
		err := db.QueryRow(`SELECT EXISTS (SELECT FROM admin.tenant_roles WHERE tenant_id = $1 AND role_name = $2)`,
			id.String(), plugin.TenantRoleName(id.String())).Scan(&registered)
		if err != nil || !registered {
			t.Fatal("the create response arrived before role registration")
		}
		if !f.noted.set || f.noted.tenant != id {
			t.Fatal("successful role create missed the tenant audit target")
		}
		w = post(id, "second")
		replayed := readRoleTenantReply(t, w, http.StatusOK)
		checkNoLeak(t, id, w)
		if issued.Key == nil || replayed.Key == nil || issued.Key.KeyID == replayed.Key.KeyID {
			t.Fatal("unconfirmed replay did not exchange the credential")
		}
		confirm(id, issued.Key.KeyID, http.StatusConflict)
		confirm(id, replayed.Key.KeyID, http.StatusOK)
		confirm(id, replayed.Key.KeyID, http.StatusOK)
		w = post(id, "third")
		if got := readRoleTenantReply(t, w, http.StatusOK); got.Key != nil {
			t.Fatal("confirmed replay issued a credential")
		}
		checkNoLeak(t, id, w)
		var calls int
		if err := db.QueryRow("SELECT last_value FROM admin.role_creation_calls").Scan(&calls); err != nil || calls != 1 {
			t.Fatalf("create-role calls = %d, want 1 (%v)", calls, err)
		}
		runRoleTenantHostCall(t, db, runtime, runtimeURL, resolver, f.chainFixture, id, replayed.Key.Secret, secret)
		if strings.Contains(logs.String(), issued.Key.Secret) || strings.Contains(logs.String(), replayed.Key.Secret) {
			t.Fatal("provisional API key reached worker logs")
		}
	})

	t.Run("configured refusals", func(t *testing.T) {
		original := f.api.roleCreate
		t.Cleanup(func() { f.api.roleCreate = original })
		id := newTenant(t)
		for _, tc := range []struct{ name, file string }{
			{"bad file", dsnFile + ".missing"},
			{"wrong database", writeRoleTenantDSN(t, testutil.PostgresTestDSN())},
			{"insufficient privilege", writeRoleTenantDSN(t, runtimeURL)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f.api.roleCreate = configureRoleTenantTest(t, runtime, tc.file, secret)
				w := post(id, "")
				assertRoleTenantFailure(t, w)
				checkNoLeak(t, id, w)
				if f.noted.set {
					t.Fatal("failed create claimed a tenant audit target")
				}
				checkAbsent(t, id)
			})
		}
		proveRoleDefinerCanCreate(t, runtime, id, secret)
		checkAbsent(t, id)
		admin, _ := url.Parse(adminURL)
		runtimeLogin, _ := url.Parse(runtimeURL)
		adminPassword, _ := admin.User.Password()
		runtimePassword, _ := runtimeLogin.User.Password()
		if strings.Contains(logs.String(), adminURL) || strings.Contains(logs.String(), runtimeURL) ||
			(adminPassword != "" && strings.Contains(logs.String(), adminPassword)) || strings.Contains(logs.String(), runtimePassword) ||
			!strings.Contains(logs.String(), "tenant role provisioning unavailable") {
			t.Fatal("setup failure did not produce a sanitized warning")
		}
	})

	t.Run("legacy repair and conflicting registration", func(t *testing.T) {
		id := newTenant(t)
		f.api.tenantIsolation = isolationRLS
		w := post(id, "legacy")
		f.api.tenantIsolation = isolationRole
		initial := readRoleTenantReply(t, w, http.StatusCreated)
		if initial.Key == nil {
			t.Fatal("legacy create did not issue a credential")
		}
		confirm(id, initial.Key.KeyID, http.StatusOK)
		body := `{"tenant_id":"` + id.String() + `","org_name":"role test"}`
		w = doBody(f.chainFixture, http.MethodPost, roleTenantCreatePath, f.adminKey, body)
		if w.Code != http.StatusConflict {
			t.Fatal("other creator replayed the legacy tenant")
		}
		var hasRole bool
		err := db.QueryRow(`SELECT EXISTS (SELECT FROM admin.tenant_roles WHERE tenant_id = $1)`, id.String()).Scan(&hasRole)
		if err != nil || hasRole {
			t.Fatal("other creator repaired the legacy tenant")
		}
		role := pq.QuoteIdentifier(plugin.TenantRoleName(id.String()))
		execRoleTenantSQL(t, db, "CREATE ROLE "+role+" LOGIN")
		assertRoleTenantFailure(t, post(id, "orphaned login"))
		execRoleTenantSQL(t, db, "DROP ROLE "+role)
		if res := readRoleTenantReply(t, post(id, "repair"), http.StatusOK); res.Key != nil || res.Tenant.DisplayName != "legacy" {
			t.Fatal("legacy repair changed the confirmed replay response")
		}
		execRoleTenantSQL(t, db, "ALTER ROLE "+role+" NOLOGIN")
		assertRoleTenantFailure(t, post(id, "broken registration"))
	})

	t.Run("concurrent create", func(t *testing.T) {
		id := newTenant(t)
		var before, after int
		if err := db.QueryRow("SELECT last_value FROM admin.role_creation_calls").Scan(&before); err != nil {
			t.Fatal(err)
		}
		fixture, _ := buildProvisionHTTP(t, nil)
		fixture.api.tenantIsolation = isolationRole
		fixture.api.provisioner = resolver
		fixture.api.tenantCreationGuard = f.api.tenantCreationGuard
		fixture.api.roleCreate = f.api.roleCreate
		replies := make(chan *httptest.ResponseRecorder, 2)
		start := make(chan struct{})
		for range 2 {
			go func() {
				<-start
				replies <- doBody(fixture.chainFixture, http.MethodPost, roleTenantCreatePath, fixture.provisionKey,
					`{"tenant_id":"`+id.String()+`","org_name":"role test"}`)
			}()
		}
		close(start)
		a, b := <-replies, <-replies
		if a.Code == http.StatusOK {
			a, b = b, a
		}
		readRoleTenantReply(t, a, http.StatusCreated)
		readRoleTenantReply(t, b, http.StatusOK)
		if err := db.QueryRow("SELECT last_value FROM admin.role_creation_calls").Scan(&after); err != nil || after != before+1 {
			t.Fatalf("competing create invoked role function %d times (%v)", after-before, err)
		}
		var live int
		if err := db.QueryRow(`SELECT count(*) FROM admin.tenant_api_keys WHERE tenant_id = $1 AND provisional AND disabled_at IS NULL`, id.String()).Scan(&live); err != nil || live != 1 {
			t.Fatalf("competing create left %d live keys (%v)", live, err)
		}
	})

	t.Run("D82", func(t *testing.T) {
		f.api.tenantCreationGuard = newTenantCreationGuard(db)
		t.Cleanup(func() { f.api.tenantCreationGuard = newTenantCreationGuard(runtime) })
		id := newTenant(t)
		if w := post(id, ""); w.Code != http.StatusConflict {
			t.Fatalf("role create on RLS-bypassing runtime = %d, want 409", w.Code)
		}
		checkAbsent(t, id)
	})

	t.Run("rollback and retry", func(t *testing.T) {
		id := newTenant(t)
		for _, display := range []string{"null role", "sensitive error"} {
			w := post(id, display)
			assertRoleTenantFailure(t, w)
			checkAbsent(t, id)
			checkNoLeak(t, id, w)
		}
		execRoleTenantSQL(t, db, `ALTER TABLE admin.tenant_api_keys ADD CONSTRAINT role_test_reject_key CHECK (NOT provisional) NOT VALID`)
		w := post(id, "after role DDL")
		execRoleTenantSQL(t, db, `ALTER TABLE admin.tenant_api_keys DROP CONSTRAINT role_test_reject_key`)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("key write failure = %d, want 500", w.Code)
		}
		checkAbsent(t, id)
		checkNoLeak(t, id, w)
		readRoleTenantReply(t, post(id, "retry"), http.StatusCreated)
	})
}

// This login can execute the SECURITY DEFINER function. Without the explicit
// login-privilege checks, the route could use it to create a role.
func proveRoleDefinerCanCreate(t *testing.T, runtime *sql.DB, id uuid.UUID, secret []byte) {
	t.Helper()
	tx, err := runtime.Begin()
	if err != nil {
		t.Fatal("could not start low-privilege control transaction")
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO admin.tenants (tenant_id, name, org_id)
SELECT $1::uuid, ($1::uuid)::text, org_id FROM admin.orgs WHERE name = 'role test'`, id.String()); err != nil {
		t.Fatalf("low-privilege control could not insert the tenant: %v", err)
	}
	password, _ := plugin.TenantRolePassword(secret, id.String())
	var role sql.NullString
	if err := tx.QueryRow(`SELECT admin.create_tenant_role($1::uuid, $2)`, id.String(), password).Scan(&role); err != nil ||
		!role.Valid || role.String != plugin.TenantRoleName(id.String()) {
		t.Fatal("low-privilege control could not provision through the SECURITY DEFINER")
	}
}

func roleTenantTestConnections(t *testing.T, db *sql.DB) (string, string, *sql.DB, string) {
	t.Helper()
	var database string
	if err := db.QueryRow("SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(testutil.PostgresTestDSN())
	if err != nil || u.Host == "" {
		t.Fatal("role HTTP test needs a PostgreSQL URL")
	}
	u.Path = "/" + database
	adminURL := u.String()
	login := "role_http_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := uuid.NewString()
	role := pq.QuoteIdentifier(login)
	execRoleTenantSQL(t, db, "CREATE ROLE "+role+" LOGIN PASSWORD "+pq.QuoteLiteral(password)+" IN ROLE cleat_app")
	t.Cleanup(func() { dropRoleTenantTestLogin(t, db, login) })
	execRoleTenantSQL(t, db, "GRANT EXECUTE ON FUNCTION pg_catalog.pg_control_system() TO "+role)
	u.User = url.UserPassword(login, password)
	runtimeURL := u.String()
	runtime, err := sql.Open("postgres", runtimeURL)
	if err != nil {
		t.Fatal("could not open runtime login")
	}
	t.Cleanup(func() { _ = runtime.Close() })
	return adminURL, runtimeURL, runtime, writeRoleTenantDSN(t, adminURL)
}

func writeRoleTenantDSN(t *testing.T, dsn string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "provision-dsn")
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func configureRoleTenantTest(t *testing.T, runtime *sql.DB, file string, secret []byte) tenantRoleCreate {
	t.Helper()
	create, closePool := configureTenantRoleCreate(context.Background(), runtime, file, "public", secret)
	t.Cleanup(closePool)
	return create
}

func execRoleTenantSQL(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("fixture statement failed: %v", err)
	}
}

func dropRoleTenantTestLogin(t *testing.T, db *sql.DB, login string) {
	t.Helper()
	var exists bool
	if err := db.QueryRow("SELECT EXISTS (SELECT FROM pg_roles WHERE rolname = $1)", login).Scan(&exists); err != nil {
		t.Fatal("could not inspect role cleanup state")
	}
	if exists {
		role := pq.QuoteIdentifier(login)
		execRoleTenantSQL(t, db, "DROP OWNED BY "+role)
		execRoleTenantSQL(t, db, "DROP ROLE "+role)
	}
}

func readRoleTenantReply(t *testing.T, w *httptest.ResponseRecorder, status int) provisionTenantResponse {
	t.Helper()
	var res provisionTenantResponse
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Tenant.TenantID == "" {
		t.Fatalf("tenant create status = %d, want %d with tenant response", w.Code, status)
	}
	return res
}

func assertRoleTenantFailure(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var res map[string]string
	if w.Code != http.StatusServiceUnavailable || json.Unmarshal(w.Body.Bytes(), &res) != nil || res["reason"] != "role_provisioning_failed" {
		t.Fatalf("configured refusal = %d, want 503 role_provisioning_failed", w.Code)
	}
}

func runRoleTenantHostCall(t *testing.T, owner, runtime *sql.DB, runtimeURL string,
	resolver *auth.TenantStore, f chainFixture, id uuid.UUID, key string, secret []byte) {
	t.Helper()
	ctx := context.Background()
	tenant := id.String()
	// Observe the session that persists the real host-call event. The
	// security-definer trigger records the login even for a tenant role.
	execRoleTenantSQL(t, owner, `
CREATE TABLE admin.role_test_event_writers (workflow_id text, login name, marker text);
CREATE FUNCTION admin.observe_role_host_call() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    INSERT INTO admin.role_test_event_writers VALUES (NEW.workflow_id, session_user, NEW.plugin_output);
    RETURN NEW;
END;
$$;
CREATE TRIGGER observe_role_host_call AFTER INSERT ON event_history
FOR EACH ROW WHEN (NEW.event_type = 'plugin_call') EXECUTE FUNCTION admin.observe_role_host_call();
`)
	pools := plugin.NewTenantPools(runtime, baseDSNFromURL(runtimeURL), 2, secret)
	t.Cleanup(pools.Close)
	store := engine.NewPostgresStore(runtime).WithTenant(tenant)
	workerLogs := &syncBuffer{}
	worker := newRealDeferPhaseWorker(t, runtime, store, workerLogs)
	worker.tenantPools = pools
	worker.storeTenantID = tenant
	worker.pluginRegistry = engine.NewPluginRegistry()
	called := false
	if err := worker.pluginRegistry.Register("role", "check", func(ctx context.Context, _ string) (string, error) {
		cc := plugin.CallContextFromContext(ctx)
		if cc == nil || cc.TenantID != tenant {
			return "", errors.New("host call lost tenant context")
		}
		roleDB, err := pools.For(ctx, cc.TenantID)
		if err != nil {
			return "", errors.New("host call could not open the tenant role pool")
		}
		var login, scope, schema string
		if err := roleDB.QueryRowContext(ctx, `SELECT session_user, current_setting('cleat.tenant_id'), current_schema()`).Scan(&login, &scope, &schema); err != nil ||
			login != plugin.TenantRoleName(tenant) || scope != tenant || schema != plugin.TenantSchemaName(tenant) {
			return "", errors.New("host call could not establish tenant login, GUC and schema")
		}
		called = true
		return `{"role_host_call":true}`, nil
	}); err != nil {
		t.Fatal(err)
	}
	const definition = "role-provisioned-host"
	module := mustWat(t, `(module
  (import "env" "plugin_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 128) "rolecheck{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $call (i32.const 128) (i32.const 4) (i32.const 132) (i32.const 5)
                      (i32.const 137) (i32.const 2) (i32.const 1024) (i32.const 256)))
    (if (i32.ne (i32.load8_u (i32.const 1024)) (i32.const 123)) (then unreachable))
    (i64.const 0)))`)
	module, err := wasm.WriteMetadata(module, &wasm.Metadata{
		WorkflowName: definition, WorkflowVersion: 1, ABIVersion: 3, MinCompatibleVersion: 2,
		Language: "rust", EntryPoints: []string{"run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.NewPostgresStore(owner).WithTenant(tenant).DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: definition, Version: 1, WASMBytes: module, ABIVersion: 3, MinVersion: 2,
	}); err != nil {
		t.Fatal(err)
	}
	f.api.store = store
	f.api.factory = engine.NewPostgresStoreFactory(runtime, "public")
	f.api.worker = worker
	mux := http.NewServeMux()
	registerRoutes(mux, f.api)
	f.handler = composeRequestChain(mux, mux, &authChain{Tenants: resolver, Operators: f.keys}, "single-tenant", f.api)
	w := doBody(f, http.MethodPost, "/api/workflows/"+definition+"/start", key, `{"entry_point":"run"}`)
	var response struct{ ID string }
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.ID == "" {
		t.Fatalf("tenant-key workflow start = %d, want 201 with run ID (%s)", w.Code, w.Body)
	}
	runExecuteWorkflow(worker, claimOne(t, ctx, store, worker.id, response.ID))
	got, err := store.GetWorkflowByID(ctx, response.ID)
	if err != nil || got == nil || got.Status != "done" || !called {
		logs := strings.ReplaceAll(workerLogs.String(), plugin.TenantRoleName(tenant), "[tenant role]")
		t.Fatalf("worker did not complete the tenant plugin host call (called=%v, error=%v): %s", called, err, logs)

	}
	var marker, login string
	err = owner.QueryRowContext(ctx, `
SELECT marker, login FROM admin.role_test_event_writers WHERE workflow_id = $1`, response.ID).Scan(&marker, &login)
	if err != nil || marker != `{"role_host_call":true}` || login != plugin.TenantRoleName(tenant) {
		logs := strings.ReplaceAll(workerLogs.String(), plugin.TenantRoleName(tenant), "[tenant role]")
		t.Fatalf("host-call marker was not persisted by the tenant role (%v): %s", err, logs)
	}
}

func TestRoleTenantReplayChecksLockedIdentity(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "role_locked")
	adminURL, _, runtime, _ := roleTenantTestConnections(t, db)
	resolver, err := auth.NewTenantStoreForDialect(runtime, auth.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	const application = "cleat_role_replay_lock_test"
	u, _ := url.Parse(adminURL)
	q := u.Query()
	q.Set("application_name", application)
	u.RawQuery = q.Encode()
	secret := bytes.Repeat([]byte{42}, plugin.TenantRoleSecretMinBytes)
	f, _ := buildProvisionHTTP(t, nil)
	f.api.tenantIsolation = isolationRole
	f.api.provisioner = resolver
	f.api.tenantCreationGuard = newTenantCreationGuard(runtime)
	f.api.roleCreate = configureRoleTenantTest(t, runtime, writeRoleTenantDSN(t, u.String()), secret)
	execRoleTenantSQL(t, db, `INSERT INTO admin.orgs (org_id, name) VALUES (gen_random_uuid(), 'locked replay')`)

	for _, tc := range []struct{ name, change, reason string }{
		{"renamed", `UPDATE admin.tenants SET name = 'changed while waiting' WHERE tenant_id = $1`, "tenant_differs"},
		{"dropped", `DELETE FROM admin.tenants WHERE tenant_id = $1`, "tenant_id_dropped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			t.Cleanup(func() {
				execRoleTenantSQL(t, db, "DROP SCHEMA IF EXISTS "+pq.QuoteIdentifier(plugin.TenantSchemaName(id.String()))+" CASCADE")
				dropRoleTenantTestLogin(t, db, plugin.TenantRoleName(id.String()))
			})
			if _, err := db.Exec(`INSERT INTO admin.tenants (tenant_id, name, org_id, created_by)
SELECT $1::uuid, ($1::uuid)::text, org_id, 'clew-service' FROM admin.orgs WHERE name = 'locked replay'`, id.String()); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec(tc.change, id.String()); err != nil {
				t.Fatal(err)
			}

			reply := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				reply <- doBody(f.chainFixture, http.MethodPost, roleTenantCreatePath, f.provisionKey,
					`{"tenant_id":"`+id.String()+`","org_name":"locked replay"}`)
			}()
			waitForRoleTenantReplayLock(t, db, application)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			w := <-reply
			var body map[string]any
			if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["reason"] != tc.reason {
				t.Fatalf("locked replay = %d, want 409 %s", w.Code, tc.reason)
			}
			var present bool
			err = db.QueryRow(`SELECT EXISTS (SELECT FROM admin.tenant_roles WHERE tenant_id = $1)
 OR EXISTS (SELECT FROM admin.tenant_api_keys WHERE tenant_id = $1)`, id.String()).Scan(&present)
			if err != nil || present {
				t.Fatalf("rejected replay wrote a role mapping or credential (%v)", err)
			}
		})
	}
}

func waitForRoleTenantReplayLock(t *testing.T, db *sql.DB, application string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		var waiting bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
WHERE datname = current_database() AND application_name = $1
AND wait_event_type = 'Lock' AND query LIKE '%FOR UPDATE%')`, application).Scan(&waiting)
		if err != nil {
			t.Fatalf("role replay did not reach its row lock: %v", err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
