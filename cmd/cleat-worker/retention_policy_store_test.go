package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

func TestRetentionPolicySweepOnEveryDialect(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			db := testutil.TestDB(t, d)
			resetPolicyBounds(t, db)
			resetDefaultTenantPolicy(t, db, d)
			t.Cleanup(func() { resetPolicyBounds(t, db); resetDefaultTenantPolicy(t, db, d) })
			st := policyStore(db, d, engine.DefaultTenantUUID)
			ctx := context.Background()
			writer := st.(engine.TenantPolicyWriter)
			setPolicy := func(p engine.TenantPolicy) {
				t.Helper()
				_, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := writer.WriteTenantPolicy(ctx, p, rev); err != nil {
					t.Fatal(err)
				}
			}
			def := fmt.Sprintf("retention-policy-%d", time.Now().UnixNano())
			if err := st.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: def, Version: 1, WASMBytes: []byte{0, 97, 115, 109}, ABIVersion: 1, MinVersion: 1}); err != nil {
				t.Fatal(err)
			}
			start := func(label string) string {
				t.Helper()
				id := def + "-" + label
				if _, _, err := st.StartNewRun(ctx, id, def, 1, []byte(`{}`), "", engine.DefaultTenantUUID, 0); err != nil {
					t.Fatal(err)
				}
				if err := st.TerminateWorkflow(ctx, id, "retention-test"); err != nil {
					t.Fatal(err)
				}
				return id
			}
			at := time.Now().UTC().AddDate(0, 0, 10)
			w := newTestWorkerFromStore(st)
			defer w.cancel()
			for _, mode := range []string{"tenant", "flag", "bound"} {
				t.Run(mode, func(t *testing.T) {
					resetPolicyBounds(t, db)
					id := start(mode)
					flag := 0
					p := engine.TenantPolicy{RetentionCompleted: engine.RetentionWindow{Days: 200000}}
					if mode == "flag" {
						flag = 200000
						p = engine.TenantPolicy{}
					}
					if mode == "bound" {
						p.RetentionCompleted.Days = 7
						if _, err := db.Exec(`UPDATE tenant_policy_bounds SET retention_completed_floor_days = 200000`); err != nil {
							t.Fatal(err)
						}
					}
					setPolicy(p)
					w.runRetentionSweepAt(at, 0, flag, 0)
					if wf, err := st.GetWorkflowByID(ctx, id); err != nil || wf == nil {
						t.Fatalf("%s huge input removed row: %v", mode, err)
					}
					resetPolicyBounds(t, db)
					setPolicy(engine.TenantPolicy{RetentionCompleted: engine.RetentionWindow{Days: 7}})
					w.runRetentionSweepAt(at, 0, 0, 0)
					if wf, err := st.GetWorkflowByID(ctx, id); err != nil || wf != nil {
						t.Fatalf("%s sane positive did not remove row", mode)
					}
				})
			}
			id := start("known-negative")
			setPolicy(engine.TenantPolicy{})
			w.runRetentionSweepAt(at, 0, 0, 0)
			if wf, err := st.GetWorkflowByID(ctx, id); err != nil || wf == nil {
				t.Fatalf("unset flag-0 arm deleted row: %v", err)
			}
			setPolicy(engine.TenantPolicy{RetentionCompleted: engine.RetentionWindow{Days: 7}})
			preview := w.previewRetentionSweepWindow(0, 0, 0, 0)
			if preview.Windows.Completed.Days != 7 || preview.Windows.Completed.Source != "tenant" {
				t.Fatalf("preview=%+v", preview)
			}
		})
	}
}

func TestRetentionPolicyPostgresZeroFlagsRows(t *testing.T) {
	db := testutil.SuiteTestDB(t, "cleat_retention_policy_rows")
	rls := testutil.OpenPostgresRLSTestDB(t, db)
	const other = "66666666-0000-4000-8000-000037070006"
	rig := postgresHBRig(t, db, rls, true, other)
	rig.register(t, other)
	resetPolicyBounds(t, db)
	t.Cleanup(func() { resetPolicyBounds(t, db); resetDefaultTenantPolicy(t, db, testutil.DialectPostgres) })
	ctx := context.Background()
	at := time.Now().UTC().AddDate(0, 0, 10)
	for _, arm := range []string{"events", "completed", "dead_lettered"} {
		for _, target := range []string{engine.DefaultTenantUUID, other} {
			t.Run(arm+"/"+target, func(t *testing.T) {
				for _, tenant := range []string{engine.DefaultTenantUUID, other} {
					if _, err := db.Exec(`DELETE FROM tenant_settings WHERE tenant_id = $1`, tenant); err != nil {
						t.Fatal(err)
					}
					st := engine.NewPostgresStore(rls).WithTenant(tenant)
					p := engine.TenantPolicy{}
					if tenant == target {
						switch arm {
						case "events":
							p.RetentionEvents.Days = 7
						case "completed":
							p.RetentionCompleted.Days = 7
						case "dead_lettered":
							p.RetentionDeadLetter.Days = 7
						}
					}
					_, rev, err := st.ReadTenantPolicyForUpdate(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if err := st.WriteTenantPolicy(ctx, p, rev); err != nil {
						t.Fatal(err)
					}
				}
				ids := map[string][]string{}
				for _, tenant := range []string{engine.DefaultTenantUUID, other} {
					st := engine.NewPostgresStore(rls).WithTenant(tenant)
					def := fmt.Sprintf("rp-%s-%d", arm, time.Now().UnixNano())
					if err := st.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: def, Version: 1, WASMBytes: []byte{0, 97, 115, 109}, ABIVersion: 1, MinVersion: 1}); err != nil {
						t.Fatal(err)
					}
					for i, age := range []int{10, 2} {
						id := fmt.Sprintf("%s-%d", def, i)
						ids[tenant] = append(ids[tenant], id)
						status := "failed"
						if arm == "dead_lettered" {
							status = "dead_lettered"
						}
						testutil.SeedRun(t, db, testutil.RunSeed{ID: id, TenantID: tenant, DefName: def, Status: status})
						if _, err := db.Exec(`UPDATE workflow_payloads SET completed_at = $2, compaction_state = '{}' WHERE id = $1`, id, at.AddDate(0, 0, -age)); err != nil {
							t.Fatal(err)
						}
						if _, err := db.Exec(`INSERT INTO event_history (workflow_id, step, tenant_id, event_type) VALUES ($1,0,$2,'call')`, id, tenant); err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() {
							_, _ = db.Exec(`DELETE FROM event_history WHERE workflow_id = $1`, id)
							_, _ = db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, id)
						})
					}
				}
				w := newTestWorkerFromStore(rig.ownStore)
				w.storeTenantID = engine.DefaultTenantUUID
				w.storeFactory = rig.factory
				w.claimAcrossTenants = true
				defer w.cancel()
				w.runRetentionSweepAt(at, 0, 0, 0)
				for tenant, list := range ids {
					for i, id := range list {
						removed := tenant == target && i == 0
						var runs, events, compaction int
						if err := db.QueryRow(`SELECT count(*) FROM workflow_instances WHERE id=$1`, id).Scan(&runs); err != nil {
							t.Fatal(err)
						}
						if err := db.QueryRow(`SELECT count(*) FROM event_history WHERE workflow_id=$1`, id).Scan(&events); err != nil {
							t.Fatal(err)
						}
						if err := db.QueryRow(`SELECT count(*) FROM workflow_payloads WHERE id=$1 AND compaction_state IS NOT NULL`, id).Scan(&compaction); err != nil {
							t.Fatal(err)
						}
						if arm == "events" {
							want := 1
							if removed {
								want = 0
							}
							if runs != 1 || events != want || compaction != want {
								t.Fatalf("tenant %s row %d: runs/events/state=%d/%d/%d want 1/%d/%d", tenant, i, runs, events, compaction, want, want)
							}
						} else {
							want := 1
							if removed {
								want = 0
							}
							if runs != want || events != want {
								t.Fatalf("tenant %s row %d runs/events=%d/%d want %d/%d", tenant, i, runs, events, want, want)
							}
						}
					}
				}
			})
		}
	}
}
