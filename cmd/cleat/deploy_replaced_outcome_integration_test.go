package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#3792 item 8: a redeploy that overwrites different bytes under the same name and version
// says so. The wording is rendered from deployResult.Replaced, which postgresTarget.Deploy takes
// from the byte comparison engine.CheckWorkflowDefReplacementPostgres makes under the row lock,
// so each subtest drives the real target against a real database and renders its result.
// With no PostgreSQL DSN testutil.TestDB skips, which is UNMEASURED rather than a pass.

// replacedWording is the part of the line the tests pin; the full text is pinned by
// TestDeployOutputIsPinned.
const replacedWording = "Replaced the existing definition"

func TestAPostgresRedeployThatReplacesBytesSaysSo(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	ctx := context.Background()
	// The unqualified DELETE FROM in CleanupPostgresTestData: one test at a time against this
	// database (CLAUDE.md, "Use -p 1"). Before, because a leftover row turns "created" into
	// "updated"; after, so the next test starts clean.
	testutil.CleanupPostgresTestData(t, db)
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, db) })

	dsn := s3DSN(t, db, nil)
	tenant := engine.DefaultTenantUUID

	// deploy runs the real target and renders what `cleat deploy` would print for it.
	deploy := func(t *testing.T, name string, wasmBytes []byte, force bool) (deployResult, string, error) {
		t.Helper()
		req := deployRequest{
			Name: name, WASMPath: t.TempDir() + "/w.wasm", WASMBytes: wasmBytes,
			Meta: mustMeta(t, wasmBytes), TaskQueue: "default", Tenant: tenant, Force: force,
		}
		res, err := (&postgresTarget{ConnStr: dsn}).Deploy(ctx, req)
		var stdout, stderr bytes.Buffer
		code := renderDeploy(&stdout, &stderr, req, res, err)
		if err == nil && (code != 0 || stderr.Len() != 0) {
			t.Fatalf("render: code=%d stderr=%q", code, stderr.String())
		}
		return res, stdout.String(), err
	}
	stored := func(t *testing.T, name string) []byte {
		t.Helper()
		var b []byte
		if err := db.QueryRow(`SELECT wasm_bytes FROM workflow_defs WHERE name = $1 AND tenant_id = $2 AND version = 1`, name, tenant).Scan(&b); err != nil {
			t.Fatalf("UNMEASURED: reading the stored bytes: %v", err)
		}
		return b
	}
	// distinct builds two artifacts for one name and version that differ in bytes.
	distinct := func(t *testing.T, name, digest string) ([]byte, []byte) {
		t.Helper()
		a := s3Artifact(t, name, 1, digest, "2026-12-26T00:00:00Z")
		b := s3Artifact(t, name, 1, digest, "2026-12-26T01:00:00Z")
		if bytes.Equal(a, b) {
			t.Fatal("UNMEASURED: the fixture is broken: a and b are byte-identical")
		}
		return a, b
	}
	// startOpenRun leaves a run on version 1 of name that is not finished, so the version has
	// an open run, and fails the test as UNMEASURED if it cannot show that.
	startOpenRun := func(t *testing.T, name string) {
		t.Helper()
		store := engine.NewPostgresStore(db)
		runID, existed, err := store.StartNewRun(ctx, "", name, 1, json.RawMessage(`{}`), "", tenant, 0)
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
	}

	t.Run("first deploy", func(t *testing.T) {
		const wf = "r3792-first"
		a, _ := distinct(t, wf, "d")
		res, out, err := deploy(t, wf, a, false)
		if err != nil || res.Outcome != deployCreated || res.Replaced {
			t.Fatalf("deploy: %+v, %v; want created, not replaced", res, err)
		}
		if strings.Contains(out, replacedWording) {
			t.Errorf("a first deploy says it replaced something: %q", out)
		}
	})

	t.Run("identical bytes", func(t *testing.T) {
		const wf = "r3792-identical"
		a, _ := distinct(t, wf, "d")
		if _, _, err := deploy(t, wf, a, false); err != nil {
			t.Fatalf("UNMEASURED: first deploy: %v", err)
		}
		res, out, err := deploy(t, wf, a, false)
		if err != nil || res.Outcome != deployUpdated || res.Replaced {
			t.Fatalf("redeploy: %+v, %v; want updated, not replaced (the bytes are the same)", res, err)
		}
		if strings.Contains(out, replacedWording) {
			t.Errorf("a redeploy of identical bytes says it replaced them: %q", out)
		}
	})

	t.Run("different bytes, no open run", func(t *testing.T) {
		const wf = "r3792-replaced"
		a, b := distinct(t, wf, "d")
		if _, _, err := deploy(t, wf, a, false); err != nil {
			t.Fatalf("UNMEASURED: first deploy: %v", err)
		}
		res, out, err := deploy(t, wf, b, false)
		if err != nil || res.Outcome != deployUpdated || !res.Replaced {
			t.Fatalf("redeploy: %+v, %v; want updated and replaced", res, err)
		}
		if !strings.Contains(out, replacedWording) {
			t.Errorf("the redeploy overwrote different bytes and the output does not say so: %q", out)
		}
		if got := stored(t, wf); !bytes.Equal(got, b) {
			t.Error("the stored bytes are not the redeploy's, so it replaced nothing")
		}
	})

	t.Run("different bytes, open run, --force", func(t *testing.T) {
		const wf = "r3792-forced"
		a, b := distinct(t, wf, "d")
		if _, _, err := deploy(t, wf, a, false); err != nil {
			t.Fatalf("UNMEASURED: first deploy: %v", err)
		}
		startOpenRun(t, wf)
		res, out, err := deploy(t, wf, b, true)
		if err != nil || res.Outcome != deployUpdated || !res.Replaced {
			t.Fatalf("forced redeploy: %+v, %v; want updated and replaced", res, err)
		}
		if !strings.Contains(out, replacedWording) {
			t.Errorf("the forced redeploy overwrote different bytes and the output does not say so: %q", out)
		}
		if got := stored(t, wf); !bytes.Equal(got, b) {
			t.Error("the stored bytes are not the forced redeploy's")
		}
	})

	t.Run("same source under an open run is unchanged", func(t *testing.T) {
		const wf = "r3792-same-source"
		a, b := distinct(t, wf, "digest-1")
		if _, _, err := deploy(t, wf, a, false); err != nil {
			t.Fatalf("UNMEASURED: first deploy: %v", err)
		}
		startOpenRun(t, wf)
		res, out, err := deploy(t, wf, b, false)
		if err != nil || res.Outcome != deployUnchanged || res.Replaced {
			t.Fatalf("redeploy: %+v, %v; want unchanged, not replaced", res, err)
		}
		if strings.Contains(out, replacedWording) {
			t.Errorf("a no-op redeploy says it replaced the definition: %q", out)
		}
		if got := stored(t, wf); !bytes.Equal(got, a) {
			t.Error("the stored bytes changed on a no-op redeploy")
		}
	})

	t.Run("different source under an open run is refused", func(t *testing.T) {
		const wf = "r3792-in-use"
		a, _ := distinct(t, wf, "digest-1")
		c := s3Artifact(t, wf, 1, "digest-2", "2026-12-26T02:00:00Z")
		if _, _, err := deploy(t, wf, a, false); err != nil {
			t.Fatalf("UNMEASURED: first deploy: %v", err)
		}
		startOpenRun(t, wf)
		res, _, err := deploy(t, wf, c, false)
		if err == nil || res.Replaced {
			t.Fatalf("redeploy: %+v, %v; want a refusal that replaced nothing", res, err)
		}
		if got := stored(t, wf); !bytes.Equal(got, a) {
			t.Error("a refused redeploy changed the stored bytes")
		}
	})
}
