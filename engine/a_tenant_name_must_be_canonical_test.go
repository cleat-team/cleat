package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// cleat#4823. uuid.Parse admits braces, a urn: prefix, 32 bare hex digits, upper case, and any two
// characters wrapped round a valid id, so "the input parses" was never the property the tenant-name sinks
// needed. They need "the input is its own canonical form". These tests drive every sink with the measured
// spellings and watch what statement, if any, reaches the database. No database is involved: a recording
// driver stands in, and a refusal means it recorded nothing.

const (
	canonU = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	canonZ = "00000000-0000-0000-0000-000000000000"
)

type canonCase struct {
	name string
	in   string
	// notUUID is true for an input uuid.Parse itself refuses; every other refused row PARSES, which is what
	// makes it a test of the new rule rather than of the old one.
	notUUID bool
}

func canonRefused() []canonCase {
	return []canonCase{
		{name: "braces", in: "{" + canonU + "}"},
		{name: "backticks", in: "`" + canonU + "`"},
		{name: "backtick-hash", in: "`" + canonU + "#"},
		{name: "space-wrapped", in: "x" + canonU + "?"},
		{name: "single quotes", in: "'" + canonU + "'"},
		{name: "upper case", in: strings.ToUpper(canonU)},
		{name: "urn", in: "urn:uuid:" + canonU},
		{name: "bare hex", in: strings.ReplaceAll(canonU, "-", "")},
		{name: "braced zero", in: "{" + canonZ + "}"},
		{name: "backticked zero", in: "`" + canonZ + "`"},
		{name: "32 zeros", in: strings.Repeat("0", 32)},
		{name: "not a uuid", in: "tenant-a", notUUID: true},
	}
}

func canonAdmitted() []string { return []string{canonU, canonZ} }

// requireRefusal asserts err is the named refusal (or a parse error for a non-UUID) and names the input.
func requireRefusal(t *testing.T, c canonCase, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: %q was admitted", c.name, c.in)
	}
	if c.notUUID {
		if errors.Is(err, errNonCanonicalTenantID) {
			t.Errorf("%s: a non-UUID should fail to parse, got the canonical-form sentinel: %v", c.name, err)
		}
	} else {
		if !errors.Is(err, errNonCanonicalTenantID) {
			t.Fatalf("%s: %q refused, but not as non-canonical: %v", c.name, c.in, err)
		}
		if c.name == "upper case" && !strings.Contains(err.Error(), canonU) {
			t.Errorf("%s: error does not name the canonical form %q: %v", c.name, canonU, err)
		}
	}
	if !strings.Contains(err.Error(), c.in) {
		t.Errorf("%s: error does not name the input %q: %v", c.name, c.in, err)
	}
}

// ---- recording driver -------------------------------------------------------------------------

var errRecorded = errors.New("recorded, not executed")

type recState struct {
	mu    sync.Mutex
	stmts []string
}

func (s *recState) add(q string) {
	s.mu.Lock()
	s.stmts = append(s.stmts, q)
	s.mu.Unlock()
}
func (s *recState) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stmts...)
}

type recDriver struct{}

var (
	recRegistryMu sync.Mutex
	recRegistry   = map[string]*recState{}
	recOnce       sync.Once
)

func (recDriver) Open(name string) (driver.Conn, error) {
	recRegistryMu.Lock()
	st := recRegistry[name]
	recRegistryMu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("recDriver: no state for %q", name)
	}
	return &recConn{st: st}, nil
}

type recConn struct{ st *recState }

func (c *recConn) Prepare(q string) (driver.Stmt, error) {
	return nil, fmt.Errorf("recConn: Prepare not supported (%q)", q)
}
func (c *recConn) Close() error              { return nil }
func (c *recConn) Begin() (driver.Tx, error) { return nil, errors.New("recConn: no transactions") }
func (c *recConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.st.add(q)
	return nil, errRecorded
}

func newRecDB(t *testing.T) (*sql.DB, *recState) {
	t.Helper()
	recOnce.Do(func() { sql.Register("cleat-tenant-name-recorder", recDriver{}) })
	name := fmt.Sprintf("rec-%d-%s", time.Now().UnixNano(), t.Name())
	st := &recState{}
	recRegistryMu.Lock()
	recRegistry[name] = st
	recRegistryMu.Unlock()
	db, err := sql.Open("cleat-tenant-name-recorder", name)
	if err != nil {
		t.Fatalf("open recorder: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		recRegistryMu.Lock()
		delete(recRegistry, name)
		recRegistryMu.Unlock()
	})
	return db, st
}

func mysqlRecFactory(t *testing.T) (*MySQLStoreFactory, *recState) {
	t.Helper()
	db, st := newRecDB(t)
	return NewMySQLStoreFactory(db, "u:p@tcp(127.0.0.1:1)/x"), st
}

func ctx5(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return c
}

// ---- MySQL ------------------------------------------------------------------------------------

func TestMySQLCreateTenantDatabaseAdmitsOnlyTheCanonicalForm(t *testing.T) {
	for _, in := range canonAdmitted() {
		f, st := mysqlRecFactory(t)
		_, err := f.CreateTenantDatabase(ctx5(t), in)
		if !errors.Is(err, errRecorded) {
			t.Fatalf("canonical %q: err = %v; want the recorder's stop", in, err)
		}
		// The pre-change formula, written out independently of MySQLTenantDatabaseName.
		want := "CREATE DATABASE IF NOT EXISTS `cleat_" + strings.ReplaceAll(in, "-", "_") + "`"
		if got := st.all(); len(got) != 1 || got[0] != want {
			t.Errorf("canonical %q: statements = %q; want exactly %q", in, got, want)
		}
	}
	for _, c := range canonRefused() {
		f, st := mysqlRecFactory(t)
		_, err := f.CreateTenantDatabase(ctx5(t), c.in)
		requireRefusal(t, c, err)
		if got := st.all(); len(got) != 0 {
			t.Errorf("%s: %q reached the database as %q", c.name, c.in, got)
		}
		if len(f.tenantDBs) != 0 {
			t.Errorf("%s: a pool was registered for a refused id", c.name)
		}
	}
}

func TestMySQLOpenIsolatedStoreAdmitsOnlyTheCanonicalForm(t *testing.T) {
	for _, in := range canonAdmitted() {
		f, st := mysqlRecFactory(t)
		_, _, err := f.OpenIsolatedStore(ctx5(t), in, 1)
		if !errors.Is(err, errRecorded) {
			t.Fatalf("canonical %q: err = %v; want the recorder's stop", in, err)
		}
		want := "CREATE DATABASE IF NOT EXISTS `cleat_" + strings.ReplaceAll(in, "-", "_") + "`"
		if got := st.all(); len(got) != 1 || got[0] != want {
			t.Errorf("canonical %q: statements = %q; want exactly %q", in, got, want)
		}
	}
	for _, c := range canonRefused() {
		f, st := mysqlRecFactory(t)
		_, _, err := f.OpenIsolatedStore(ctx5(t), c.in, 1)
		requireRefusal(t, c, err)
		if got := st.all(); len(got) != 0 {
			t.Errorf("%s: %q reached the database as %q", c.name, c.in, got)
		}
	}
}

func TestMySQLDropTenantDatabaseAdmitsOnlyTheCanonicalForm(t *testing.T) {
	for _, in := range canonAdmitted() {
		f, st := mysqlRecFactory(t)
		err := f.DropTenantDatabase(in)
		if !errors.Is(err, errRecorded) {
			t.Fatalf("canonical %q: err = %v; want the recorder's stop", in, err)
		}
		want := "DROP DATABASE IF EXISTS `cleat_" + strings.ReplaceAll(in, "-", "_") + "`"
		if got := st.all(); len(got) != 1 || got[0] != want {
			t.Errorf("canonical %q: statements = %q; want exactly %q", in, got, want)
		}
	}
	for _, c := range canonRefused() {
		f, st := mysqlRecFactory(t)
		err := f.DropTenantDatabase(c.in)
		requireRefusal(t, c, err)
		if got := st.all(); len(got) != 0 {
			t.Errorf("%s: %q reached the database as %q", c.name, c.in, got)
		}
	}
}

// A pool stored under the canonical id must survive a drop of a wrapped spelling of it. This can only
// catch a drop that renames (M7); today's code also leaves it alone, because it looks up the wrapped key.
func TestMySQLDropTenantDatabaseOfAWrappedIDLeavesTheCanonicalPoolOpen(t *testing.T) {
	f, st := mysqlRecFactory(t)
	pool, _ := newRecDB(t)
	f.tenantDBs[canonU] = newLeasedPool(pool, time.Now())

	err := f.DropTenantDatabase("{" + canonU + "}")
	if !errors.Is(err, errNonCanonicalTenantID) {
		t.Fatalf("err = %v; want the canonical-form refusal", err)
	}
	if _, ok := f.tenantDBs[canonU]; !ok {
		t.Fatal("the pool for the canonical id was removed by a drop of its braced spelling")
	}
	if err := pool.PingContext(ctx5(t)); err != nil {
		t.Fatalf("the pool for the canonical id was closed: %v", err)
	}
	if got := st.all(); len(got) != 0 {
		t.Errorf("statements recorded for a refused drop: %q", got)
	}
}

func TestMySQLOpenStoreRefusesANonCanonicalTenantBeforeAnyStatement(t *testing.T) {
	f, st := mysqlRecFactory(t)
	_, _, err := f.OpenStore(ctx5(t), "{"+canonU+"}")
	if !errors.Is(err, errNonCanonicalTenantID) {
		t.Fatalf("err = %v; want the canonical-form refusal", err)
	}
	if got := st.all(); len(got) != 0 {
		t.Errorf("statements recorded: %q", got)
	}
}

// ---- SQL Server -------------------------------------------------------------------------------

type recMSSQLConn struct {
	prepares []string
	closed   int
}

func (c *recMSSQLConn) Prepare(q string) (driver.Stmt, error) {
	c.prepares = append(c.prepares, q)
	return nil, errRecorded
}
func (c *recMSSQLConn) Close() error              { c.closed++; return nil }
func (c *recMSSQLConn) Begin() (driver.Tx, error) { return nil, errors.New("no transactions") }

type recConnector struct{ conn *recMSSQLConn }

func (r recConnector) Connect(context.Context) (driver.Conn, error) { return r.conn, nil }
func (r recConnector) Driver() driver.Driver                        { return recDriver{} }

func TestMSSQLSessionConnectorAdmitsOnlyTheCanonicalForm(t *testing.T) {
	for _, in := range canonAdmitted() {
		conn := &recMSSQLConn{}
		c := &tenantSessionConnector{Connector: recConnector{conn}, tenantID: in}
		_, err := c.Connect(ctx5(t))
		if !errors.Is(err, errRecorded) {
			t.Fatalf("canonical %q: err = %v; want the recorder's stop", in, err)
		}
		want := "EXEC sp_set_session_context @key=N'tenant_id', @value=N'" + in + "'"
		if len(conn.prepares) != 1 || conn.prepares[0] != want {
			t.Errorf("canonical %q: prepared %q; want exactly %q", in, conn.prepares, want)
		}
	}
	for _, c := range canonRefused() {
		conn := &recMSSQLConn{}
		tc := &tenantSessionConnector{Connector: recConnector{conn}, tenantID: c.in}
		_, err := tc.Connect(ctx5(t))
		requireRefusal(t, c, err)
		if len(conn.prepares) != 0 {
			t.Errorf("%s: %q reached the session-context statement as %q", c.name, c.in, conn.prepares)
		}
		if conn.closed != 1 {
			t.Errorf("%s: the connection was closed %d times; want once", c.name, conn.closed)
		}
	}
	// "" means no tenant session context and is returned unwrapped, as before.
	conn := &recMSSQLConn{}
	got, err := (&tenantSessionConnector{Connector: recConnector{conn}}).Connect(ctx5(t))
	if err != nil || got != driver.Conn(conn) || len(conn.prepares) != 0 {
		t.Errorf(`tenantID "": conn=%v err=%v prepares=%q; want the bare conn and no statement`, got, err, conn.prepares)
	}
}

// ResetSession is the second call site of the concatenated statement; it runs on every pooled reuse.
func TestMSSQLSessionResetReappliesTheCanonicalForm(t *testing.T) {
	conn := &recMSSQLConn{}
	c := &tenantSessionConn{Conn: conn, tenantID: canonU}
	if err := c.ResetSession(ctx5(t)); !errors.Is(err, errRecorded) {
		t.Fatalf("ResetSession err = %v; want the recorder's stop", err)
	}
	want := "EXEC sp_set_session_context @key=N'tenant_id', @value=N'" + canonU + "'"
	if len(conn.prepares) != 1 || conn.prepares[0] != want {
		t.Errorf("ResetSession prepared %q; want exactly %q", conn.prepares, want)
	}
}

// The canonical rows here prove only that the guard did not refuse (the dial to port 1 then fails with some
// other error); that it ADMITS them is proved by the per-dialect SQL Server run, not by this assertion.
func TestMSSQLTenantPoolsAdmitOnlyTheCanonicalForm(t *testing.T) {
	const dsn = "sqlserver://u:p@127.0.0.1:1?dial+timeout=1&connection+timeout=1"
	for _, in := range canonAdmitted() {
		f := NewMSSQLStoreFactory(dsn)
		if _, err := f.getOrCreateTenantPool(ctx5(t), in); errors.Is(err, errNonCanonicalTenantID) {
			t.Errorf("getOrCreateTenantPool refused canonical %q: %v", in, err)
		}
		if _, _, err := f.OpenIsolatedStore(ctx5(t), in, 1); errors.Is(err, errNonCanonicalTenantID) {
			t.Errorf("OpenIsolatedStore refused canonical %q: %v", in, err)
		}
	}
	for _, c := range canonRefused() {
		f := NewMSSQLStoreFactory(dsn)
		_, err := f.getOrCreateTenantPool(ctx5(t), c.in)
		requireRefusal(t, c, err)
		if len(f.tenantDBs) != 0 {
			t.Errorf("%s: a pool was registered for a refused id", c.name)
		}
		_, _, err = f.OpenIsolatedStore(ctx5(t), c.in, 1)
		requireRefusal(t, c, err)
	}
}

func TestCanonicalTenantIDNamesTheFormToUse(t *testing.T) {
	_, err := canonicalTenantID(strings.ToUpper(canonU))
	if err == nil || !strings.Contains(err.Error(), strings.ToUpper(canonU)) || !strings.Contains(err.Error(), `"`+canonU+`"`) {
		t.Fatalf("err = %v; want it to name both the input and %q", err, canonU)
	}
}
