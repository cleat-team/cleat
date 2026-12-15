package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
	"github.com/go-sql-driver/mysql"
)

// cleat#4878 S5: `cleat deploy` reaches MySQL and SQL Server through the store path, against real
// servers. One top-level test per dialect, each running only when its DSN is set (CLEAT_TEST_MYSQL,
// CLEAT_TEST_MSSQL): a job without the DSN skips them by name, and the skip-ledger declares which.
// Tier 1's rest shards set both, so there a skip fails the gate.
//
// Assertions read the stage, the class, the exit-relevant fields and generated names. They never
// read cause text that could contain the CI password: the CI passwords are ordinary words (`cleat`)
// and the redactor withholds any message holding one, which is the designed fail-closed behaviour.
// assertable fails, by label, if a fragment a test is about to look for contains the password.

func randHex(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// assertable fails when fragment contains the password, because then an assertion on rendered text
// could not tell masking from absence.
func assertable(t *testing.T, password, label, fragment string) {
	t.Helper()
	if password != "" && strings.Contains(fragment, password) {
		t.Fatalf("UNMEASURED: the configured password occurs in %s, so this assertion cannot tell masking from absence", label)
	}
}

type liveDeploy struct {
	dsn    string
	name   string
	tenant string
	// tenantFlag is the raw --tenant value (MySQL's single-tenant rule reads it).
	tenantFlag string
	queue      string
	queueSet   bool
	version    int
	bytes      []byte
	force      bool
}

func (d liveDeploy) run(t *testing.T) (deployResult, error) {
	t.Helper()
	b := d.bytes
	if b == nil {
		b = s3Artifact(t, d.name, d.version, "d", time.Now().UTC().Format(time.RFC3339))
	}
	tgt, err := newDeployTarget(cliTarget{Kind: targetDatabase, Source: "--db"}, d.dsn, nil)
	if err != nil {
		return deployResult{}, err
	}
	q := d.queue
	if q == "" {
		q = "default"
	}
	tenant := d.tenant
	if tenant == "" {
		tenant = engine.DefaultTenantUUID
	}
	return tgt.Deploy(context.Background(), deployRequest{
		Name: d.name, WASMPath: t.TempDir() + "/w.wasm", WASMBytes: b, Meta: mustMeta(t, b),
		TaskQueue: q, TaskQueueSet: d.queueSet, Tenant: tenant, TenantFlag: d.tenantFlag, Force: d.force,
	})
}

// s5ArtifactNeeding is an artefact whose metadata declares a dependency on a plugin no worker ever
// registered. The gate reads the dialect's own registry table to learn that: a wrong table name is
// a server fault, never the refusal asserted below.
func s5ArtifactNeeding(t *testing.T, name, plugin string) []byte {
	t.Helper()
	m, err := wasm.WriteMetadata([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, &wasm.Metadata{
		WorkflowName: name, WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
		PluginDeps: map[string]string{plugin: "1.0.0"},
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	return m
}

func TestADirectDeployReachesMySQL(t *testing.T) {
	dsn := os.Getenv("CLEAT_TEST_MYSQL")
	if dsn == "" {
		t.Skip("CLEAT_TEST_MYSQL is not set")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatalf("UNMEASURED: CLEAT_TEST_MYSQL does not parse")
	}
	ctx := context.Background()
	root, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal("open")
	}
	defer root.Close()

	// Prepare the default tenant's database the way a worker does, so the precheck passes. The
	// tenant database name is server-global; every row this test writes carries a generated name
	// and is deleted by that name.
	base := *cfg
	base.DBName = ""
	factory := engine.NewMySQLStoreFactory(root, base.FormatDSN())
	tenantDB, err := factory.TenantDB(ctx, engine.DefaultTenantUUID)
	if err != nil {
		t.Fatalf("UNMEASURED: preparing the tenant database: %v", err)
	}
	testutil.SetupMySQLFullSchema(t, tenantDB)
	defer factory.Close()

	name := "s5my-" + randHex(t, 4)
	t.Cleanup(func() { _, _ = tenantDB.Exec(`DELETE FROM workflow_defs WHERE name = ?`, name) })
	pw := cfg.Passwd

	// (a) first deploy: created, version from the metadata, the schema default queue read back.
	res, err := liveDeploy{dsn: dsn, name: name, version: 1}.run(t)
	if err != nil || res.Outcome != deployCreated || res.Version != 1 || res.Dialect != dialectMySQL || !res.QueueRead || res.TaskQueue != "default" {
		t.Fatalf("first deploy: %+v, %v; want created v1 mysql, queue default read back", res, err)
	}
	// The row's four lifecycle columns, changed by an operator after the first deploy.
	if _, err := tenantDB.Exec(`UPDATE workflow_defs SET exposure = 'internal', gc_eligible = 1, input_validation_disabled = 1 WHERE name = ?`, name); err != nil {
		t.Fatalf("UNMEASURED: raw update: %v", err)
	}
	// (b) redeploy of different bytes with --task-queue: updated, queue written, columns carried.
	res, err = liveDeploy{dsn: dsn, name: name, version: 1, queue: "gpu", queueSet: true}.run(t)
	if err != nil || res.Outcome != deployUpdated {
		t.Fatalf("redeploy: %+v, %v; want updated", res, err)
	}
	var exposure string
	var gc, ivd bool
	var queue string
	if err := tenantDB.QueryRow(`SELECT exposure, gc_eligible, input_validation_disabled, task_queue FROM workflow_defs WHERE name = ? AND version = 1`, name).
		Scan(&exposure, &gc, &ivd, &queue); err != nil {
		t.Fatal(err)
	}
	if exposure != "internal" || !gc || !ivd {
		t.Errorf("a redeploy changed the row's lifecycle columns: exposure=%q gc_eligible=%v input_validation_disabled=%v", exposure, gc, ivd)
	}
	if queue != "gpu" {
		t.Errorf("--task-queue gpu wrote %q", queue)
	}
	// (c) redeploy without --task-queue keeps the queue and reports it.
	res, err = liveDeploy{dsn: dsn, name: name, version: 1}.run(t)
	if err != nil || !res.QueueRead || res.TaskQueue != "gpu" {
		t.Fatalf("redeploy without --task-queue: %+v, %v; want queue gpu read back", res, err)
	}
	// (d) next version when the binary carries none.
	res, err = liveDeploy{dsn: dsn, name: name, version: 0, bytes: s3Artifact(t, name, 0, "d2", "2026-12-14T00:00:00Z")}.run(t)
	if err != nil || res.Version != 2 || res.Outcome != deployCreated {
		t.Fatalf("unstamped deploy: %+v, %v; want created v2", res, err)
	}

	// (e0) plugin admission reads MySQL's registry table (registered_plugins, not admin.*).
	plug := "s5plug_" + randHex(t, 4)
	_, err = liveDeploy{dsn: dsn, name: name, version: 1, bytes: s5ArtifactNeeding(t, name, plug)}.run(t)
	if de, ok := asDeployError(err); !ok || de.Class != errDeployRefused || de.Stage != stagePluginGate {
		t.Errorf("an unregistered plugin: %v, want a deploy refusal at the plugin gate", err)
	}
	// (e) a user the server does not know is an auth refusal at the ping, and its message holds no
	// part of the password it was given.
	badUser, badPW := "s5u_"+randHex(t, 6), "s5p_"+randHex(t, 8)
	bad := *cfg
	bad.User, bad.Passwd = badUser, badPW
	_, err = liveDeploy{dsn: bad.FormatDSN(), name: name, version: 1}.run(t)
	de, ok := asDeployError(err)
	if !ok || de.Stage != stagePing || de.Class != errTargetAuthRefused {
		t.Fatalf("unknown user: %v, want an auth refusal at the ping", err)
	}
	if strings.Contains(err.Error(), badPW) || strings.Contains(err.Error(), badPW[4:]) {
		t.Errorf("the password appears in the diagnostic")
	}

	// (f) the precheck refuses a tenant database with no workflow_defs table and creates nothing.
	scratch := "s5scratch_" + randHex(t, 4)
	assertable(t, pw, "the scratch database name", scratch)
	if derr := mysqlTenantSchemaPresent(ctx, root, scratch); derr == nil || derr.Stage != stageOpenStore || derr.Class != errTargetServerFault || !strings.Contains(derr.Error(), scratch) {
		t.Errorf("precheck on a missing database: %v", derr)
	}
	var n int
	if err := root.QueryRow(`SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?`, scratch).Scan(&n); err != nil || n != 0 {
		t.Errorf("the precheck created %q (count %d, %v)", scratch, n, err)
	}

	// (g) --tenant other than the database's is refused before anything connects.
	const other = "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	_, err = liveDeploy{dsn: dsn, name: name, version: 1, tenant: other, tenantFlag: other}.run(t)
	if de, ok := asDeployError(err); !ok || de.Class != errTargetUnsupportedFlag || de.Stage != stageSelect {
		t.Errorf("--tenant %s on MySQL: %v, want an unsupported-option refusal at stageSelect", other, err)
	}
	// (h) --force passes ReplaceUnderOpenRuns; with no open run the replacement is plain.
	if res, err := (liveDeploy{dsn: dsn, name: name, version: 1, force: true}).run(t); err != nil || res.Outcome != deployUpdated {
		t.Errorf("--force deploy: %+v, %v", res, err)
	}
}

func TestADirectDeployReachesSQLServer(t *testing.T) {
	dsn := os.Getenv("CLEAT_TEST_MSSQL")
	if dsn == "" {
		t.Skip("CLEAT_TEST_MSSQL is not set")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "sqlserver" {
		t.Fatalf("UNMEASURED: CLEAT_TEST_MSSQL is not a sqlserver:// URL")
	}
	pw, _ := u.User.Password()
	ctx := context.Background()

	// The ADO form below is converted from the URL, which holds only for a URL that carries a
	// database and nothing the conversion drops. This is the assertion against the DSN actually
	// selected (not a hard-coded URL): it fails, and names only the unexpected parameters.
	if keys := unexpectedMSSQLQueryKeys(u); len(keys) > 0 {
		t.Fatalf("UNMEASURED: the selected SQL Server DSN has parameters the ADO conversion drops: %s", strings.Join(keys, ", "))
	}
	database := u.Query().Get("database")
	if database == "" {
		t.Fatal("UNMEASURED: the selected SQL Server DSN names no database")
	}
	ado := "Server=" + u.Hostname() + "," + u.Port() + ";User Id=" + u.User.Username() + ";Password=" + pw + ";Database=" + database

	plain := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, plain)
	// A plain connection sets no session tenant, so row-level security hides every row from it;
	// the admin handle is the one that can read and change them.
	admin := testutil.MSSQLAdminDB(t, plain)
	name := "s5ms-" + randHex(t, 4)
	t.Cleanup(func() { _, _ = admin.Exec(`DELETE FROM workflow_defs WHERE name = @p1`, name) })
	assertable(t, pw, "the generated workflow name", name)

	readRow := func(db *sql.DB, tenant string) (exposure string, gc, ivd bool, queue string, err error) {
		err = db.QueryRow(`SELECT exposure, gc_eligible, input_validation_disabled, task_queue FROM workflow_defs WHERE name = @p1 AND tenant_id = @p2 AND version = 1`, name, tenant).
			Scan(&exposure, &gc, &ivd, &queue)
		return
	}

	for _, form := range []struct{ label, dsn string }{{"URL", dsn}, {"ADO", ado}} {
		res, err := liveDeploy{dsn: form.dsn, name: name, version: 1}.run(t)
		if err != nil || res.Dialect != dialectMSSQL || res.Version != 1 {
			t.Fatalf("%s: deploy %+v, %v; want mssql v1", form.label, res, err)
		}
		if _, err := admin.Exec(`UPDATE workflow_defs SET exposure = 'internal', gc_eligible = 1, input_validation_disabled = 1 WHERE name = @p1`, name); err != nil {
			t.Fatalf("UNMEASURED: raw update: %v", err)
		}
		res, err = liveDeploy{dsn: form.dsn, name: name, version: 1, queue: "gpu", queueSet: true}.run(t)
		if err != nil || res.Outcome != deployUpdated {
			t.Fatalf("%s: redeploy %+v, %v; want updated", form.label, res, err)
		}
		exposure, gc, ivd, queue, err := readRow(admin, engine.DefaultTenantUUID)
		if err != nil || exposure != "internal" || !gc || !ivd || queue != "gpu" {
			t.Errorf("%s: after redeploy exposure=%q gc=%v ivd=%v queue=%q err=%v; want the row's values kept and queue gpu", form.label, exposure, gc, ivd, queue, err)
		}
		if res, err = (liveDeploy{dsn: form.dsn, name: name, version: 1}).run(t); err != nil || !res.QueueRead || res.TaskQueue != "gpu" {
			t.Errorf("%s: redeploy without --task-queue: %+v, %v; want gpu read back", form.label, res, err)
		}
		if _, err := admin.Exec(`DELETE FROM workflow_defs WHERE name = @p1`, name); err != nil {
			t.Fatal(err)
		}
	}

	// Tenant scoping: the same name and version under a second tenant is a separate row, and the
	// version chosen for an unstamped binary is read from the tenant's own rows.
	other := "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	if _, err := (liveDeploy{dsn: dsn, name: name, version: 1, tenant: other}).run(t); err != nil {
		// Some servers hold a tenants table the second tenant must exist in.
		t.Logf("deploy under a second tenant: %v", err)
	} else {
		if _, err := (liveDeploy{dsn: dsn, name: name, version: 1}).run(t); err != nil {
			t.Fatalf("default tenant deploy beside another tenant's row: %v", err)
		}
		var n int
		if err := admin.QueryRow(`SELECT COUNT(*) FROM workflow_defs WHERE name = @p1`, name).Scan(&n); err != nil || n != 2 {
			t.Errorf("rows for the name under two tenants = %d, %v; want 2", n, err)
		}
	}

	// Plugin admission reads SQL Server's registry table (admin.registered_plugins).
	plug := "s5plug_" + randHex(t, 4)
	_, err = liveDeploy{dsn: dsn, name: name, version: 1, bytes: s5ArtifactNeeding(t, name, plug)}.run(t)
	if de, ok := asDeployError(err); !ok || de.Class != errDeployRefused || de.Stage != stagePluginGate {
		t.Errorf("an unregistered plugin: %v, want a deploy refusal at the plugin gate", err)
	}

	// An unknown login is an auth refusal at the ping, with no part of the password in the text.
	bad := *u
	badPW := "s5p_" + randHex(t, 8)
	bad.User = url.UserPassword("s5u_"+randHex(t, 6), badPW)
	_, err = liveDeploy{dsn: bad.String(), name: name, version: 1}.run(t)
	de, ok := asDeployError(err)
	if !ok || de.Stage != stagePing || de.Class != errTargetAuthRefused {
		t.Fatalf("unknown login: %v, want an auth refusal at the ping", err)
	}
	if strings.Contains(err.Error(), badPW) {
		t.Errorf("the password appears in the diagnostic")
	}
	_ = ctx
}

// unexpectedMSSQLQueryKeys names (never the values) the query parameters of a sqlserver:// URL
// other than `database`, which the URL-to-ADO conversion above would drop.
func unexpectedMSSQLQueryKeys(u *url.URL) []string {
	var keys []string
	for k := range u.Query() {
		if strings.ToLower(k) != "database" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return keys
}

func TestTheADOConversionCheckNamesOnlyParameterNames(t *testing.T) {
	u, _ := url.Parse("sqlserver://sa:secretvalue@h:1433?database=d&encrypt=true&TrustServerCertificate=secretvalue2")
	got := strings.Join(unexpectedMSSQLQueryKeys(u), ",")
	if got != "TrustServerCertificate,encrypt" {
		t.Errorf("unexpected keys = %q", got)
	}
	if strings.Contains(got, "secretvalue") {
		t.Error("a parameter value was reported")
	}
}
