package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4878 S3: the PostgreSQL deploy target, in-process, against a real database. It needs
// the PostgreSQL `test-go/commands` supplies; with no DSN testutil.TestDB skips, which is
// UNMEASURED rather than a pass.

const s3Tenant = "3c711305-dcbc-4bd7-af7f-3c8081376e9a"

func s3Artifact(t *testing.T, name string, version int, digest, createdAt string) []byte {
	t.Helper()
	m, err := wasm.WriteMetadata([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, &wasm.Metadata{
		WorkflowName: name, WorkflowVersion: version, ABIVersion: 1, MinCompatibleVersion: 1, SourceDigest: digest,
	})
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	if createdAt != "" {
		m, err = wasm.SetMetadataField(m, "created_at", json.RawMessage(`"`+createdAt+`"`))
		if err != nil {
			t.Fatalf("SetMetadataField: %v", err)
		}
	}
	return m
}

// s3DSN returns a DSN for this test's database as the given user.
func s3DSN(t *testing.T, db *sql.DB, user *url.Userinfo) string {
	t.Helper()
	var dbName string
	if err := db.QueryRow(`SELECT current_database()`).Scan(&dbName); err != nil {
		t.Fatalf("current_database: %v", err)
	}
	u, err := url.Parse(testutil.PostgresTestDSN())
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + dbName
	if user != nil {
		u.User = user
	}
	return u.String()
}

func TestThePostgresDeployTargetReportsCreatedThenUpdated(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	ctx := context.Background()
	// The unqualified DELETE FROM in CleanupPostgresTestData: this package runs one test at a time
	// against its database (CLAUDE.md, "Use -p 1"). Before, because a leftover row turns
	// "created" into "updated"; after, so the next test starts clean.
	testutil.CleanupPostgresTestData(t, db)
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, db) })

	storedBytes := func(t *testing.T, name, tenant string) []byte {
		t.Helper()
		var b []byte
		if err := db.QueryRow(`SELECT wasm_bytes FROM workflow_defs WHERE name = $1 AND tenant_id = $2 AND version = 1`, name, tenant).Scan(&b); err != nil {
			t.Fatalf("UNMEASURED: reading the stored bytes: %v", err)
		}
		return b
	}
	deploy := func(t *testing.T, dsn, name, tenant string, wasmBytes []byte) (deployResult, error) {
		t.Helper()
		// A malformed sidecar beside a path that exists nowhere is not read; WASMPath is a
		// temp path whose sidecar the caller may create.
		return (&postgresTarget{ConnStr: dsn}).Deploy(ctx, deployRequest{
			Name: name, WASMPath: t.TempDir() + "/w.wasm", WASMBytes: wasmBytes,
			Meta: mustMeta(t, wasmBytes), TaskQueue: "default", Tenant: tenant,
		})
	}

	t.Run("under the app role", func(t *testing.T) {
		testutil.SetupPostgresRLSRole(t, db)
		dsn, err := testutil.PostgresRLSDSN(s3DSN(t, db, nil))
		if err != nil {
			t.Fatal(err)
		}
		const wf = "s3-app-role-wf"
		a := s3Artifact(t, wf, 1, "d", "2026-12-14T00:00:00Z")
		b := s3Artifact(t, wf, 1, "d", "2026-12-14T01:00:00Z")
		res, err := deploy(t, dsn, wf, s3Tenant, a)
		if err != nil || res.Outcome != deployCreated || res.Version != 1 {
			t.Fatalf("first deploy: %+v, %v; want created v1", res, err)
		}
		res, err = deploy(t, dsn, wf, s3Tenant, b)
		if err != nil || res.Outcome != deployUpdated || res.Version != 1 {
			t.Fatalf("second deploy: %+v, %v; want updated v1", res, err)
		}
		if got := storedBytes(t, wf, s3Tenant); !bytes.Equal(got, b) {
			t.Errorf("the stored bytes are not the second deploy's")
		}
	})

	t.Run("another tenant's row does not count", func(t *testing.T) {
		// Known-positive for the tenant scoping of the CTE and the conflict target. The superuser
		// DSN is not filtered by RLS, so only the statement's own predicates scope the read.
		const wf = "s3-other-tenant-wf"
		const other = "11111111-2222-4333-8444-555555555555"
		a := s3Artifact(t, wf, 1, "d", "2026-12-14T00:00:00Z")
		if _, err := db.Exec(`INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, tenant_id)
			VALUES ($1, 1, $2, 1, '{}'::jsonb, 1, '{}', 'default', $3)`, wf, a, other); err != nil {
			t.Fatalf("UNMEASURED: seeding the other tenant's row: %v", err)
		}
		res, err := deploy(t, s3DSN(t, db, nil), wf, s3Tenant, a)
		if err != nil || res.Outcome != deployCreated {
			t.Fatalf("deploy: %+v, %v; want created (the only existing row is another tenant's)", res, err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM workflow_defs WHERE name = $1`, wf).Scan(&n); err != nil || n != 2 {
			t.Fatalf("rows for %q = %d, %v; want 2", wf, n, err)
		}
	})

	t.Run("under a role with only column grants", func(t *testing.T) {
		// The privilege-preservation proof: the role can read only the workflow_defs columns
		// today's deploy reads and write the columns the upsert writes. The reads are the
		// replacement check's five (tenant_id, name, version, wasm_bytes, library) plus the
		// seven the upsert's `SET col = EXCLUDED.col` reads (EXCLUDED needs SELECT on the
		// column it names: measured on develop's statement, the first grant list without them
		// failed with 42501 before this PR's change existed). A statement that read any other
		// column, a system column such as xmax included, fails here with 42501. If an engine
		// change makes deploy read a new column, extend the list knowingly.
		var suffix [4]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			t.Fatal(err)
		}
		role := "cleat_s3_colgrant_" + hex.EncodeToString(suffix[:])
		var pw [8]byte
		if _, err := rand.Read(pw[:]); err != nil {
			t.Fatal(err)
		}
		password := hex.EncodeToString(pw[:])
		exec := func(q string) {
			t.Helper()
			if _, err := db.Exec(q); err != nil {
				t.Fatalf("setup %q: %v", q, err)
			}
		}
		exec(`CREATE ROLE ` + role + ` LOGIN PASSWORD '` + password + `' NOSUPERUSER NOCREATEDB NOCREATEROLE`)
		t.Cleanup(func() {
			_, _ = db.Exec(`DROP OWNED BY ` + role)
			_, _ = db.Exec(`DROP ROLE IF EXISTS ` + role)
		})
		exec(`GRANT USAGE ON SCHEMA public TO ` + role)
		exec(`GRANT USAGE ON SCHEMA cleat TO ` + role)
		exec(`GRANT EXECUTE ON FUNCTION cleat.assert_tenant_set() TO ` + role)
		exec(`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ` + role)
		exec(`GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ` + role)
		exec(`REVOKE ALL ON workflow_defs FROM ` + role)
		exec(`GRANT SELECT (tenant_id, name, version, wasm_bytes, library, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, entry_point_schemas) ON workflow_defs TO ` + role)
		exec(`GRANT INSERT (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, tenant_id, entry_point_schemas) ON workflow_defs TO ` + role)
		exec(`GRANT UPDATE (wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, max_history_length, entry_point_schemas) ON workflow_defs TO ` + role)

		dsn := s3DSN(t, db, url.UserPassword(role, password))
		const wf = "s3-column-grant-wf"
		a := s3Artifact(t, wf, 1, "d", "2026-12-14T00:00:00Z")
		b := s3Artifact(t, wf, 1, "d", "2026-12-14T01:00:00Z")
		res, err := deploy(t, dsn, wf, s3Tenant, a)
		if err != nil || res.Outcome != deployCreated {
			t.Fatalf("create: %+v, %v; want created", res, err)
		}
		res, err = deploy(t, dsn, wf, s3Tenant, b)
		if err != nil || res.Outcome != deployUpdated {
			t.Fatalf("update: %+v, %v; want updated", res, err)
		}
		if got := storedBytes(t, wf, s3Tenant); !bytes.Equal(got, b) {
			t.Errorf("the stored bytes are not the second deploy's")
		}
	})

	t.Run("same source, different bytes, under an open run is unchanged", func(t *testing.T) {
		const wf = "s3-same-source-wf"
		a := s3Artifact(t, wf, 1, "digest-1", "2026-12-14T00:00:00Z")
		b := s3Artifact(t, wf, 1, "digest-1", "2026-12-14T01:00:00Z")
		c := s3Artifact(t, wf, 1, "digest-2", "2026-12-14T01:00:00Z")
		if bytes.Equal(a, b) {
			t.Fatal("the fixture is broken: a and b are byte-identical")
		}
		dsn := s3DSN(t, db, nil)
		tenant := engine.DefaultTenantUUID
		res, err := deploy(t, dsn, wf, tenant, a)
		if err != nil || res.Outcome != deployCreated {
			t.Fatalf("deploy a: %+v, %v", res, err)
		}
		store := engine.NewPostgresStore(db)
		runID, existed, err := store.StartNewRun(ctx, "", wf, 1, json.RawMessage(`{}`), "", engine.DefaultTenantUUID, 0)
		if err != nil || existed {
			t.Fatalf("UNMEASURED: could not start an open run (existed=%v): %v", existed, err)
		}
		inst, err := store.GetWorkflowByID(ctx, runID)
		if err != nil || inst == nil {
			t.Fatalf("UNMEASURED: cannot read the run back: %v", err)
		}
		switch inst.Status {
		case "done", "failed", "cancelled", "terminated", "dead_lettered":
			t.Fatalf("UNMEASURED: the run is already %q", inst.Status)
		}

		res, err = deploy(t, dsn, wf, tenant, b)
		if err != nil || res.Outcome != deployUnchanged || res.Version != 1 || res.NoOp == nil || res.NoOp.Digest != "digest-1" {
			t.Fatalf("deploy b: %+v, %v; want unchanged v1 with digest-1", res, err)
		}
		if got := storedBytes(t, wf, tenant); !bytes.Equal(got, a) {
			t.Fatal("the stored bytes changed on a same-source redeploy")
		}
		var stdout, stderr bytes.Buffer
		code := renderDeploy(&stdout, &stderr, deployRequest{}, res, nil)
		var wantOut, wantErr bytes.Buffer
		reportDeployCheckError(&wantOut, &wantErr, res.NoOp)
		if code != 0 || stderr.Len() != 0 || stdout.String() != wantOut.String() || wantOut.Len() == 0 {
			t.Errorf("render: code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}

		_, err = deploy(t, dsn, wf, tenant, c)
		var de *deployError
		if !errors.As(err, &de) || de.Stage != stageReplacementCheck || !errors.Is(err, errTargetConflict) {
			t.Fatalf("deploy c: %v; want a replacement-check conflict", err)
		}
		if got := storedBytes(t, wf, tenant); !bytes.Equal(got, a) {
			t.Fatal("a refused redeploy changed the stored bytes")
		}
	})
}

func mustMeta(t *testing.T, b []byte) *wasm.Metadata {
	t.Helper()
	m, err := wasm.ReadMetadata(b)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	return m
}
