package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// TestACliDeployOfUnchangedPythonSourceIsANoOp is cleat#4545's wiring test for the
// `cleat deploy` branch: a redeploy of a version with open runs whose bytes differ but
// whose source digest matches must exit 0, print the no-op and keep the deployed bytes;
// a different digest must still be refused. Without it the errors.As arm in
// reportDeployCheckError could be dropped from runDeploy and every other test in this
// package would stay green while the CLI silently went back to exit 1.
//
// It needs a real PostgreSQL (`test-go/commands` supplies one). With no DSN it skips,
// which is UNMEASURED rather than a pass.
func TestACliDeployOfUnchangedPythonSourceIsANoOp(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	db := testutil.TestDB(t, testutil.DialectPostgres)
	ctx := context.Background()

	const wf = "cli-same-source-redeploy-wf"
	dir := t.TempDir()

	artifact := func(t *testing.T, file, digest, createdAt string) string {
		t.Helper()
		m, err := wasm.WriteMetadata([]byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}, &wasm.Metadata{
			WorkflowName: wf, WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1,
			SourceDigest: digest,
		})
		if err != nil {
			t.Fatalf("WriteMetadata: %v", err)
		}
		if createdAt != "" {
			m, err = wasm.SetMetadataField(m, "created_at", json.RawMessage(`"`+createdAt+`"`))
			if err != nil {
				t.Fatalf("SetMetadataField(created_at): %v", err)
			}
		}
		p := filepath.Join(dir, file)
		if err := os.WriteFile(p, m, 0o644); err != nil {
			t.Fatalf("write %s: %v", file, err)
		}
		return p
	}

	deploy := func(t *testing.T, path string) (string, error) {
		t.Helper()
		out, err := exec.Command(cleatBinary, "deploy", "--db", testutil.PostgresTestDSN(), "--name", wf, path).CombinedOutput()
		return string(out), err
	}
	stored := func(t *testing.T) []byte {
		t.Helper()
		var got []byte
		if err := db.QueryRow(`SELECT wasm_bytes FROM workflow_defs WHERE name = $1 AND version = 1`, wf).Scan(&got); err != nil {
			t.Fatalf("UNMEASURED: reading the stored bytes: %v", err)
		}
		return got
	}

	a := artifact(t, "a.wasm", "digest-1", "2026-12-04T00:00:00Z")
	b := artifact(t, "b.wasm", "digest-1", "2026-12-04T01:00:00Z")
	c := artifact(t, "c.wasm", "digest-2", "2026-12-04T01:00:00Z")
	if bytes.Equal(mustRead(t, a), mustRead(t, b)) {
		t.Fatalf("the fixture is broken: a.wasm and b.wasm are byte-identical")
	}

	if out, err := deploy(t, a); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, out)
	}
	first := stored(t)

	store := engine.NewPostgresStore(db)
	runID, existed, err := store.StartNewRun(ctx, "", wf, 1, json.RawMessage(`{}`), "", engine.DefaultTenantUUID, 0)
	if err != nil || existed {
		t.Fatalf("UNMEASURED: could not start an open run on v1 (existed=%v): %v", existed, err)
	}
	if inst, err := store.GetWorkflowByID(ctx, runID); err != nil || inst == nil {
		t.Fatalf("UNMEASURED: cannot read the run back: %v", err)
	} else if inst.Status == "done" || inst.Status == "failed" || inst.Status == "cancelled" || inst.Status == "terminated" || inst.Status == "dead_lettered" {
		t.Fatalf("UNMEASURED: the run is already %q, so the deploy below would not test the refusal path", inst.Status)
	}

	// KNOWN-POSITIVE: same source, different bytes, under an open run.
	out, err := deploy(t, b)
	if err != nil {
		t.Fatalf("a same-source redeploy under an open run exited non-zero: %v\n%s", err, out)
	}
	for _, want := range []string{"No change", "same source", "digest-1", "Pass --force"} {
		if !strings.Contains(out, want) {
			t.Errorf("the no-op output %q does not mention %q", out, want)
		}
	}
	if got := stored(t); !bytes.Equal(got, first) {
		t.Fatalf("a same-source redeploy changed the stored bytes")
	}

	// A different digest is still refused, and still writes nothing.
	out, err = deploy(t, c)
	if err == nil {
		t.Fatalf("a different-source redeploy under an open run exited 0:\n%s", out)
	}
	if !strings.Contains(out, "refusing to replace the WASM") {
		t.Errorf("the refusal output %q does not carry the rule's message", out)
	}
	if got := stored(t); !bytes.Equal(got, first) {
		t.Fatalf("a refused redeploy changed the stored bytes")
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}
