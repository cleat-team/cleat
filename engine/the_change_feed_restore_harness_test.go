package engine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Use the same pinned mirror image as Tier 1 so restore tests can reuse its
// service image and do not depend on Docker Hub pulls in other jobs.
const restoreImage = "mirror.gcr.io/library/postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b"
const restoreTenant = "00000000-0000-0000-0000-000000000000"

// restoreCluster names only a container started by this test.
type restoreCluster struct{ name, dsn string }

// READ: unlike bootstrapScratchDB, this harness never resolves a shared test DSN.
// It applies the shipped migrations to A and restores A's dump into B.
func startRestoreCluster(t *testing.T, suffix string) *restoreCluster {
	t.Helper()
	if testing.Short() {
		t.Skip("short mode: restore scenarios start postgres containers")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skipf("docker unavailable: %v", err)
	}
	imageCtx, cancelImage := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancelImage()
	if err := exec.CommandContext(imageCtx, "docker", "image", "inspect", restoreImage).Run(); err != nil {
		if out, err := exec.CommandContext(imageCtx, "docker", "pull", restoreImage).CombinedOutput(); err != nil {
			t.Skipf("image unavailable: %v: %s", err, out)
		}
	}
	name := fmt.Sprintf("cleat-cleat-4553-s3c-restore-test-%d-%d-%s", os.Getpid(), time.Now().UnixNano(), suffix)
	if session := os.Getenv("CLEW_SESSION"); session != "" {
		name += "-" + session
	}
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "rm", "-f", "-v", name).CombinedOutput(); err != nil {
			t.Errorf("remove %s: %v: %s", name, err, out)
		}
	})
	dockerRestoreCommand(t, "run", "-d", "--name", name, "--label", "cleat.test=4553-restore", "--label", fmt.Sprintf("cleat.test.pid=%d", os.Getpid()), "-e", "POSTGRES_USER=cleat", "-e", "POSTGRES_PASSWORD=cleat", "-e", "POSTGRES_DB=cleat", "-p", "127.0.0.1::5432", restoreImage)
	t.Logf("started %s (%s)", name, restoreImage)
	readyCtx, cancelReady := context.WithTimeout(context.Background(), time.Minute)
	defer cancelReady()
	for {
		out, _ := exec.CommandContext(readyCtx, "docker", "logs", name).CombinedOutput()
		if strings.Count(string(out), "database system is ready to accept connections") >= 2 && exec.CommandContext(readyCtx, "docker", "exec", name, "pg_isready", "-U", "cleat").Run() == nil {
			break
		}
		if readyCtx.Err() != nil {
			t.Fatalf("waiting for final postgres startup in %s: %s", name, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	port := strings.TrimSpace(string(dockerRestoreCommand(t, "port", name, "5432/tcp")))
	port = strings.TrimPrefix(port, "5432/tcp -> ")
	host, _, err := net.SplitHostPort(port)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("unexpected docker port for %s: %q", name, port)
	}
	return &restoreCluster{name: name, dsn: "postgres://cleat:cleat@" + port + "/cleat?sslmode=disable"}
}

func dockerRestoreCommand(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Logf("docker %s stderr: %s", args[0], stderr.String())
	}
	return out
}

func restoreStore(t *testing.T, dsn string) (*PostgresStore, *sql.DB) {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	return NewPostgresStore(db).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), db
}

func applyShippedMigrations(t *testing.T, db *sql.DB) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), "SET search_path = public, pg_temp"); err != nil {
		t.Fatal(err)
	}
	dir := migrationsDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = conn.ExecContext(context.Background(), string(data)); err != nil {
			t.Fatalf("migration %s: %v", e.Name(), err)
		}
	}
}

// A database-level pg_dump includes grants to these cluster-wide roles.
// Provision the roles on the target before replaying the grants.
func createRestoreRoles(t *testing.T, db *sql.DB) {
	t.Helper()
	restoreExec(t, db, `CREATE ROLE cleat_app NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
 CREATE ROLE cleat_dispatcher NOLOGIN BYPASSRLS;
 CREATE ROLE cleat_sweep NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
 CREATE ROLE cleat_library_publisher NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
 CREATE ROLE cleat_coverage_publisher NOLOGIN;
 CREATE ROLE cleat_coverage_mark_writer NOLOGIN;
 CREATE ROLE cleat_tenant_00000000_0000_0000_0000_000000000000 LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;`)
}
func restoreExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := db.ExecContext(ctx, q, args...); err != nil {
		t.Fatalf("SQL %s (args %v): %v", q, args, err)
	}
}
func burnXids(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	restoreExec(t, db, `CREATE OR REPLACE PROCEDURE public.cleat_restore_burn(p_n int) LANGUAGE plpgsql AS $$ BEGIN FOR i IN 1..p_n LOOP PERFORM pg_current_xact_id(); COMMIT; END LOOP; END $$`)
	start := time.Now()
	restoreExec(t, db, "CALL public.cleat_restore_burn($1)", n)
	t.Logf("burned %d xids in %s", n, time.Since(start))
}
func clusterBound(t *testing.T, db *sql.DB) (bound, hi uint64) {
	t.Helper()
	if err := db.QueryRow("SELECT pg_snapshot_xmin(pg_current_snapshot())::text, pg_snapshot_xmax(pg_current_snapshot())::text").Scan(&bound, &hi); err != nil {
		t.Fatal(err)
	}
	return
}
func markOf(t *testing.T, db *sql.DB) (x uint64, seq int64, ok bool) {
	t.Helper()
	err := db.QueryRow("SELECT low_water_xid::text,low_water_seq FROM workflow_change_marks WHERE tenant_id=$1", restoreTenant).Scan(&x, &seq)
	if err == sql.ErrNoRows {
		return 0, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return x, seq, true
}
func maxRowXid(t *testing.T, db *sql.DB, id string) uint64 {
	t.Helper()
	xs := rowXids(t, db, id)
	if len(xs) == 0 {
		t.Fatal("no feed rows")
	}
	return xs[len(xs)-1]
}
func rowXidCounts(t *testing.T, db *sql.DB, bound uint64) (below, above int) {
	t.Helper()
	// READ: engine/store_change_feed_sweep.go compares xid8 via a text cast.
	if err := db.QueryRow("SELECT count(*) FILTER (WHERE xid < $1::text::xid8), count(*) FILTER (WHERE xid >= $1::text::xid8) FROM workflow_changes", strconv.FormatUint(bound, 10)).Scan(&below, &above); err != nil {
		t.Fatal(err)
	}
	return
}
func waitBoundPast(t *testing.T, db *sql.DB, x uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		b, h := clusterBound(t, db)
		if b > x {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("PRECONDITION: bound %d (hi %d) did not pass %d", b, h, x)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
func dumpCluster(t *testing.T, c *restoreCluster) []byte {
	t.Helper()
	return dockerRestoreCommand(t, "exec", c.name, "pg_dump", "-U", "cleat", "-Fc", "-d", "cleat")
}
func restoreDump(t *testing.T, c *restoreCluster, dump []byte, dbName string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", c.name, "pg_restore", "-U", "cleat", "-d", dbName, "--exit-on-error")
	cmd.Stdin = bytes.NewReader(dump)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("restore %s: %v: %s", dbName, err, out)
	} else if len(out) > 0 {
		t.Logf("restore %s output: %s", dbName, out)
	}
}
func feedIdentity(t *testing.T, db *sql.DB) string {
	t.Helper()
	id, refused, err := probeChangeFeedIdentity(context.Background(), db)
	if err != nil || refused {
		t.Fatalf("identity probe: %q refused=%v err=%v", id, refused, err)
	}
	return id
}
func restorePublish(t *testing.T, s *PostgresStore, r feedRun, v string) {
	t.Helper()
	if err := s.PublishQueryState(context.Background(), r.ID, "w-feed", r.Gen, map[string]string{"v": v}); err != nil {
		t.Fatal(err)
	}
}
func restorePrimary(t *testing.T) (*restoreCluster, *PostgresStore, *sql.DB) {
	t.Helper()
	c := startRestoreCluster(t, "a")
	s, db := restoreStore(t, c.dsn)
	applyShippedMigrations(t, db)
	enableFeed(t, db, "public")
	return c, s, db
}
func restoreTarget(t *testing.T, dump []byte) (*PostgresStore, *sql.DB) {
	t.Helper()
	c := startRestoreCluster(t, "b")
	s, db := restoreStore(t, c.dsn)
	createRestoreRoles(t, db)
	restoreDump(t, c, dump, "cleat")
	return s, db
}
