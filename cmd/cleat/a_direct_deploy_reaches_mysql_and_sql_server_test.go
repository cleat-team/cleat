package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
	"github.com/go-sql-driver/mysql"
	"github.com/microsoft/go-mssqldb/msdsn"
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

// msdsnEncryptField is msdsn.Config's encryption-mode field, looked up by name. It is spelled in two
// halves because scripts/check-dead-exports.sh greps whole words tree-wide: a literal selector of that
// name would count as a caller of the unrelated engine method of the same name and take it off the
// baseline.
const msdsnEncryptField = "Encrypt" + "ion"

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
	tgt, err := newDirectDeployTarget(d.dsn, nil)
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
	// Cleanups run last-registered first: the row deletion below runs before the factory closes,
	// which runs before the root pool closes. A deferred Close would run before every cleanup.
	t.Cleanup(func() { root.Close() })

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
	// Plugin admission reads the registry in the database the DSN names, not the tenant's, so a
	// fresh service needs the shipped schema there too (idempotent where it already holds it).
	testutil.SetupMySQLFullSchema(t, root)
	t.Cleanup(func() { factory.Close() })

	name := "s5my-" + randHex(t, 4)
	t.Cleanup(func() {
		if _, err := tenantDB.Exec(`DELETE FROM workflow_defs WHERE name = ?`, name); err != nil {
			t.Errorf("the test's rows named %q were left on the shared server: %v", name, err)
		}
	})
	pw := cfg.Passwd

	t.Cleanup(func() {
		if _, err := tenantDB.Exec(`DELETE FROM workflow_defs WHERE name IN (?, ?, ?)`, name+"-memory", name+"-memory-cap", name+"-memory-min"); err != nil {
			t.Errorf("cleanup memory definitions: %v", err)
		}
	})
	t.Run("memory_limit", func(t *testing.T) {
		testDirectDeployMemory(t, dsn, name+"-memory", func(name string) (int, error) {
			var got int
			err := tenantDB.QueryRow(`SELECT max_memory_mb FROM workflow_defs WHERE name = ? AND version = 1`, name).Scan(&got)
			return got, err
		})
	})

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

// directDeploySQLServerFixtureKeys is the set of query keys Tier 1's CLEAT_TEST_MSSQL fixture carries
// (lowercase). It holds the non-TLS settings cleat#4878 allowed; a TLS setting is deliberately absent, so
// a fixture that gains one is reported rather than silently tested as a different connection.
var directDeploySQLServerFixtureKeys = map[string]bool{
	"database":           true,
	"app name":           true,
	"connection timeout": true,
	"dial timeout":       true,
	"keepalive":          true,
	"log":                true,
	"packet size":        true,
}

// unexpectedQueryKeys returns the sorted, lower-cased names of u's query keys that are not in allowed.
// It returns names only: a value (a password, a certificate path) never reaches a failure message.
func unexpectedQueryKeys(u *url.URL, allowed map[string]bool) []string {
	var names []string
	for k := range u.Query() {
		if lk := strings.ToLower(k); !allowed[lk] {
			names = append(names, lk)
		}
	}
	sort.Strings(names)
	return names
}

func TestUnexpectedQueryKeysNamesOnlyKeys(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	for k := range directDeploySQLServerFixtureKeys {
		u := parse("sqlserver://sa:s3cr3t-pw@h:1433?" + url.QueryEscape(k) + "=x")
		if got := unexpectedQueryKeys(u, directDeploySQLServerFixtureKeys); len(got) != 0 {
			t.Errorf("allowed key %q was reported: %v", k, got)
		}
	}
	// The TLS names the driver accepts, canonical and ADO-alias forms (go-mssqldb v1.12.0, msdsn/conn_str.go).
	for _, k := range []string{
		"servercertificate", "encrypt", "trustservercertificate", "certificate", "hostnameincertificate", "tlsmin",
		"trust server certificate", "server certificate", "host name in certificate",
	} {
		u := parse("sqlserver://sa:s3cr3t-pw@h:1433?database=cleat&" + url.QueryEscape(k) + "=s3cr3t-value")
		got := unexpectedQueryKeys(u, directDeploySQLServerFixtureKeys)
		if len(got) != 1 || got[0] != k {
			t.Errorf("TLS key %q: reported %v, want exactly [%q]", k, got, k)
		}
		if strings.Contains(strings.Join(got, ","), "s3cr3t") {
			t.Errorf("TLS key %q: a value reached the reported names: %v", k, got)
		}
	}
	// Mixed case is reported lower-cased, sorted, and a value never appears.
	u := parse("sqlserver://sa:pw@h?Database=cleat&ServerCertificate=/etc/x.pem&ENCRYPT=disable")
	if got := strings.Join(unexpectedQueryKeys(u, directDeploySQLServerFixtureKeys), ","); got != "encrypt,servercertificate" {
		t.Errorf("mixed-case keys reported %q, want %q", got, "encrypt,servercertificate")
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

	database := u.Query().Get("database")
	if database == "" {
		t.Fatal("UNMEASURED: the selected SQL Server DSN names no database")
	}
	// Tier 1's selected DSN (the fixture CI sets, GITHUB_ACTIONS=true) carries only keys from
	// directDeploySQLServerFixtureKeys. Any other key, TLS ones included (encrypt, trustservercertificate,
	// servercertificate, certificate, hostnameincertificate, tlsmin and the driver's ADO aliases), makes
	// the fixture something this test did not measure, and is reported by name only, never by value. A
	// local DSN is a developer's own and may carry ordinary options such as encrypt=disable: it skips
	// this check and keeps the general conversion comparison below.
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if names := unexpectedQueryKeys(u, directDeploySQLServerFixtureKeys); len(names) > 0 {
			t.Fatalf("UNMEASURED: the selected SQL Server DSN carries query keys outside the Tier 1 fixture's set: %s", strings.Join(names, ", "))
		}
	} else {
		t.Logf("the selected SQL Server DSN is a local one (GITHUB_ACTIONS is not true): the Tier 1 fixture key check is skipped; the URL-to-ADO conversion comparison still runs")
	}
	// The ADO form carries every setting of the URL, each value quoted, and is then read back with
	// the driver's own parser and compared with the URL's reading: a setting the conversion drops
	// or alters fails here instead of silently testing a different connection.
	ado, err := adoFromSQLServerURL(u)
	if err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	if c := classifyDSN(ado); c.Dialect != dialectMSSQL {
		t.Fatalf("UNMEASURED: the ADO form of the selected DSN is not classified as SQL Server (%+v)", c)
	}
	if err := sameMSSQLSettings(dsn, ado); err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}

	plain := testutil.MSSQLTestDB(t)
	testutil.SetupMSSQLFullSchema(t, plain)
	// A plain connection sets no session tenant, so row-level security hides every row from it;
	// the admin handle is the one that can read and change them.
	admin := testutil.MSSQLAdminDB(t, plain)
	name := "s5ms-" + randHex(t, 4)
	t.Cleanup(func() { _, _ = admin.Exec(`DELETE FROM workflow_defs WHERE name = @p1`, name) })
	assertable(t, pw, "the generated workflow name", name)

	t.Cleanup(func() {
		if _, err := admin.Exec(`DELETE FROM workflow_defs WHERE name IN (@p1, @p2, @p3)`, name+"-memory", name+"-memory-cap", name+"-memory-min"); err != nil {
			t.Errorf("cleanup memory definitions: %v", err)
		}
	})
	t.Run("memory_limit", func(t *testing.T) {
		testDirectDeployMemory(t, dsn, name+"-memory", func(name string) (int, error) {
			var got int
			err := admin.QueryRow(`SELECT max_memory_mb FROM workflow_defs WHERE name = @p1 AND tenant_id = @p2 AND version = 1`, name, engine.DefaultTenantUUID).Scan(&got)
			return got, err
		})
	})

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

	// Tenant scoping. The default tenant holds v1 and v5 of the name; a second tenant holds v1.
	// The same name and version under the second tenant is a separate row, and an unstamped
	// binary takes the next version from ITS OWN tenant's rows: 2 in the second tenant (the
	// default tenant's v5 is invisible there) and 6 in the default one.
	other := "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	for _, d := range []liveDeploy{
		{dsn: dsn, name: name, version: 1},
		{dsn: dsn, name: name, version: 5},
		{dsn: dsn, name: name, version: 1, tenant: other},
	} {
		if _, err := d.run(t); err != nil {
			t.Fatalf("deploy of v%d under tenant %q: %v", d.version, d.tenant, err)
		}
	}
	var n int
	if err := admin.QueryRow(`SELECT COUNT(*) FROM workflow_defs WHERE name = @p1`, name).Scan(&n); err != nil || n != 3 {
		t.Errorf("rows for the name under two tenants = %d, %v; want 3 (v1 and v5, and the other tenant's v1)", n, err)
	}
	unstamped := func(label string) []byte {
		return s3Artifact(t, name, 0, label, time.Now().UTC().Format(time.RFC3339Nano))
	}
	if res, err := (liveDeploy{dsn: dsn, name: name, tenant: other, bytes: unstamped("u1")}).run(t); err != nil || res.Version != 2 || res.Outcome != deployCreated {
		t.Errorf("unstamped deploy under the second tenant: %+v, %v; want created v2 (its own highest is 1)", res, err)
	}
	if res, err := (liveDeploy{dsn: dsn, name: name, bytes: unstamped("u2")}).run(t); err != nil || res.Version != 6 || res.Outcome != deployCreated {
		t.Errorf("unstamped deploy under the default tenant: %+v, %v; want created v6 (its own highest is 5)", res, err)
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

// adoQuote writes v as an ADO value the SQL Server driver reads back unchanged: always
// double-quoted, with a double quote inside doubled.
func adoQuote(v string) string { return `"` + strings.ReplaceAll(v, `"`, `""`) + `"` }

// adoFromSQLServerURL spells every setting of a sqlserver:// URL as an ADO string.
func adoFromSQLServerURL(u *url.URL) (string, error) {
	pw, hasPW := u.User.Password()
	if u.User == nil || !hasPW || u.Hostname() == "" {
		return "", fmt.Errorf("the selected SQL Server DSN has no user, password or host")
	}
	server := u.Hostname()
	if u.Port() != "" {
		server += "," + u.Port()
	}
	parts := []string{"Server=" + adoQuote(server), "User Id=" + adoQuote(u.User.Username()), "Password=" + adoQuote(pw)}
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, k+"="+adoQuote(v))
		}
	}
	return strings.Join(parts, ";"), nil
}

// sameMSSQLSettings reports (naming settings, never values) whether two connection strings give
// the driver the same user, password, host, port, database and encryption.
func sameMSSQLSettings(a, b string) error {
	ca, err := msdsn.Parse(a)
	if err != nil {
		return fmt.Errorf("the URL form does not parse")
	}
	cb, err := msdsn.Parse(b)
	if err != nil {
		return fmt.Errorf("the ADO form does not parse")
	}
	var diff []string
	for _, f := range []struct {
		name string
		same bool
	}{
		{"user", ca.User == cb.User}, {"password", ca.Password == cb.Password}, {"host", ca.Host == cb.Host},
		{"port", ca.Port == cb.Port}, {"database", ca.Database == cb.Database}, {"encrypt", reflect.ValueOf(ca).FieldByName(msdsnEncryptField).Interface() == reflect.ValueOf(cb).FieldByName(msdsnEncryptField).Interface()},
		{"trust server certificate", (ca.TLSConfig == nil) == (cb.TLSConfig == nil) &&
			(ca.TLSConfig == nil || ca.TLSConfig.InsecureSkipVerify == cb.TLSConfig.InsecureSkipVerify)},
	} {
		if !f.same {
			diff = append(diff, f.name)
		}
	}
	if len(diff) > 0 {
		return fmt.Errorf("the ADO form differs from the URL in: %s", strings.Join(diff, ", "))
	}
	return nil
}

// A URL whose user name and password hold characters that ADO treats specially converts to an ADO
// string that gives the driver the same credentials.
func TestTheADOConversionKeepsCredentialsWithSpecialCharacters(t *testing.T) {
	u := &url.URL{Scheme: "sqlserver", User: url.UserPassword(`us;er"x`, `p;w"d'=x y`), Host: "h:1433",
		RawQuery: url.Values{"database": {"d"}, "encrypt": {"disable"}, "TrustServerCertificate": {"true"}}.Encode()}
	ado, err := adoFromSQLServerURL(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := sameMSSQLSettings(u.String(), ado); err != nil {
		t.Errorf("%v", err)
	}
	if c := classifyDSN(ado); c.Dialect != dialectMSSQL {
		t.Errorf("classified as %+v, want SQL Server", c)
	}
	// Negative control: a conversion that drops a setting is reported.
	if err := sameMSSQLSettings(u.String(), strings.Replace(ado, `;encrypt="disable"`, "", 1)); err == nil {
		t.Error("a dropped encrypt setting was not reported")
	}
}
