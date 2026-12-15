package main

import (
	"context"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4878 S5: two changes to the direct PostgreSQL path, against a real database.
//
//  1. A redeploy keeps the row's queue unless --task-queue was passed (design §5), and the success
//     line reports the queue the commit made durable.
//  2. The next-version read is scoped to the tenant. The connection here is a superuser, which row
//     level security does not filter, so only the statement's own predicate can scope it.
func TestThePostgresDirectDeployKeepsTheQueueAndScopesTheVersion(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.CleanupPostgresTestData(t, db)
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, db) })
	dsn := s3DSN(t, db, nil)
	ctx := context.Background()

	deploy := func(name string, queue string, set bool, meta bool, bytesTag string) (deployResult, error) {
		b := s3Artifact(t, name, 1, bytesTag, "2026-12-14T00:00:00Z")
		req := deployRequest{Name: name, WASMPath: t.TempDir() + "/w.wasm", WASMBytes: b, TaskQueue: queue, TaskQueueSet: set, Tenant: s3Tenant}
		if meta {
			req.Meta = mustMeta(t, b)
		}
		return (&postgresTarget{ConnStr: dsn}).Deploy(ctx, req)
	}

	t.Run("a redeploy without --task-queue keeps the row's queue", func(t *testing.T) {
		const wf = "s5-pg-queue"
		if res, err := deploy(wf, "gpu", true, true, "a"); err != nil || res.Outcome != deployCreated || res.QueueRead {
			t.Fatalf("first deploy: %+v, %v; want created, with the written queue (no read)", res, err)
		}
		res, err := deploy(wf, "default", false, true, "b")
		if err != nil || res.Outcome != deployUpdated || !res.QueueRead || res.TaskQueue != "gpu" {
			t.Fatalf("redeploy without the flag: %+v, %v; want updated with queue gpu read back", res, err)
		}
		var q string
		if err := db.QueryRow(`SELECT task_queue FROM workflow_defs WHERE name = $1 AND version = 1`, wf).Scan(&q); err != nil || q != "gpu" {
			t.Errorf("stored queue = %q, %v; want gpu", q, err)
		}
		// --task-queue default is a value, and replaces gpu.
		if _, err := deploy(wf, "default", true, true, "c"); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT task_queue FROM workflow_defs WHERE name = $1 AND version = 1`, wf).Scan(&q); err != nil || q != "default" {
			t.Errorf("after an explicit --task-queue default: %q, %v", q, err)
		}
		// A first deploy without the flag gets the default.
		res, err = deploy("s5-pg-queue-new", "default", false, true, "a")
		if err != nil || !res.QueueRead || res.TaskQueue != "default" {
			t.Errorf("a first deploy without the flag: %+v, %v; want queue default", res, err)
		}
	})

	t.Run("the next version is read from the tenant's own rows", func(t *testing.T) {
		const wf = "s5-pg-scope"
		const other = "11111111-2222-4333-8444-555555555555"
		// Another tenant already holds versions 1..5 of this name. A read that ignored the tenant
		// would give this tenant version 6.
		for v := 1; v <= 5; v++ {
			if _, err := db.Exec(`INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, plugin_deps, min_version, entry_points, task_queue, tenant_id)
				VALUES ($1, $2, $3, 1, '{}'::jsonb, 1, '{}', 'default', $4)`, wf, v, []byte{0}, other); err != nil {
				t.Fatalf("UNMEASURED: seeding the other tenant: %v", err)
			}
		}
		res, err := deploy(wf, "default", false, false, "a")
		if err != nil || res.Version != 1 {
			t.Fatalf("deploy: %+v, %v; want version 1 (the tenant has no rows of its own)", res, err)
		}
	})
}
