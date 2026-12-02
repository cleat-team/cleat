package engine

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// cleat#4553, slice 2. The epoch probe (pg_control_system, pg_control_checkpoint) under the role production uses: a login that is a member of cleat_app and nothing else (READ, engine/db.go,
// PostgresStoreFactory.OpenStore: one shared pool). Function privileges live in each database's own pg_proc, so forcing either branch in this scratch database changes nothing else on the
// cluster (a REVOKE/GRANT here is per database).

func TestTheEpochProbeUnderTheApplicationRole(t *testing.T) {
	timed(t)
	_, db, schema := newFeedStore(t, "cleat_feed_read_probe", false)
	enableFeed(t, db, schema)
	var dbName string
	if err := db.QueryRow(`SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatal(err)
	}
	role := fmt.Sprintf("feedprobe_%d", randomSuffix())
	const pw = "0123456789abcdef0123456789abcdef"
	for _, q := range []string{
		fmt.Sprintf(`CREATE ROLE %q LOGIN NOSUPERUSER PASSWORD '%s'`, role, pw),
		fmt.Sprintf(`GRANT cleat_app TO %q`, role),
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		_, _ = db.Exec(fmt.Sprintf(`DROP OWNED BY %q`, role))
		_, _ = db.Exec(fmt.Sprintf(`DROP ROLE IF EXISTS %q`, role))
	})
	dsn := mustSwapDatabase(t, swapCredentials(t, testutilPostgresDSN(t), role, pw), dbName)
	pool, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	if err := pool.Ping(); err != nil {
		t.Fatalf("PRECONDITION: connect as %s: %v", role, err)
	}
	var isSuper bool
	if err := pool.QueryRow(`SELECT rolsuper FROM pg_roles WHERE rolname = current_user`).Scan(&isSuper); err != nil || isSuper {
		t.Fatalf("PRECONDITION: the probe role is a superuser (%v, %v)", isSuper, err)
	}
	canRun := func() bool {
		var a, b bool
		if err := db.QueryRow(`SELECT has_function_privilege($1, 'pg_control_system()', 'EXECUTE'), has_function_privilege($1, 'pg_control_checkpoint()', 'EXECUTE')`, role).Scan(&a, &b); err != nil {
			t.Fatalf("has_function_privilege: %v", err)
		}
		return a && b
	}

	var logs bytes.Buffer
	store := NewPostgresStore(pool).WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))
	const allowedLine, refusedLine = "change feed epoch probe: allowed", "change feed epoch probe: refused (42501)"
	lines := func() (allowed, refused int) {
		return strings.Count(logs.String(), allowedLine), strings.Count(logs.String(), refusedLine)
	}
	leg := func(name string, wantAllowed bool) string {
		t.Helper()
		if got := canRun(); got != wantAllowed {
			t.Fatalf("PRECONDITION: %s: has_function_privilege(%s) = %v, want %v: the grant did not take", name, role, got, wantAllowed)
		}
		id, refused, err := probeChangeFeedIdentity(t.Context(), pool)
		if err != nil || refused == wantAllowed || (id == "") == wantAllowed {
			t.Fatalf("%s: probeChangeFeedIdentity = (%q, refused=%v, %v), want allowed=%v", name, id, refused, err, wantAllowed)
		}
		beforeA, beforeR := lines()
		first := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, Latest: true}).Next
		second := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &first, Limit: 10}).Next
		if first.Epoch != second.Epoch {
			t.Errorf("%s: two reads gave epochs %s and %s", name, first.Epoch, second.Epoch)
		}
		a, r := lines()
		if wantAllowed && (a-beforeA != 1 || r != beforeR) || !wantAllowed && (r-beforeR != 1 || a != beforeA) {
			t.Errorf("%s: the branch's line was logged allowed+%d refused+%d across two reads, want exactly once for the %s branch\n%s", name, a-beforeA, r-beforeR,
				map[bool]string{true: "allowed", false: "refused"}[wantAllowed], logs.String())
		}
		return first.Epoch
	}

	natural := canRun()
	t.Logf("MEASURED epoch probe as a cleat_app member (natural branch): allowed=%v", natural)
	var epochs [2]string // [allowed, refused]
	force := func(allow bool) {
		for _, fn := range []string{"pg_control_system()", "pg_control_checkpoint()"} {
			q := fmt.Sprintf(`REVOKE EXECUTE ON FUNCTION %s FROM PUBLIC`, fn)
			if allow {
				q = fmt.Sprintf(`GRANT EXECUTE ON FUNCTION %s TO PUBLIC`, fn)
			}
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	if natural {
		epochs[0] = leg("allowed (natural)", true)
		force(false)
		epochs[1] = leg("refused (forced by REVOKE)", false)
	} else {
		epochs[1] = leg("refused (natural)", false)
		force(true)
		epochs[0] = leg("allowed (forced by GRANT)", true)
	}
	if epochs[0] == epochs[1] {
		t.Errorf("the two branches computed the same epoch %s: a mixed fleet would not be detected", epochs[0])
	}
}

func randomSuffix() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}
