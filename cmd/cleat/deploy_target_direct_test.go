package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
	mssql "github.com/microsoft/go-mssqldb"
)

// cleat#4878 S5: the direct MySQL and SQL Server targets, without a database.

func TestMySQLHasOneTenant(t *testing.T) {
	def := engine.DefaultTenantUUID
	other := "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	cases := []struct {
		name         string
		flag, tenant string
		wantErr      bool
		wantNote     bool
	}{
		{"nothing", "", def, false, false},
		{"the default, lower case", def, def, false, false},
		{"the default, upper case", strings.ToUpper(def), strings.ToUpper(def), false, false},
		{"another tenant by flag", other, other, true, false},
		{"another tenant by environment only", "", other, false, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, note, derr := directTenant(dialectMySQL, deployRequest{TenantFlag: c.flag, Tenant: c.tenant})
			if c.wantErr {
				if derr == nil || derr.Class != errTargetUnsupportedFlag || derr.Stage != stageSelect || derr.Advice != "" {
					t.Fatalf("got %v, want an unsupported-option refusal at stageSelect with no advice", derr)
				}
				if !strings.Contains(derr.Error(), def) {
					t.Errorf("the refusal does not name the tenant to pass: %v", derr)
				}
				return
			}
			if derr != nil || got != def {
				t.Fatalf("got tenant %q, %v; want %q", got, derr, def)
			}
			if (note != "") != c.wantNote {
				t.Errorf("note = %q, wantNote = %v", note, c.wantNote)
			}
		})
	}
}

func TestSQLServerTenantMustBeCanonical(t *testing.T) {
	const good = "3c711305-dcbc-4bd7-af7f-3c8081376e9a"
	for _, in := range []string{
		"{" + good + "}", "urn:uuid:" + good, strings.ReplaceAll(good, "-", ""), "(" + good + ")", " " + good + "x",
	} {
		if _, _, derr := directTenant(dialectMSSQL, deployRequest{Tenant: in}); derr == nil || derr.Stage != stageSelect || derr.Class != errTargetUnsupportedFlag {
			t.Errorf("tenant %q: got %v, want a stageSelect refusal", in, derr)
		}
	}
	got, _, derr := directTenant(dialectMSSQL, deployRequest{Tenant: strings.ToUpper(good)})
	if derr != nil || got != good {
		t.Errorf("an upper-case canonical tenant: got %q, %v; want %q", got, derr, good)
	}
	// PostgreSQL's tenant handling is unchanged: whatever resolveDeployTenant chose passes on.
	if got, _, derr := directTenant(dialectPostgres, deployRequest{Tenant: "anything"}); derr != nil || got != "anything" {
		t.Errorf("PostgreSQL tenant: %q, %v", got, derr)
	}
}

func TestADirectStringIsValidatedBeforeAnythingOpens(t *testing.T) {
	rec := recordOpens(t)
	const tq = "default"
	cases := []struct {
		name, dsn string
		req       deployRequest
		queue     string
		queueSet  bool
		want      string // substring of the refusal; "" means accepted
	}{
		{"MySQL, another tenant", "u:p@tcp(m)/d", deployRequest{TenantFlag: "3c711305-dcbc-4bd7-af7f-3c8081376e9a", Tenant: "3c711305-dcbc-4bd7-af7f-3c8081376e9a"}, tq, false, "MySQL has one tenant"},
		{"MySQL, no database", "u:p@tcp(m)/", deployRequest{}, tq, false, "names no database"},
		{"MySQL, password with no user", ":p@tcp(m)/d", deployRequest{}, tq, false, "no user name"},
		{"SQL Server, no database", "sqlserver://u:p@h", deployRequest{Tenant: engine.DefaultTenantUUID}, tq, false, "names no database"},
		{"SQL Server, change password", "sqlserver://u:p@h?database=d&change+password=x", deployRequest{Tenant: engine.DefaultTenantUUID}, tq, false, "change password"},
		{"an empty --task-queue", "u:p@tcp(m)/d", deployRequest{}, "  ", true, "empty queue name"},
		{"an empty --task-queue with no database", "", deployRequest{}, "", true, "empty queue name"},
		{"valid MySQL", "u:p@tcp(m)/d", deployRequest{}, tq, false, ""},
		{"valid SQL Server", "sqlserver://u:p@h?database=d", deployRequest{Tenant: engine.DefaultTenantUUID}, tq, false, ""},
		{"no database configured, dry run", "", deployRequest{}, tq, false, ""},
	}
	for _, c := range cases {
		derr := validateDirectSelection(c.dsn, c.req, c.queue, c.queueSet)
		switch {
		case c.want == "" && derr != nil:
			t.Errorf("%s: refused: %v", c.name, derr)
		case c.want != "" && (derr == nil || !strings.Contains(derr.Error(), c.want) || derr.Class != errTargetUnsupportedFlag):
			t.Errorf("%s: got %v, want an unsupported-option refusal containing %q", c.name, derr, c.want)
		}
	}
	if len(rec.got) != 0 {
		t.Errorf("validation opened %s; it must open nothing", rec)
	}
}

func TestMySQLIsOpenedWithParseTimeOnAndTheDatabaseOutOfTheBase(t *testing.T) {
	dt, derr := resolveDirectTarget("root:p%w/rd@tcp(h:3306)/cleat?tls=false&parseTime=false&timeout=1s")
	if derr != nil {
		// A password with '/' before the '@' and a '%': refused or accepted, but never rewritten wrongly.
		if !strings.Contains(derr.Error(), "could not be") {
			t.Fatalf("unexpected refusal: %v", derr)
		}
		return
	}
	cfg, err := mysql.ParseDSN(dt.MySQLDSN)
	if err != nil || !cfg.ParseTime || cfg.DBName != "cleat" {
		t.Errorf("the opened DSN: parseTime=%v db=%q err=%v, want parseTime true and db cleat", cfg != nil && cfg.ParseTime, cfg.DBName, err)
	}
	base, err := mysql.ParseDSN(dt.MySQLBaseDSN)
	if err != nil || base.DBName != "" || base.User != "root" || base.Passwd != "p%w/rd" {
		t.Errorf("the base DSN: %+v err=%v", base, err)
	}
}

func TestAuthRefusalsAreClassedByNumberNotByText(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"pq invalid password", &pq.Error{Code: "28P01"}, true},
		{"pq insufficient privilege", &pq.Error{Code: "42501"}, true},
		{"pq undefined table", &pq.Error{Code: "42P01"}, false},
		{"mysql access denied", &mysql.MySQLError{Number: 1045}, true},
		{"mysql table access denied", &mysql.MySQLError{Number: 1142}, true},
		{"mysql syntax", &mysql.MySQLError{Number: 1064}, false},
		{"mssql login failed", mssql.Error{Number: 18456}, true},
		{"mssql permission denied", mssql.Error{Number: 229}, true},
		{"mssql cannot open database", mssql.Error{Number: 4060}, true},
		{"mssql syntax", mssql.Error{Number: 102}, false},
		{"wrapped", fmt.Errorf("deploy workflow def: %w", &mysql.MySQLError{Number: 1044}), true},
		{"text only", errors.New("Access denied for user"), false},
	}
	for _, c := range cases {
		if got := classifyDBError(c.err, errTargetServerFault) == errTargetAuthRefused; got != c.want {
			t.Errorf("%s: auth refusal = %v, want %v", c.name, got, c.want)
		}
	}
	if classifyPingError(errors.New("connection refused")) != errTargetUnreachable {
		t.Error("a plain connect failure is not unreachable")
	}
}

func TestTheSuccessLineNamesOnlyAQueueTheWritePathEstablished(t *testing.T) {
	req := deployRequest{Name: "w", WASMBytes: []byte("abcd"), TaskQueue: "default"}
	line := func(res deployResult) string {
		var out, errb bytes.Buffer
		renderDeploy(&out, &errb, req, res, nil)
		return strings.SplitN(out.String(), "\n", 2)[0]
	}
	cases := []struct {
		name string
		res  deployResult
		want string
	}{
		{"PostgreSQL, today's text", deployResult{Version: 1, Outcome: deployCreated}, `Deployed workflow "w" version 1 (4 bytes) to queue "default"`},
		{"MySQL, a queue read back", deployResult{Version: 2, Outcome: deployUpdated, Dialect: dialectMySQL, QueueRead: true, TaskQueue: "gpu"}, `Deployed workflow "w" version 2 (4 bytes) to queue "gpu" (mysql)`},
		{"SQL Server, an empty queue that was read is not default", deployResult{Version: 1, Outcome: deployCreated, Dialect: dialectMSSQL, QueueRead: true, TaskQueue: ""}, `Deployed workflow "w" version 1 (4 bytes) to queue "" (mssql)`},
		{"a queue that could not be established", deployResult{Version: 1, Outcome: deployCreated, Dialect: dialectMySQL, QueueUnknown: true}, `Deployed workflow "w" version 1 (4 bytes) (mysql)`},
	}
	for _, c := range cases {
		if got := line(c.res); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.name, got, c.want)
		}
	}
}

// A refusal that names a credential-free cause is printed with its stage and class; a cause
// that holds the password is not.
func TestAScrubbedTargetKeepsStageAndClassAndDropsTheCredential(t *testing.T) {
	red, _ := redactorFor(t, "u:Zq81xKpw@tcp(h)/d")
	inner := fakeTarget(func(context.Context, deployRequest) (deployResult, error) {
		return deployResult{}, &deployError{Class: errTargetAuthRefused, Stage: stagePing, Cause: errors.New("denied for user app_Zq81xKpw"), Advice: deployDBAdvice}
	})
	_, err := (&scrubbingTarget{inner: inner, red: red}).Deploy(context.Background(), deployRequest{})
	de, ok := asDeployError(err)
	if !ok || de.Stage != stagePing || de.Class != errTargetAuthRefused || de.Advice != deployDBAdvice {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "Zq81xKpw") {
		t.Errorf("the password survived: %v", err)
	}
	// The replacement-check conflict, which holds no credential, keeps its identity.
	conflict := &engine.WorkflowDefInUseError{}
	inner2 := fakeTarget(func(context.Context, deployRequest) (deployResult, error) {
		return deployResult{}, &deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: conflict}
	})
	_, err = (&scrubbingTarget{inner: inner2, red: red}).Deploy(context.Background(), deployRequest{})
	if !errors.Is(err, engine.ErrWorkflowDefInUse) && !errors.As(err, new(*engine.WorkflowDefInUseError)) {
		t.Errorf("a credential-free conflict lost its identity: %v", err)
	}
}

type fakeTarget func(context.Context, deployRequest) (deployResult, error)

func (f fakeTarget) Deploy(ctx context.Context, r deployRequest) (deployResult, error) {
	return f(ctx, r)
}

// PQGO_DEBUG makes lib/pq print the connection settings, password included, before it dials.
func TestDeployRefusesToConnectToPostgreSQLWhilePQGODebugIsSet(t *testing.T) {
	opened := false
	tgt := &postgresTarget{ConnStr: "postgres://u:p@h/d",
		getenv: func(k string) string {
			if k == "PQGO_DEBUG" {
				return "1"
			}
			return ""
		},
		open: func(string) (*sql.DB, error) { opened = true; return nil, errors.New("must not open") }}
	_, err := tgt.Deploy(context.Background(), deployRequest{})
	de, ok := asDeployError(err)
	if !ok || de.Class != errTargetUnsupportedFlag || de.Stage != stageConnect || opened {
		t.Fatalf("got %v (opened=%v), want an unsupported-option refusal before open", err, opened)
	}
	// And a scrubbing wrapper prints it whole even though it names no secret and the DSN has none.
	red, _ := redactorFor(t, "postgres://u@h/d")
	if got := red.cause(errPQDebugSet); got != error(errPQDebugSet) {
		t.Errorf("the fixed PQGO_DEBUG text was withheld: %v", got)
	}
}

// Through the binary: a database deploy is refused before the artefact is read.
func TestADirectDeployIsValidatedBeforeTheArtefactIsRead(t *testing.T) {
	if cleatBinary == "" {
		t.Skip("cleatBinary not built (short mode)")
	}
	missing := filepath.Join(t.TempDir(), "nothing.wasm")
	run := func(args ...string) (string, int) {
		cmd := exec.Command(cleatBinary, args...)
		cmd.Env = append(os.Environ(), "CLEAT_DATABASE_URL=", "CLEAT_TENANT_ID=", "CLEAT_API=")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
		return out.String(), code
	}
	const readFailure = "Error reading WASM file"
	// Known-positive: an acceptable string reaches the file read, so the order can be seen.
	if out, _ := run("deploy", "--db", "u:p@tcp(127.0.0.1:1)/d", missing); !strings.Contains(out, readFailure) {
		t.Fatalf("control: an acceptable MySQL string did not reach the artefact read:\n%s", out)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"ambiguous", []string{"deploy", "--db", "u:p@tcp(m)/d;server=h;database=d;uid=u;pwd=p", missing}, "more than one database"},
		{"mysql:// URL", []string{"deploy", "--db", "mysql://u:p@h/d", missing}, "native form"},
		{"MySQL, another tenant", []string{"--tenant", "3c711305-dcbc-4bd7-af7f-3c8081376e9a", "deploy", "--db", "u:p@tcp(127.0.0.1:1)/d", missing}, "MySQL has one tenant"},
		{"empty --task-queue", []string{"deploy", "--db", "u:p@tcp(127.0.0.1:1)/d", "--task-queue", "", missing}, "empty queue name"},
		{"a parse failure", []string{"deploy", "--db", "u:p;server=h@unix(s)/d%zz", missing}, "MySQL connection string could not be parsed"},
	}
	for _, c := range cases {
		out, code := run(c.args...)
		if code == 0 || strings.Contains(out, readFailure) || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d, output:\n%s\nwant a refusal containing %q before the artefact is read", c.name, code, out, c.want)
		}
		if strings.Contains(out, "u:p") && c.name != "mysql:// URL" {
			// The password is `p`; the whole string must not be echoed back.
			if strings.Contains(out, "u:p@tcp") || strings.Contains(out, "server=h") {
				t.Errorf("%s: the connection string was echoed:\n%s", c.name, out)
			}
		}
	}
}

// A PostgreSQL string with no password withholds a DRIVER's message (a password file may be
// behind it), but a refusal the engine or the CLI wrote holds no credential and keeps its text
// and its identity, so the --force advice and the missing plugin names still reach the operator.
// Driven through newDeployTarget, so the redactor is the one the dispatch builds.
func TestAPasswordlessPostgreSQLStringWithholdsDriverTextOnlyNotEngineRefusals(t *testing.T) {
	run := func(de *deployError) (error, *deployError) {
		tgt, err := newDeployTarget(cliTarget{Kind: targetDatabase, Source: "--db"}, "postgres://u@h/d", nil)
		if err != nil {
			t.Fatal(err)
		}
		st, ok := tgt.(*scrubbingTarget)
		if !ok {
			t.Fatalf("dispatch returned %T", tgt)
		}
		st.inner = fakeTarget(func(context.Context, deployRequest) (deployResult, error) { return deployResult{}, de })
		_, err = st.Deploy(context.Background(), deployRequest{})
		got, _ := asDeployError(err)
		return err, got
	}

	// The replacement-check refusal: identity, text and advice survive.
	inUse := &engine.WorkflowDefInUseError{}
	err, _ := run(&deployError{Class: errTargetConflict, Stage: stageReplacementCheck, Cause: inUse})
	if !errors.Is(err, engine.ErrWorkflowDefInUse) {
		t.Errorf("the in-use refusal lost its identity: %v", err)
	}
	var out, errw bytes.Buffer
	reportDeployCheckError(&out, &errw, err)
	if !strings.Contains(errw.String(), engine.WorkflowDefInUseCLIAdvice) || strings.Contains(errw.String(), "withheld") {
		t.Errorf("the --force advice or the refusal text was lost:\n%s", errw.String())
	}

	// The plugin gate keeps the names of the missing plugins.
	unmet := fmt.Errorf("%w: missing plugin acme-notify", engine.ErrUnmetPluginDeps)
	err, _ = run(&deployError{Class: errDeployRefused, Stage: stagePluginGate, Cause: unmet})
	if !strings.Contains(err.Error(), "acme-notify") {
		t.Errorf("the missing plugin's name was withheld: %v", err)
	}

	// An artefact that cannot be encoded keeps its message.
	err, _ = run(&deployError{Class: errDeployRefused, Stage: stageSchemas, Cause: errors.New("bad schema for entry point run")})
	if !strings.Contains(err.Error(), "bad schema for entry point run") {
		t.Errorf("a schema error was withheld: %v", err)
	}

	// Known-positive: a driver's text at a connection stage is still withheld.
	err, _ = run(&deployError{Class: errTargetUnreachable, Stage: stageConnect, Cause: errors.New(`pq: relation "workflow_defs" does not exist`)})
	if strings.Contains(err.Error(), "workflow_defs") || !strings.Contains(err.Error(), "withheld") {
		t.Errorf("a driver message was not withheld: %v", err)
	}
}
