package main

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// verDriver4879 answers every query with one integer row, the server_version_num
// a PostgreSQL older than 16 would report. It lets the C0 refusal run without
// an old server.
type verDriver4879 struct{ ver int64 }

func (d verDriver4879) Open(string) (sqldriver.Conn, error) { return verConn4879(d), nil }

type verConn4879 struct{ ver int64 }

func (c verConn4879) Prepare(string) (sqldriver.Stmt, error) { return verStmt4879(c), nil }
func (c verConn4879) Close() error                           { return nil }
func (c verConn4879) Begin() (sqldriver.Tx, error)           { return nil, errors.New("no tx") }

type verStmt4879 struct{ ver int64 }

func (s verStmt4879) Close() error  { return nil }
func (s verStmt4879) NumInput() int { return -1 }
func (s verStmt4879) Exec([]sqldriver.Value) (sqldriver.Result, error) {
	return nil, errors.New("no exec")
}
func (s verStmt4879) Query([]sqldriver.Value) (sqldriver.Rows, error) {
	return &verRows4879{ver: s.ver}, nil
}

type verRows4879 struct {
	ver  int64
	done bool
}

func (r *verRows4879) Columns() []string { return []string{"v"} }
func (r *verRows4879) Close() error      { return nil }
func (r *verRows4879) Next(dest []sqldriver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.ver
	return nil
}

func TestRuntimeRoleCheckRefusesBeforePostgreSQL16(t *testing.T) {
	sql.Register("worker_ver_stub_150000", verDriver4879{150000})
	db, err := sql.Open("worker_ver_stub_150000", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = checkPluginRuntimeRole(context.Background(), db, "public", runtimeRoles{App: "a", Sweep: "s"}, false)
	if err == nil || !strings.Contains(err.Error(), "needs PostgreSQL 16 or later") {
		t.Fatalf("want the PostgreSQL 16 refusal, got %v", err)
	}
}
