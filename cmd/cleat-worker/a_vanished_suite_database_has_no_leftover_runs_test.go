package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4462: a suite database can now be dropped by another process's sweep
// between the ready-run guard's listing and its connect. That is a database
// with no runs, not a scan that could not look.
func TestAVanishedSuiteDatabaseHasNoLeftoverRuns(t *testing.T) {
	// Gates on the package's shared suite database, so this skips exactly where
	// the rest of the package does, and creates no database of its own.
	testutil.SuiteTestDB(t, "cleat_worker")
	base := testutil.PostgresTestDSN()

	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	name := "cleat_test_cleat_worker_never_created_" + hex.EncodeToString(b[:])

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Positive control: the name is genuinely absent from the server.
	admin, err := sql.Open("postgres", base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var exists bool
	if err := admin.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		t.Fatalf("checking that %s is absent: %v", name, err)
	}
	if exists {
		t.Fatalf("%s exists; the probe needs a name that does not", name)
	}

	got, err := leftoverRunsIn(ctx, base, name)
	if err != nil {
		t.Fatalf("a listed database that no longer exists failed the scan: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("a database that does not exist reported runs: %v", got)
	}
}
