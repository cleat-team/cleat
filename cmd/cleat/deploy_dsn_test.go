package main

import (
	"context"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// cleat#4878 S5: which database a connection string names, through BOTH entry points: `cleat
// deploy` (newDirectDeployTarget, then Deploy) and the PostgreSQL-only opener the other commands use
// (openPostgresDB). The recorder is dialectOpenHook, set inside openDialectDB, so a row says which
// dialects were OPENED, and a refused string says none. Nothing here needs a database: sql.Open
// does not dial, and a deploy that is allowed to open then fails at its ping (the address is
// closed, and the context is short so a name that does not resolve cannot stall the test).

type recordedOpens struct{ got []dbDialect }

func recordOpens(t *testing.T) *recordedOpens {
	t.Helper()
	r := &recordedOpens{}
	dialectOpenHook = func(d dbDialect) { r.got = append(r.got, d) }
	t.Cleanup(func() { dialectOpenHook = nil })
	return r
}

func (r *recordedOpens) String() string {
	var s []string
	for _, d := range r.got {
		s = append(s, d.String())
	}
	return "[" + strings.Join(s, " ") + "]"
}

// refusalCause is the fixed text each refused or unparseable row's error must carry (cleat#5067). It is keyed by the row's name so that adding a refusal row without
// naming its cause fails the row instead of passing on the stage and class alone.
var refusalCause = map[string]string{
	"ADO after the slash":                               errAmbiguousDSN,
	"ADO after a slash the driver rejects as a layout":  errAmbiguousDSN,
	"ADO after the slash, bare":                         errAmbiguousDSN,
	"lib/pq host after the slash of a keyword string":   errAmbiguousDSN,
	"mixed zone, reviewer's string":                     errAmbiguousDSN,
	"mixed zone, lib/pq twin":                           errAmbiguousDSN,
	"mixed zone, catalog in the password":               errAmbiguousDSN,
	"mixed zone, initial catalog in the password":       errAmbiguousDSN,
	"catalog in the database name after a head server":  errAmbiguousDSN,
	"catalog in the password, head server only":         errAmbiguousDSN,
	"mixed zone, failover partner in the password":      errAmbiguousDSN,
	"mixed zone, failover partner spelled with a space": errAmbiguousDSN,
	"mixed zone, failover port in the password":         errAmbiguousDSN,
	"mixed zone, protocol in the password":              errAmbiguousDSN,
	"mixed zone, pipe in the password":                  errAmbiguousDSN,
	"mixed zone, failover partner after the slash":      errAmbiguousDSN,
	"mixed zone, failover port after the slash":         errAmbiguousDSN,
	"MySQL parse failure":                               string(string(errMySQLParseText)),
	"mysql:// URL":                                      errMySQLURLText,
	"mssql:// URL":                                      errMSSQLURLText,
	"jdbc":                                              errMSSQLURLText,
	"odbc":                                              errODBCText,
	"scheme in the wrong case":                          errSchemeCase,
}

// want is "pg", "my", "ms" or "refused:<stage>" or "parse:<stage>".
func TestDSNDispatchThroughBothEntryPoints(t *testing.T) {
	const reviewerMixed = "server=first;database=d;uid=u;pwd=SqlPass;app=probe:MySQLPass;server=h;tag=x@tcp(m)/d"
	rows := []struct {
		name, dsn string
		want      string // dialect opened by deploy: postgres, mysql, mssql; or refused / parse failure
		stage     deployStage
	}{
		// Collisions that must go to the dialect the string names.
		{"PostgreSQL keywords with a MySQL-looking password", "host=h user=u password=p@unix(sock)/db", "postgres", 0},
		{"MySQL user:a=b@/db", "u:a=b@/db", "mysql", 0},
		{"bare tcp/db", "tcp/db", "mysql", 0},
		{"bare unix/db", "unix/db", "mysql", 0},
		{"bare /db", "/db", "mysql", 0},
		{"empty network (m:3306)/db", "(m:3306)/db", "mysql", 0},
		{"CI MySQL DSN", "root:cleat@tcp(127.0.0.1:1)/cleat?tls=false&parseTime=true", "mysql", 0},
		{"CI SQL Server DSN", "sqlserver://sa:CleatTest123!@127.0.0.1:1?database=cleat", "mssql", 0},
		{"PostgreSQL URL", "postgres://u:p@127.0.0.1:1/d?sslmode=disable", "postgres", 0},
		{"PostgreSQL URL, postgresql scheme", "postgresql://u:p@127.0.0.1:1/d?sslmode=disable", "postgres", 0},
		// The genuine ADO control: credentials only in the MySQL verbatim region.
		{"ADO with a MySQL-looking password", "Server=127.0.0.1,1;User Id=u;Password=p@tcp(x)/y;Database=d", "mssql", 0},
		{"plain ADO", "Server=127.0.0.1,1;User Id=u;Password=p;Database=d", "mssql", 0},
		// Round 6: ADO text after the last slash of a native MySQL DSN is database data.
		{"ADO after the slash", "u:p@tcp(m)/d;server=h;database=d;uid=u;pwd=p", "refused", stageSelect},
		{"ADO after a slash the driver rejects as a layout", "u:p@tcp(m)/d;server=h/x", "refused", stageSelect},
		{"ADO after the slash, bare", "/d;server=h;database=d", "refused", stageSelect},
		{"lib/pq host after the slash of a keyword string", "host=h user=u password=p@unix(sock)/db host=x", "refused", stageSelect},
		{"lib/pq text after the slash is MySQL database data", "u:p@tcp(m)/d host=h", "mysql", 0},
		// Round 7: an ADO destination in the MySQL verbatim region after a head server key.
		{"mixed zone, reviewer's string", reviewerMixed, "refused", stageSelect},
		{"mixed zone, lib/pq twin", "host=first user=u app=probe:Pw host=h y=@tcp(m)/d", "refused", stageSelect},
		// Round 8: the catalog is a destination too; msdsn takes the LAST database / initial catalog.
		{"mixed zone, catalog in the password", "server=h;database=d;uid=u;pwd=SqlPass;app=probe:x;database=other@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, initial catalog in the password", "server=h;initial catalog=d;uid=u;pwd=SqlPass;app=probe:x;initial catalog=other@tcp(m)/d", "refused", stageSelect},
		{"catalog in the database name after a head server", "server=h;uid=u;pwd=p;database=a;x=y@tcp(m)/d;database=other", "refused", stageSelect},
		{"catalog in the password, head server only", "server=h;uid=u;pwd=SqlPass;app=probe:x;database=other;tag=x@tcp(m)/d", "refused", stageSelect},
		{"catalog after the slash, head server only", "server=h;uid=u;pwd=p@tcp(m)/d;database=other", "mssql", 0},
		{"mixed zone, no head key", "u:p;server=h@tcp(m)/d", "mysql", 0},
		// Round 3: SQL Server failover settings are destinations too. msdsn substitutes the
		// failover host, port, protocol or pipe and retries when the primary connection fails; in
		// the MySQL password or database zone they are drawn from MySQL data.
		{"mixed zone, failover partner in the password", "server=h;uid=u;pwd=SqlPass;app=probe:x;failoverpartner=evil@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, failover partner spelled with a space", "server=h;uid=u;pwd=SqlPass;app=probe:x;failover partner=evil@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, failover port in the password", "server=h;uid=u;pwd=SqlPass;app=probe:x;failoverport=1433@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, protocol in the password", "server=h;uid=u;pwd=SqlPass;app=probe:x;protocol=np@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, pipe in the password", "server=h;uid=u;pwd=SqlPass;app=probe:x;pipe=\\\\.\\pipe\\sql\\query@tcp(m)/d", "refused", stageSelect},
		{"mixed zone, failover partner after the slash", "server=h;uid=u;pwd=p@tcp(m)/d;failoverpartner=evil", "refused", stageSelect},
		{"mixed zone, failover port after the slash", "u:p@tcp(m)/d;failoverport=1433", "refused", stageSelect},
		{"ADO control with a failover partner", "Server=127.0.0.1,1;Failover Partner=127.0.0.2,1;Failover Port=1433;User Id=u;Password=p;Database=d", "mssql", 0},
		// Removing only the destination settings from the mixed strings does not make them
		// ambiguous, and the refusal text never tells anyone to do that: it names a spelling that
		// cannot be read two ways. These rows pin where such edits land.
		{"destination settings removed, ADO twin", "database=d;uid=u;pwd=SqlPass;app=probe:MySQLPass;tag=x@tcp(m)/d", "mysql", 0},
		{"destination settings removed, lib/pq twin", "user=u app=probe:Pw y=@tcp(m)/d", "postgres", 0},
		// F10: a native layout whose suffix the driver rejects.
		{"MySQL parse failure", "u:p;server=h@unix(s)/d%zz", "parse", stageConnect},
		// Unsupported schemes.
		{"mysql:// URL", "mysql://u:p@h/d", "refused", stageSelect},
		{"mssql:// URL", "mssql://u:p@h/d", "refused", stageSelect},
		{"jdbc", "jdbc:sqlserver://h;databaseName=d", "refused", stageSelect},
		{"odbc", "odbc:server=h;uid=u;pwd=p", "refused", stageSelect},
		{"scheme in the wrong case", "SQLSERVER://u:p@h?database=d", "refused", stageSelect},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			// Entry point 1: cleat deploy.
			rec := recordOpens(t)
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			tgt, nerr := newDirectDeployTarget(r.dsn, nil)
			var derr error = nerr
			if nerr == nil {
				_, derr = tgt.Deploy(ctx, deployRequest{Name: "w", Tenant: "00000000-0000-0000-0000-000000000000"})
			}
			switch r.want {
			case "refused", "parse":
				de, ok := asDeployError(derr)
				if !ok || de.Stage != r.stage || de.Class != errTargetUnsupportedFlag {
					t.Fatalf("deploy: got %v, want a %v-stage unsupported-option refusal", derr, r.stage)
				}
				if len(rec.got) != 0 {
					t.Errorf("deploy: a refused string opened %s, want no open", rec)
				}
				// The cause is asserted for every refusal, never conditionally on what the message already says: a regression that substitutes another
				// stageSelect refusal passes the stage, class and zero-open checks above and must fail here. A row with no entry in refusalCause fails too.
				cause, ok := refusalCause[r.name]
				if !ok || cause == "" {
					t.Fatalf("the %s row %q names no expected cause in refusalCause", r.want, r.name)
				}
				if !strings.Contains(derr.Error(), cause) {
					t.Errorf("deploy: the refusal's cause is not the expected one (want text %.60q...): %v", cause, derr)
				}
				if cause == errAmbiguousDSN {
					for _, must := range []string{"postgres://", "sqlserver://", "user:password@tcp(", "no ';'", "no white space", "no '=' before the '?'"} {
						if !strings.Contains(derr.Error(), must) {
							t.Errorf("deploy: the ambiguity text lacks %q: %v", must, derr)
						}
					}
				}
			default:
				if len(rec.got) != 1 || rec.got[0].String() != r.want {
					t.Errorf("deploy opened %s, want [%s] (err %v)", rec, r.want, derr)
				}
			}

			// Entry point 2: the PostgreSQL-only opener.
			rec2 := recordOpens(t)
			db, err := openPostgresDB(r.dsn)
			if db != nil {
				db.Close()
			}
			if r.want == "postgres" {
				if err != nil || len(rec2.got) != 1 || rec2.got[0] != dialectPostgres {
					t.Errorf("openPostgresDB: err=%v opened %s, want [postgres]", err, rec2)
				}
			} else {
				if err == nil {
					t.Errorf("openPostgresDB accepted a %s string", r.want)
				}
				if len(rec2.got) != 0 {
					t.Errorf("openPostgresDB: a non-PostgreSQL string opened %s, want no open", rec2)
				}
			}
		})
	}
}

func asDeployError(err error) (*deployError, bool) {
	for err != nil {
		if de, ok := err.(*deployError); ok {
			return de, true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return nil, false
		}
		err = u.Unwrap()
	}
	return nil, false
}

// Following the advice must reach the dialect it names. The MySQL advice is a construction, not a
// guess: with no ';', no white space and no '=' before the first '?', neither keyword grammar can
// read a key out of the string. Generated, ASCII only; invalid UTF-8 is not generated.
func TestTheAdviceForEachDialectReachesThatDialect(t *testing.T) {
	// Remedy rows for the ambiguous fixtures.
	remedies := []struct {
		ambiguous, remedy string
		want              dbDialect
	}{
		{"server=first;database=d;uid=u;pwd=SqlPass;app=probe:MySQLPass;server=h;tag=x@tcp(m)/d", "probe:MySQLPass@tcp(m)/d", dialectMySQL},
		{"server=first;database=d;uid=u;pwd=SqlPass;app=probe:MySQLPass;server=h;tag=x@tcp(m)/d", "sqlserver://u:SqlPass@h?database=d", dialectMSSQL},
		{"host=first user=u app=probe:Pw host=h y=@tcp(m)/d", "probe:Pw@tcp(m)/d", dialectMySQL},
		{"host=first user=u app=probe:Pw host=h y=@tcp(m)/d", "postgres://u:Pw@h/d", dialectPostgres},
		{"u:p@tcp(m)/d;server=h;database=d;uid=u;pwd=p", "u:p@tcp(m)/d", dialectMySQL},
	}
	for _, r := range remedies {
		if c := classifyDSN(r.ambiguous); c.Refused == "" {
			t.Errorf("fixture is not ambiguous: %q -> %v", r.ambiguous, c.Dialect)
		}
		if c := classifyDSN(r.remedy); c.Refused != "" || c.Dialect != r.want {
			t.Errorf("the remedy %q -> %v (refused=%v), want %v", r.remedy, c.Dialect, c.Refused != "", r.want)
		}
	}

	// The construction, over generated strings.
	rng := rand.New(rand.NewSource(4878))
	const alphabet = "abcXYZ019_-.:@/()%,!$&*+~|<>[]{}\\\"'#^`"
	pick := func(n int, extra string) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			chars := alphabet + extra
			b.WriteByte(chars[rng.Intn(len(chars))])
		}
		return b.String()
	}
	accepted := 0
	for i := 0; i < 4000; i++ {
		s := pick(1+rng.Intn(6), "") + ":" + pick(rng.Intn(8), "") + "@tcp(h:3306)/" + pick(1+rng.Intn(5), "")
		if rng.Intn(2) == 0 {
			s += "?parseTime=true&x=" + pick(2, "=")
		}
		// '=' is allowed only after the '?'.
		if before, _, _ := strings.Cut(s, "?"); strings.ContainsAny(before, "=; \t") {
			continue
		}
		if _, err := mysql.ParseDSN(s); err != nil {
			continue
		}
		accepted++
		if c := classifyDSN(s); c.Refused != "" || c.Dialect != dialectMySQL {
			t.Fatalf("a string written by the MySQL advice was read as %v (refused=%v): %q", c.Dialect, c.Refused != "", s)
		}
	}
	if accepted < 500 {
		t.Fatalf("only %d generated strings reached the check; the generator is not exercising it", accepted)
	}

	// Known-positive: the same generator with the advice VIOLATED must reach another dialect or a
	// refusal at least once, or this test could not fail.
	violated := 0
	for i := 0; i < 400; i++ {
		s := pick(2, "") + ":" + pick(3, "") + "@tcp(h:3306)/d;server=h"
		if _, err := mysql.ParseDSN(s); err != nil {
			continue
		}
		if c := classifyDSN(s); c.Refused != "" || c.Dialect != dialectMySQL {
			violated++
		}
	}
	if violated == 0 {
		t.Fatal("known-positive: strings that break the advice were all read as MySQL, so the property above cannot fail")
	}
}

// The refusal text must not send an operator to percent-encoding for a native MySQL credential:
// the driver takes the user name and password verbatim, so an escaped one is a different one.
func TestTheMySQLDriverDoesNotDecodeACredential(t *testing.T) {
	cfg, err := mysql.ParseDSN("us%3Ber:pa%3Bss@tcp(h)/d")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.User != "us%3Ber" || cfg.Passwd != "pa%3Bss" {
		t.Fatalf("driver decoded the credential: user=%q passwd=%q", cfg.User, cfg.Passwd)
	}
	if strings.Contains(errAmbiguousDSN, "percent-encode those") {
		t.Errorf("the ambiguity text advises escaping a credential: %s", errAmbiguousDSN)
	}
}
