package engine

// cleat#3848. A workflow's start input and a schedule's input are JSON, and a scalar is JSON: `"Alice"`, `5`,
// `true` and `null` have to be storable on every backend, as an object is. On SQL Server the two CHECK
// constraints ck_workflow_instances_input and ck_workflow_schedules_input used the one-argument isjson, which is
// 0 for a bare scalar, so StartNewRun and CreateSchedule failed with "conflicted with the CHECK constraint".
// migrations/mssql/054_a_json_scalar_input_is_stored.sql (SQL Server) recreates both with isjson(x, VALUE). This
// is the input-side twin of TestAnUpdateResultThatIsAJSONScalarIsStored (cleat#3816).
//
// What is NOT accepted is pinned too, because the repair widened a predicate and a test that only checks the new
// values would pass against one that accepted anything: `{` is not JSON on any backend. On SQL Server the
// refusal is also asserted to be the recreated constraint, by name, and the catalogue is asked what the two
// constraints say, so a migration that dropped one and forgot to re-add it cannot pass on "{" being refused by
// something else.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/engine/testutil"
)

// mssqlCheckConstraintViolated is SQL Server error 547, "The INSERT statement conflicted with the CHECK
// constraint": the number a refused input arrives as.
const mssqlCheckConstraintViolated = 547

// storedInputEquals reports whether two JSON texts decode to the same value. PostgreSQL's jsonb re-spaces an object, so
// the bytes that come back are not always the bytes that went in.
func storedInputEquals(t *testing.T, got, want string) bool {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Errorf("stored input %q is not JSON: %v", got, err)
		return false
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("test value %q is not JSON: %v", want, err)
	}
	return reflect.DeepEqual(g, w)
}

func TestAJSONScalarInputIsStored(t *testing.T) {
	inputs := []string{`{"a":1}`, `[1,2]`, `"Alice"`, `"a\"b"`, `5`, `1.5`, `true`, `false`, `null`}

	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			base, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, base)
			truncateAll(t, base)
			ctx := context.Background()

			// A refused write must be the recreated constraint on SQL Server, not some other failure.
			wantRefusedBy := func(t *testing.T, err error, constraint string) {
				t.Helper()
				if backend.Name() != "mssql" {
					return
				}
				var msErr mssql.Error
				if !errors.As(err, &msErr) {
					t.Errorf("refusal is %T (%v), want a SQL Server error", err, err)
					return
				}
				if msErr.Number != mssqlCheckConstraintViolated || !strings.Contains(msErr.Message, constraint) {
					t.Errorf("refusal = %d %q, want %d naming %s", msErr.Number, msErr.Message, mssqlCheckConstraintViolated, constraint)
				}
			}

			t.Run("workflow input", func(t *testing.T) {
				for _, in := range inputs {
					id, _, err := base.StartNewRun(ctx, "", "test-workflow", 1, json.RawMessage(in), "", DefaultTenantUUID, 0)
					if err != nil {
						t.Errorf("StartNewRun(input=%s) = %v; want it stored", in, err)
						continue
					}
					wf, err := base.GetWorkflowByID(ctx, id)
					if err != nil {
						t.Errorf("GetWorkflowByID after input=%s: %v", in, err)
						continue
					}
					if !storedInputEquals(t, string(wf.Input), in) {
						t.Errorf("input %s read back as %s", in, wf.Input)
					}
				}
				_, _, err := base.StartNewRun(ctx, "", "test-workflow", 1, json.RawMessage(`{`), "", DefaultTenantUUID, 0)
				if err == nil {
					t.Errorf("StartNewRun(input=`{`) stored text that is not JSON")
					return
				}
				wantRefusedBy(t, err, "ck_workflow_instances_input")
			})

			t.Run("schedule input", func(t *testing.T) {
				create := func(name string, in string) error {
					return base.CreateSchedule(ctx, Schedule{
						Name:           name,
						DefName:        "test-workflow",
						EntryPoint:     "main",
						CronExpression: "0 3 * * *",
						NextRunAt:      time.Now().Add(time.Hour),
						Input:          json.RawMessage(in),
					})
				}
				for i, in := range inputs {
					name := fmt.Sprintf("scalar-input-%d", i)
					if err := create(name, in); err != nil {
						t.Errorf("CreateSchedule(input=%s) = %v; want it stored", in, err)
						continue
					}
					all, err := base.ListSchedules(ctx)
					if err != nil {
						t.Errorf("ListSchedules after input=%s: %v", in, err)
						continue
					}
					found := false
					for _, s := range all {
						if s.Name != name {
							continue
						}
						found = true
						if !storedInputEquals(t, string(s.Input), in) {
							t.Errorf("schedule input %s read back as %s", in, s.Input)
						}
					}
					if !found {
						t.Errorf("schedule %q created with input=%s is not listed", name, in)
					}
				}
				err := create("malformed-input", `{`)
				if err == nil {
					t.Errorf("CreateSchedule(input=`{`) stored text that is not JSON")
					return
				}
				wantRefusedBy(t, err, "ck_workflow_schedules_input")
			})

			if backend.Name() != "mssql" {
				return
			}
			t.Run("catalogue", func(t *testing.T) {
				admin := testutil.MSSQLAdminDB(t, testutil.MSSQLTestDB(t))
				for _, c := range []struct{ name, table string }{
					{"ck_workflow_instances_input", "dbo.workflow_instances"},
					{"ck_workflow_schedules_input", "dbo.workflow_schedules"},
				} {
					rows, err := admin.QueryContext(ctx,
						`SELECT definition FROM sys.check_constraints WHERE name = @p1 AND parent_object_id = OBJECT_ID(@p2)`,
						c.name, c.table)
					if err != nil {
						t.Errorf("read %s: %v", c.name, err)
						continue
					}
					var defs []string
					for rows.Next() {
						var d string
						if err := rows.Scan(&d); err != nil {
							t.Errorf("scan %s: %v", c.name, err)
						}
						defs = append(defs, d)
					}
					rows.Close()
					if len(defs) != 1 {
						t.Errorf("%s: %d constraints named so on %s, want exactly 1", c.name, len(defs), c.table)
						continue
					}
					if want := "(isjson([input],VALUE)=(1))"; defs[0] != want {
						t.Errorf("%s definition = %q, want %q", c.name, defs[0], want)
					}
				}
			})
		})
	}
}
