package main

import (
	"context"
	"slices"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func TestPostgresDeployFallbackPreservesSortableStateKeys(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectPostgres)
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
	store := engine.NewPostgresStore(db)
	ctx := context.Background()
	name := "sort-fallback-" + uuid.NewString()
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: name, Version: 1, WASMBytes: []byte{0},
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	for version, want := range map[int][]string{1: {"rank"}, 2: {}} {
		if _, err := db.Exec(postgresDeployUpsert, name, version, []byte{1}, 1, "{}", 1,
			pq.Array([]string{}), "default", 0, engine.DefaultTenantUUID, nil, nil, 0); err != nil {
			t.Fatal(err)
		}
		keys, err := engine.WorkflowDefSortableStateKeys(ctx, store, name, version)
		if err != nil || !slices.Equal(keys, want) {
			t.Fatalf("v%d keys = %v, %v, want %v", version, keys, err, want)
		}
		wasm, err := store.LoadWASM(ctx, name, version)
		if err != nil || !slices.Equal(wasm, []byte{1}) {
			t.Fatalf("fallback did not store the submitted bytes for v%d: %v, %v", version, wasm, err)
		}
	}
}
