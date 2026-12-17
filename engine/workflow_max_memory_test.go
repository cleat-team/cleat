package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

func checkWorkflowMaxMemory(t *testing.T, store WorkflowStore, name string, version, want int, wantErr error) {
	t.Helper()
	got, err := store.(WorkflowMemoryLimitReader).LoadWorkflowMaxMemoryMB(context.Background(), name, version)
	if got != want || !errors.Is(err, wantErr) {
		t.Fatalf("memory request for %s v%d = %d, %v, want %d, %v", name, version, got, err, want, wantErr)
	}
}

func TestWorkflowMaxMemoryDefinitionRoundTrip(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, cleanup := backend.Setup(t)
			defer cleanup()
			const name = "memory-round-trip"
			ctx := context.Background()
			for _, tc := range []struct {
				version, mb int
				keys        []string
			}{
				{1, 0, nil}, {2, 64, nil}, {3, 0, []string{"rank"}}, {4, 96, []string{}},
			} {
				def := &WorkflowDef{Name: name, Version: tc.version, WASMBytes: []byte{1}, MaxMemoryMB: tc.mb, SortableStateKeys: tc.keys}
				if err := store.DeployWorkflowDef(ctx, def); err != nil {
					t.Fatalf("deploy v%d: %v", tc.version, err)
				}
				got, err := store.GetWorkflowDef(ctx, name, tc.version)
				if err != nil || got == nil || got.MaxMemoryMB != tc.mb {
					t.Fatalf("get v%d = %+v, %v, want memory request %d", tc.version, got, err, tc.mb)
				}
				checkWorkflowMaxMemory(t, store, name, tc.version, tc.mb, nil)
				for _, filter := range []string{name, ""} {
					defs, err := store.ListWorkflowDefs(ctx, filter)
					if err != nil {
						t.Fatal(err)
					}
					found := false
					for _, listed := range defs {
						if listed.Name == name && listed.Version == tc.version {
							found = true
							if listed.MaxMemoryMB != tc.mb {
								t.Fatalf("list %q v%d memory request = %d, want %d", filter, tc.version, listed.MaxMemoryMB, tc.mb)
							}
						}
					}
					if !found {
						t.Fatalf("list %q did not return %s v%d", filter, name, tc.version)
					}
				}
				// Both SQL shapes must take the new request on conflict.
				def.MaxMemoryMB = tc.mb + 1
				if err := store.DeployWorkflowDef(ctx, def); err != nil {
					t.Fatal(err)
				}
				checkWorkflowMaxMemory(t, store, name, tc.version, tc.mb+1, nil)
			}
		})
	}
}

func TestWorkflowMaxMemoryExactRead(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, cleanup := backend.Setup(t)
			defer cleanup()
			const otherTenant = "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb"
			var other WorkflowStore
			switch s := store.(type) {
			case *PostgresStore:
				other = s.WithTenant(otherTenant)
			case *MSSQLStore:
				other = s.WithTenant(otherTenant)
			case *MySQLStore:
				other = s.WithTenant(otherTenant)
			default:
				t.Fatalf("unexpected store %T", store)
			}
			const name = "memory-exact"
			for _, tc := range []struct {
				store       WorkflowStore
				version, mb int
			}{
				{store, 1, 64}, {store, 2, 96}, {other, 1, 128},
			} {
				if err := tc.store.DeployWorkflowDef(context.Background(), &WorkflowDef{
					Name: name, Version: tc.version, WASMBytes: []byte{1}, MaxMemoryMB: tc.mb,
				}); err != nil {
					t.Fatal(err)
				}
			}
			checkWorkflowMaxMemory(t, store, name, 1, 64, nil)
			checkWorkflowMaxMemory(t, store, name, 2, 96, nil)
			checkWorkflowMaxMemory(t, other, name, 1, 128, nil)
			checkWorkflowMaxMemory(t, other, name, 2, 0, sql.ErrNoRows)
			checkWorkflowMaxMemory(t, store, name, 3, 0, sql.ErrNoRows)
			checkWorkflowMaxMemory(t, store, "missing", 1, 0, sql.ErrNoRows)
		})
	}
}

func TestWorkflowMaxMemoryRedeploy(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, cleanup := backend.Setup(t)
			defer cleanup()
			ctx := context.Background()
			const name = "memory-redeploy"
			binary, err := wasm.WriteMetadata([]byte{0, 'a', 's', 'm', 1, 0, 0, 0}, &wasm.Metadata{
				WorkflowName: name, WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, SourceDigest: "same-source",
			})
			if err != nil {
				t.Fatal(err)
			}
			rebuilt, err := wasm.SetMetadataField(binary, "created_at", json.RawMessage(`"2026-12-17T00:00:00Z"`))
			if err != nil {
				t.Fatal(err)
			}
			def := WorkflowDef{Name: name, Version: 1, WASMBytes: binary, MaxMemoryMB: 64}
			if err := store.DeployWorkflowDef(ctx, &def); err != nil {
				t.Fatal(err)
			}
			if _, existed, err := store.StartNewRun(ctx, "", name, 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil || existed {
				t.Fatalf("open run: existed=%v, err=%v", existed, err)
			}
			for _, mb := range []int{96, 0} {
				def.MaxMemoryMB = mb
				def.CarryForwardOnConflict = true
				if err := store.DeployWorkflowDef(ctx, &def); err != nil {
					t.Fatalf("same-byte deploy for %d MiB: %v", mb, err)
				}
				checkWorkflowMaxMemory(t, store, name, 1, mb, nil)
			}
			def.MaxMemoryMB = 128
			def.WASMBytes = rebuilt
			if err := store.DeployWorkflowDef(ctx, &def); !errors.Is(err, ErrWorkflowDefUnchanged) {
				t.Fatalf("same-source rebuild: %v", err)
			}
			checkWorkflowMaxMemory(t, store, name, 1, 0, nil)
			def.WASMBytes = []byte{2}
			if err := store.DeployWorkflowDef(ctx, &def); !errors.Is(err, ErrWorkflowDefInUse) {
				t.Fatalf("replacement under open run: %v", err)
			}
			checkWorkflowMaxMemory(t, store, name, 1, 0, nil)
		})
	}
}

type workflowMaxMemoryShard struct {
	WorkflowStore
	read func(context.Context, string, int) (int, error)
}

func (s *workflowMaxMemoryShard) LoadWorkflowMaxMemoryMB(ctx context.Context, name string, version int) (int, error) {
	return s.read(ctx, name, version)
}

func TestShardedWorkflowMaxMemoryReadsDesignatedShard(t *testing.T) {
	staleReads := 0
	stale := &workflowMaxMemoryShard{read: func(context.Context, string, int) (int, error) {
		staleReads++
		return 192, nil
	}}
	const name = "memory-sharded"
	store := &ShardedStore{shards: []*Shard{{Store: stale}, {Store: stale}}}
	designated := store.getShard(name)
	readErr := errors.New("definition shard unavailable")
	for _, tc := range []struct {
		name string
		mb   int
		err  error
	}{
		{"request", 64, nil}, {"default", 0, nil}, {"error", 0, readErr}, {"miss", 0, sql.ErrNoRows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			designated.Store = &workflowMaxMemoryShard{read: func(_ context.Context, gotName string, version int) (int, error) {
				calls++
				if gotName != name || version != 7 {
					t.Fatalf("forwarded %s v%d, want %s v7", gotName, version, name)
				}
				return tc.mb, tc.err
			}}
			checkWorkflowMaxMemory(t, store, name, 7, tc.mb, tc.err)
			if calls != 1 || staleReads != 0 {
				t.Fatalf("read counts for designated shard and replica = %d and %d", calls, staleReads)
			}
		})
	}
	designated.Store = &mockShardStore{}
	if _, err := store.LoadWorkflowMaxMemoryMB(context.Background(), name, 7); err == nil || staleReads != 0 {
		t.Fatalf("missing designated reader: err=%v, replica reads=%d", err, staleReads)
	}
	if _, err := (&ShardedStore{}).LoadWorkflowMaxMemoryMB(context.Background(), name, 7); err == nil {
		t.Fatal("missing designated shard succeeded")
	}
}

func TestLibraryInstallWorkflowMaxMemory(t *testing.T) {
	for _, tc := range []struct {
		name string
		rig  func(*testing.T) *libInstallRig
	}{{"postgres", newPostgresLibRig}, {"mssql", newMSSQLLibRig}} {
		t.Run(tc.name, func(t *testing.T) {
			rig := tc.rig(t)
			const (
				tenant  = "bc46ad20-a227-44f3-a6bf-a36115ab4202"
				library = "memory-request-library"
				version = "1.0.0"
			)
			member := libMember{name: library + "/workflow", version: 1, exposure: "internal", variant: 1}
			t.Cleanup(func() { rig.cleanup([]string{tenant}, library) })
			rig.registerPlugins(t, "slack-notify")
			rig.exec(t, "", `INSERT INTO library.bundles (library, bundle_version, published_by) VALUES (?, ?, 'tester')`, library, version)
			rig.seedMember(t, library, member)
			rig.exec(t, "", `INSERT INTO library.bundle_members (library, bundle_version, name, version)
				VALUES (?, ?, ?, ?)`, library, version, member.name, member.version)
			store := rig.store(tenant)
			install := func() {
				t.Helper()
				if _, err := store.InstallLibraryBundle(context.Background(), InstallLibraryRequest{
					Library: library, BundleVersion: version,
				}); err != nil {
					t.Fatal(err)
				}
			}
			install()
			checkWorkflowMaxMemory(t, store, member.name, member.version, 0, nil)
			rig.exec(t, tenant, `UPDATE workflow_defs SET max_memory_mb = 64 WHERE tenant_id = ? AND name = ? AND version = ?`,
				tenant, member.name, member.version)
			install()
			checkWorkflowMaxMemory(t, store, member.name, member.version, 64, nil)
		})
	}
}
