package engine

// cleat#4878 S5: WorkflowDef.CarryForwardOnConflict makes the conflict arm of each store's
// DeployWorkflowDef keep the matched row's exposure, disabled_at, gc_eligible and
// input_validation_disabled as they are at write time. The zero value keeps the policy every
// other writer relies on: the arm assigns the payload.

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestCarryForwardOnConflictKeepsTheMatchedRowsFourColumns(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			db := adminDBFor(t, backend)

			ph := func(n int) string {
				switch backend.Name() {
				case "mysql":
					return "?"
				case "mssql":
					return fmt.Sprintf("@p%d", n)
				}
				return fmt.Sprintf("$%d", n)
			}
			t0 := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
			t1 := t0.Add(time.Hour)
			t2 := t0.Add(2 * time.Hour)

			type row struct {
				name       string
				carry      bool
				payloadAt  func(time.Time) *time.Time
				wantExpose ExposureClass
			}
			at := func(v time.Time) *time.Time { return &v }
			// cf-set / cf-zero carry non-nil timestamps; the -nil rows carry NULL at insert and
			// at redeploy, which covers MySQL IF and SQL Server CASE typing with a NULL parameter.
			rows := []row{
				{name: "cf-set", carry: true, wantExpose: "internal"},
				{name: "cf-zero", carry: false, wantExpose: "public"},
				{name: "cf-set-nil", carry: true, wantExpose: "internal"},
				{name: "cf-zero-nil", carry: false, wantExpose: "public"},
			}
			isNil := func(name string) bool { return len(name) > 4 && name[len(name)-4:] == "-nil" }

			deploy := func(r row, minVersion int, disabled *time.Time) {
				t.Helper()
				if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
					Name: r.name, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d, byte(minVersion)},
					ABIVersion: 1, MinVersion: minVersion,
					Exposure: "public", DisabledAt: disabled,
					CarryForwardOnConflict: r.carry,
				}); err != nil {
					t.Fatalf("deploy %s (minVersion %d): %v", r.name, minVersion, err)
				}
			}
			read := func(r row) WorkflowDef {
				t.Helper()
				defs, err := store.ListWorkflowDefs(ctx, r.name)
				if err != nil {
					t.Fatalf("ListWorkflowDefs(%s): %v", r.name, err)
				}
				for _, d := range defs {
					if d.Version == 1 {
						return d
					}
				}
				t.Fatalf("ListWorkflowDefs(%s) has no v1", r.name)
				return WorkflowDef{}
			}

			for _, r := range rows {
				// 1. insert: the payload values are written.
				var first *time.Time
				if !isNil(r.name) {
					first = at(t0)
				}
				deploy(r, 1, first)
				d := read(r)
				if d.Exposure != "public" || d.GCEligible || d.InputValidationDisabled || (first == nil) != (d.DisabledAt == nil) {
					t.Fatalf("%s %s: insert did not write the payload: exposure=%q gc=%v ivd=%v disabled_at=%v", backend.Name(), r.name, d.Exposure, d.GCEligible, d.InputValidationDisabled, d.DisabledAt)
				}
				// 2. raw UPDATE changes the four columns.
				upd := fmt.Sprintf(`UPDATE workflow_defs SET exposure = 'internal', disabled_at = %s, gc_eligible = %s, input_validation_disabled = %s WHERE name = %s AND version = 1`,
					ph(1), ph(2), ph(3), ph(4))
				if _, err := db.ExecContext(ctx, upd, t1, true, true, r.name); err != nil {
					t.Fatalf("%s: raw update of %s: %v", backend.Name(), r.name, err)
				}
				// 3. redeploy with different bytes (MinVersion 2 shows the conflict arm ran).
				var second *time.Time
				if !isNil(r.name) {
					second = at(t2)
				}
				deploy(r, 2, second)
				d = read(r)
				if d.MinVersion != 2 {
					t.Fatalf("%s %s: MinVersion=%d, want 2: the conflict arm did not run", backend.Name(), r.name, d.MinVersion)
				}
				if d.Exposure != r.wantExpose {
					t.Errorf("%s %s: exposure=%q, want %q (carry=%v)", backend.Name(), r.name, d.Exposure, r.wantExpose, r.carry)
				}
				if d.GCEligible != r.carry {
					t.Errorf("%s %s: gc_eligible=%v, want %v (carry=%v)", backend.Name(), r.name, d.GCEligible, r.carry, r.carry)
				}
				if d.InputValidationDisabled != r.carry {
					t.Errorf("%s %s: input_validation_disabled=%v, want %v (carry=%v)", backend.Name(), r.name, d.InputValidationDisabled, r.carry, r.carry)
				}
				switch {
				case r.carry && (d.DisabledAt == nil || !d.DisabledAt.UTC().Truncate(time.Second).Equal(t1)):
					t.Errorf("%s %s: disabled_at=%v, want the row's %v (carry)", backend.Name(), r.name, d.DisabledAt, t1)
				case !r.carry && isNil(r.name) && d.DisabledAt != nil:
					t.Errorf("%s %s: disabled_at=%v, want NULL from the payload (zero value)", backend.Name(), r.name, d.DisabledAt)
				case !r.carry && !isNil(r.name) && (d.DisabledAt == nil || !d.DisabledAt.UTC().Truncate(time.Second).Equal(t2)):
					t.Errorf("%s %s: disabled_at=%v, want the payload's %v (zero value)", backend.Name(), r.name, d.DisabledAt, t2)
				}
			}
		})
	}
}
