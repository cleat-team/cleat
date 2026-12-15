package plugin

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"testing"
)

// verDriver answers every query with one integer row, the server_version_num
// a PostgreSQL older than 16 would report. It lets the C0 refusal run without
// an old server.
type verDriver struct{ ver int64 }

func (d verDriver) Open(string) (driver.Conn, error) { return verConn(d), nil }

type verConn struct{ ver int64 }

func (c verConn) Prepare(string) (driver.Stmt, error) { return verStmt(c), nil }
func (c verConn) Close() error                        { return nil }
func (c verConn) Begin() (driver.Tx, error)           { return nil, errors.New("no tx") }

type verStmt struct{ ver int64 }

func (s verStmt) Close() error  { return nil }
func (s verStmt) NumInput() int { return -1 }
func (s verStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("no exec")
}
func (s verStmt) Query([]driver.Value) (driver.Rows, error) { return &verRows{ver: s.ver}, nil }

type verRows struct {
	ver  int64
	done bool
}

func (r *verRows) Columns() []string { return []string{"v"} }
func (r *verRows) Close() error      { return nil }
func (r *verRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.ver
	return nil
}

func TestPreconditionsRefuseBeforePostgreSQL16(t *testing.T) {
	sql.Register("plugin_ver_stub_150000", verDriver{150000})
	db, err := sql.Open("plugin_ver_stub_150000", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = checkPostgresPluginDatabasePreconditions(context.Background(), db, bootstrapRoles{App: "a", Sweep: "s"}, "public")
	var pe *PreconditionError
	if !errors.As(err, &pe) || pe.Check != "version" {
		t.Fatalf("want a version PreconditionError, got %v", err)
	}
}
