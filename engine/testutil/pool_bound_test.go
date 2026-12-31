package testutil

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
	"time"
)

// cleat#5307: TestDB hands back a pool no caller closes (244 of them, measured by the scan in the PR),
// and a scheduled `-race` run accumulated 72 of them -- 78 idle connections -- until PostgreSQL refused
// a restricted login with 53300. These pin that such a pool gives its idle connections back.

// fakeConnector opens connections that do nothing, so a pool's idle bookkeeping can be watched
// without a database.
type fakeConnector struct{}

func (fakeConnector) Connect(context.Context) (driver.Conn, error) { return fakeConn{}, nil }
func (fakeConnector) Driver() driver.Driver                        { return fakeDriver{} }

type fakeDriver struct{}

func (fakeDriver) Open(string) (driver.Conn, error) { return fakeConn{}, nil }

type fakeConn struct{}

func (fakeConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (fakeConn) Close() error                        { return nil }
func (fakeConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

// waitForIdleReap polls until db holds no idle connection and the pool's cleaner (not a Close) has
// closed at least one, and reports whether that happened within 2*testPoolIdle.
func waitForIdleReap(db *sql.DB) bool {
	deadline := time.Now().Add(2 * testPoolIdle)
	for time.Now().Before(deadline) {
		if s := db.Stats(); s.Idle == 0 && s.MaxIdleTimeClosed >= 1 {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func TestBoundTestPoolReapsIdleConnections(t *testing.T) {
	db := sql.OpenDB(fakeConnector{})
	defer db.Close()
	boundTestPool(db)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil { // returns the connection to the pool, idle
		t.Fatal(err)
	}
	if s := db.Stats(); s.Idle != 1 {
		t.Fatalf("setup: want one idle connection, got %+v", s)
	}
	if !waitForIdleReap(db) {
		t.Fatalf("an idle connection outlived 2*%s in a bounded pool: %+v", testPoolIdle, db.Stats())
	}
}

func TestTestDBPoolReleasesIdleConnections(t *testing.T) {
	db := TestDB(t, DialectPostgres)
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	if !waitForIdleReap(db) {
		t.Fatalf("a TestDB pool kept an idle connection past 2*%s, so a test that never closes it holds a server slot to the end of the run: %+v", testPoolIdle, db.Stats())
	}
}
