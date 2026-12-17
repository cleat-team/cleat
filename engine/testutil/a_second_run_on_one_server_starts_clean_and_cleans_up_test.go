package testutil

import (
	"context"
	"database/sql"
	"encoding/base32"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// cleat#4462: SuiteTestDB used a fixed database name, so a second run on one
// server inherited the first run's rows. These tests pin the per-run name, the
// sweep that reclaims a killed run's database, and the end drop.

const secondRunRoleEnv = "CLEAT_TESTUTIL_SECOND_RUN_ROLE"

var dbLine = regexp.MustCompile(`(?m)^DB=(\S+)$`)

func suiteDatabaseExists(t *testing.T, admin *sql.DB, name string) bool {
	t.Helper()
	var exists bool
	if err := admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		t.Fatalf("checking for database %s: %v", name, err)
	}
	return exists
}

func forceDropDatabase(admin *sql.DB, name string) {
	admin.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
	admin.Exec(`DROP DATABASE IF EXISTS ` + name)
}

// runChild re-executes this test binary as the given role and returns its output.
func runChild(t *testing.T, role string) (string, error) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("finding the test binary: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run", "^TestASecondRunOnOneServerStartsCleanAndCleansUp$", "-test.count=1")
	cmd.Env = append(os.Environ(), secondRunRoleEnv+"="+role)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestASecondRunOnOneServerStartsCleanAndCleansUp(t *testing.T) {
	switch os.Getenv(secondRunRoleEnv) {
	case "collision":
		admin, _ := openSuiteAdmin(t)
		defer admin.Close()
		name := suiteDatabaseName("testutil_collision")
		if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
			t.Fatalf("pre-creating %s: %v", name, err)
		}
		fmt.Printf("DB=%s\n", name)
		t.Cleanup(func() {
			if err := DropThisRunsSuiteDatabases(); err != nil {
				t.Errorf("collision cleanup: %v", err)
			}
		})
		SuiteTestDB(t, "testutil_collision")
		t.Fatal("SuiteTestDB returned a database it did not create")
	case "first":
		// Stands for a killed or ordinary earlier run: leaves state, drops nothing.
		db := SuiteTestDB(t, "testutil_rerun")
		// SELECT INTO rather than a table definition: the schema guard in this
		// package rejects hand-written ones, and this marker is no schema.
		if _, err := db.Exec(`SELECT 'left by the first run'::text AS x INTO run_marker`); err != nil {
			t.Fatalf("creating run_marker: %v", err)
		}
		reused := SuiteTestDB(t, "testutil_rerun")
		var marker string
		if err := reused.QueryRow(`SELECT x FROM run_marker`).Scan(&marker); err != nil || marker != "left by the first run" {
			t.Fatalf("reused suite database marker = %q, err %v", marker, err)
		}
		var name string
		db.QueryRow(`SELECT current_database()`).Scan(&name)
		fmt.Printf("DB=%s\n", name)
		return
	case "second":
		t.Cleanup(func() {
			if err := DropThisRunsSuiteDatabases(); err != nil {
				t.Errorf("DropThisRunsSuiteDatabases: %v", err)
			}
		})
		db := SuiteTestDB(t, "testutil_rerun")
		var name string
		db.QueryRow(`SELECT current_database()`).Scan(&name)
		fmt.Printf("DB=%s\n", name)
		var reg sql.NullString
		if err := db.QueryRow(`SELECT to_regclass('run_marker')::text`).Scan(&reg); err != nil {
			t.Fatalf("to_regclass: %v", err)
		}
		if reg.Valid {
			var n int
			db.QueryRow(`SELECT count(*) FROM run_marker`).Scan(&n)
			t.Fatalf("the second run inherited run_marker (%d rows) from the first run, in database %s", n, name)
		}
		return
	}

	admin, _ := openSuiteAdmin(t)
	// Registered first, so it runs after the cleanup below that uses admin.
	t.Cleanup(func() { admin.Close() })

	// A literal, not suiteDatabaseNameFor: a mutation of the name function must
	// not also change the stale name.
	stale := fmt.Sprintf("cleat_test_testutil_rerun_r%d_00000000", time.Now().Add(-48*time.Hour).Unix())
	if !runDatabaseName.MatchString(stale) {
		t.Fatalf("the stale literal %s no longer matches the sweep's pattern %s", stale, runDatabaseName)
	}
	if _, err := admin.Exec(`CREATE DATABASE ` + stale); err != nil {
		t.Fatalf("creating %s: %v", stale, err)
	}
	var created []string
	t.Cleanup(func() {
		forceDropDatabase(admin, stale)
		for _, n := range created {
			forceDropDatabase(admin, n)
		}
	})

	dbOf := func(out string) []string {
		var names []string
		for _, m := range dbLine.FindAllStringSubmatch(out, -1) {
			names = append(names, m[1])
		}
		return names
	}

	collisionOut, err := runChild(t, "collision")
	collision := dbOf(collisionOut)
	created = append(created, collision...)
	if len(collision) != 1 || err == nil || !strings.Contains(collisionOut, "creating the "+collision[0]+" database:") {
		t.Fatalf("the collision child must fail at CREATE: %v\n%s", err, collisionOut)
	}
	if !suiteDatabaseExists(t, admin, collision[0]) {
		t.Fatalf("the collision child dropped the pre-existing database %s", collision[0])
	}

	firstOut, err := runChild(t, "first")
	created = append(created, dbOf(firstOut)...)
	if err != nil {
		t.Fatalf("the first run failed: %v\n%s", err, firstOut)
	}
	first := dbOf(firstOut)
	if len(first) != 1 {
		t.Fatalf("the first run printed %d DB= lines, want 1:\n%s", len(first), firstOut)
	}
	if suiteDatabaseExists(t, admin, stale) {
		t.Fatalf("the stale database %s survived a child's SuiteTestDB: the sweep did not run", stale)
	}

	secondOut, err := runChild(t, "second")
	created = append(created, dbOf(secondOut)...)
	if err != nil {
		t.Fatalf("the second run failed: %v\n%s", err, secondOut)
	}
	second := dbOf(secondOut)
	if len(second) != 1 {
		t.Fatalf("the second run printed %d DB= lines, want 1:\n%s", len(second), secondOut)
	}
	if first[0] == second[0] {
		t.Fatalf("both runs got database %s", first[0])
	}
	if suiteDatabaseExists(t, admin, second[0]) {
		t.Errorf("%s is still present after DropThisRunsSuiteDatabases: the process did not drop what it handed out", second[0])
	}
	if !suiteDatabaseExists(t, admin, first[0]) {
		t.Errorf("DropThisRunsSuiteDatabases dropped %s, which another run created", first[0])
	}
}

func TestStaleSuiteDatabasesSelectsOnlyExpiredRunNames(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ttl := 6 * time.Hour
	at := func(d time.Duration) int64 { return now.Add(d).Unix() }
	cases := []struct {
		name  string
		stale bool
	}{
		{fmt.Sprintf("cleat_test_x_r%d_0123abcd", at(-7*time.Hour)), true},
		{fmt.Sprintf("cleat_test_x_r%d_0123abcd", at(-time.Hour)), false},
		{fmt.Sprintf("cleat_test_x_r%d_0123abcd", at(time.Hour)), false},
		{"cleat_test_cleat_worker", false},
		{"cleat_test_2880_123456789", false},
		{"cleat_test_2239_rcsi", false},
		{"cleat_test_a1b2c3d4e5", false},
		{"cleat", false},
		{fmt.Sprintf("cleat_test_X_r%d_0123abcd", at(-7*time.Hour)), false},
		{"cleat_test_x_r123_0123abcd", false},
		{fmt.Sprintf("cleat_scr_r%d_abcdefghijklmnopqrstuvwxyz_1", at(-7*time.Hour)), false},
		{fmt.Sprintf("cleat_scr_r%d_abcdefghijklmnopqrstuvwxya_1", at(-7*time.Hour)), true},
		{fmt.Sprintf("cleat_scr_r%d_abcdefghijklmnopqrstuvwxya_1", at(-time.Hour)), false},
		{fmt.Sprintf("cleat_scr_r%d_0123abcd", at(-7*time.Hour)), false},
		{fmt.Sprintf("cleat_test_x_r%d_0123ABCD", at(-7*time.Hour)), false},
	}
	for _, c := range cases {
		got := staleSuiteDatabases([]string{c.name}, now, ttl)
		if (len(got) == 1) != c.stale {
			t.Errorf("staleSuiteDatabases(%q) = %v, want stale=%v", c.name, got, c.stale)
		}
	}
}

func TestTheSweepDropsAStaleIdleRunDatabaseAndNothingElse(t *testing.T) {
	admin, base := openSuiteAdmin(t)
	// Registered first, so it runs after the cleanup below that uses admin.
	t.Cleanup(func() { admin.Close() })
	now := time.Now()
	tag := func() string { return fmt.Sprintf("%08x", now.UnixNano()&0xffffffff) }
	stale := fmt.Sprintf("cleat_test_sweepprobe_r%d_%s", now.Add(-48*time.Hour).Unix(), tag())
	fresh := fmt.Sprintf("cleat_test_sweepprobe_r%d_%s", now.Unix(), tag())
	legacy := "cleat_test_sweepprobe_legacy"
	busy := fmt.Sprintf("cleat_test_sweepprobe_r%d_%s", now.Add(-49*time.Hour).Unix(), tag())
	scratchTag := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).
		EncodeToString([]byte(fmt.Sprintf("%016x", now.UnixNano()))))
	staleScratch := fmt.Sprintf("cleat_scr_r%d_%s_1", now.Add(-48*time.Hour).Unix(), scratchTag)
	freshScratch := fmt.Sprintf("cleat_scr_r%d_%s_1", now.Unix(), scratchTag)
	all := []string{stale, fresh, legacy, busy, staleScratch, freshScratch}
	var held *sql.DB
	t.Cleanup(func() {
		if held != nil {
			held.Close()
		}
		for _, n := range all {
			forceDropDatabase(admin, n)
		}
	})
	for _, n := range all {
		if _, err := admin.Exec(`CREATE DATABASE ` + n); err != nil {
			t.Fatalf("creating %s: %v", n, err)
		}
	}

	dsn, err := swapDatabaseName(base, busy)
	if err != nil {
		t.Fatal(err)
	}
	held, err = sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Ping(); err != nil {
		t.Fatalf("connecting to %s: %v", busy, err)
	}

	sweepStaleSuiteDatabases(t, admin, now)

	for _, n := range []string{stale, staleScratch} {
		if suiteDatabaseExists(t, admin, n) {
			t.Errorf("%s (stale, idle) is still present after the sweep", n)
		}
	}
	for _, n := range []string{fresh, legacy, freshScratch} {
		if !suiteDatabaseExists(t, admin, n) {
			t.Errorf("%s was dropped by the sweep, and should have been left", n)
		}
	}
	if !suiteDatabaseExists(t, admin, busy) {
		t.Errorf("%s was dropped while a session was attached", busy)
	}
}

func TestEverySuiteDatabaseNameFitsPostgresIdentifierLimit(t *testing.T) {
	longest := suiteDatabaseNameFor(strings.Repeat("a", 28), suiteRun{started: time.Unix(9999999999, 0), tag: "ffffffff"})
	if len(longest) > 63 {
		t.Errorf("the longest suite database name is %d bytes, over PostgreSQL's 63: %s", len(longest), longest)
	}
	if validSuiteName.MatchString(strings.Repeat("a", 29)) {
		t.Errorf("a 29-character suite name was accepted; its database name would exceed 63 bytes")
	}
	if !runDatabaseName.MatchString(longest) {
		t.Errorf("the sweep's pattern does not match the name the helper mints: %s", longest)
	}
	actual := suiteDatabaseName("testutil")
	if !runDatabaseName.MatchString(actual) {
		t.Errorf("the sweep's pattern does not match this run's name %s: the sweep would never reclaim it", actual)
	}
}
