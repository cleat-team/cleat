package main

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
	"github.com/google/uuid"
)

func TestCleatctlChangedSortableStateKeysDeployTheSameBinaryAsANewVersion(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL} {
		t.Run(string(dialect), func(t *testing.T) {
			db := testutil.TestDB(t, dialect)
			testutil.SetupFullSchema(t, db, dialect)
			var store engine.WorkflowStore
			switch dialect {
			case testutil.DialectPostgres:
				store = engine.NewPostgresStore(db)
			case testutil.DialectMySQL:
				store = engine.NewMySQLStore(db)
			}
			ctx := context.Background()
			name := "sort-keys-" + uuid.NewString()
			artifact := artifactWithMetadata(t, &wasm.Metadata{
				WorkflowName: name, WorkflowVersion: 1, ABIVersion: wasm.CurrentABIVersion,
			}, "sortable-state-keys")
			path := writeWASM(t, t.TempDir(), artifact)
			run := func(flags ...string) string {
				t.Helper()
				return captureStdout(t, func() {
					withExitPanic(t, func() {
						deployWorkflow(ctx, store, db, append([]string{name, path}, flags...))
					})
				})
			}
			run()
			flags := []string{"--sortable-state-key", "rank", "--sortable-state-key", "A"}
			want := "Deployed " + name + " v2 (the same binary as v1; sortable state keys: A, rank)\n"
			if out := run(flags...); !strings.HasPrefix(out, want) {
				t.Fatalf("expected %q, got %q", want, out)
			}
			for _, args := range [][]string{{"--sortable-state-key", "A", "--sortable-state-key", "rank"}, nil} {
				if out := run(args...); !strings.Contains(out, "v2 already has the same binary (skipped)") {
					t.Fatalf("expected a skip, got %q", out)
				}
			}
			versions, err := store.ListVersions(ctx, name)
			if err != nil || !slices.Equal(versions, []int{2, 1}) {
				t.Fatalf("versions = %v, %v", versions, err)
			}
			stored, err := store.LoadWASM(ctx, name, 2)
			if err != nil || !bytes.Equal(normaliseWorkflowVersion(stored), normaliseWorkflowVersion(artifact)) {
				t.Fatalf("v2 does not hold the normalized original artifact: %v", err)
			}
			keys, err := engine.WorkflowDefSortableStateKeys(ctx, store, name, 2)
			if err != nil || !slices.Equal(keys, []string{"A", "rank"}) {
				t.Fatalf("v2 keys = %v, %v", keys, err)
			}
		})
	}
}
