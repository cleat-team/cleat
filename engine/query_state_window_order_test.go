package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

func seedStateWindowRun(t *testing.T, db *sql.DB, id string, version, age int, state any) {
	t.Helper()
	for _, statement := range []string{
		"INSERT INTO workflow_instances(id) VALUES ($1)",
		"INSERT INTO workflow_leases(id, created_at) VALUES ($1, '2026-01-01'::timestamptz - $2 * interval '1 day')",
		"INSERT INTO workflow_payloads(id, def_name, def_version, query_state) VALUES ($1, 'window', $2, $3)",
	} {
		args := []any{id}
		switch {
		case strings.Contains(statement, "workflow_leases"):
			args = append(args, age)
		case strings.Contains(statement, "workflow_payloads"):
			args = append(args, version, state)
		}
		if _, err := db.Exec(statement, args...); err != nil {
			t.Fatal(err)
		}
	}
}

func deployStateWindowDefs(t *testing.T, pg *PostgresStore) {
	t.Helper()
	for _, version := range []int{1, 2} {
		def := &WorkflowDef{Name: "window", Version: version, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}}
		if version == 1 {
			def.SortableStateKeys = []string{"rank"}
		}
		if err := pg.DeployWorkflowDef(context.Background(), def); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOrderedSealedStateWindow(t *testing.T) {
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "orderedsealedwindow")
	pg := sealedStore(t, db, DefaultTenantUUID)
	deployStateWindowDefs(t, pg)
	if err := pg.MarkPayloadEncryptionEnabled(ctx); err != nil {
		t.Fatal(err)
	}
	tc, err := pg.encryption.forTenant(DefaultTenantUUID)
	if err != nil {
		t.Fatal(err)
	}
	prefix := strings.Repeat("x", 511) + "é" + strings.Repeat("x", 88)
	for _, run := range []struct {
		id, state    string
		age, version int
	}{
		{"old", `{"rank":"0"}`, 50, 1},
		{"z-cut", `{"rank":"0"}`, 10, 1},
		{"a-cut", `{"rank":"00"}`, 10, 1},
		{"02-nul", `{"rank":"a\u0000","keep":"yes"}`, 8, 1},
		{"01-a", `{"rank":"a","keep":"yes"}`, 7, 1},
		{"03-long", fmt.Sprintf(`{"rank":%q}`, prefix+"z"), 6, 1},
		{"04-long", fmt.Sprintf(`{"rank":%q}`, prefix+"a"), 5, 1},
		{"empty", `{"rank":""}`, 4, 1},
		{"number", `{"rank":10}`, 3, 1},
		{"null", `{"rank":null}`, 3, 1},
		{"object", `{"rank":{},"extra":"` + strings.Repeat("x", 1024) + `"}`, 3, 1},
		{"missing", "", 2, 1},
		{"undeclared", `{"rank":"00"}`, 1, 2},
		{"damaged", "", 0, 1},
	} {
		var stored any
		if run.state != "" {
			stored, err = encryptJSONColumnForStorage(run.state, tc)
			if err != nil {
				t.Fatal(err)
			}
		}
		if run.id == "damaged" {
			stored = `"not valid ciphertext"`
		}
		seedStateWindowRun(t, db, run.id, run.version, run.age, stored)
	}

	seedStateWindowRun(t, db, "wrong-status", 1, 0, `{"rank":"0"}`)
	if _, err := db.Exec("UPDATE workflow_leases SET status = 'done' WHERE id = 'wrong-status'"); err != nil {
		t.Fatal(err)
	}

	// The same definition/version declares rank for the other tenant.
	// Neither that declaration nor the newer run may affect this window.
	const otherTenant = "00000000-0000-0000-0000-000000004647"
	if _, err := db.Exec("INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, 'window-other')", otherTenant); err != nil {
		t.Fatal(err)
	}
	other := pg.WithTenant(otherTenant)
	otherDef := &WorkflowDef{Name: "window", Version: 2, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}
	if err := other.DeployWorkflowDef(ctx, otherDef); err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.StartNewRun(ctx, "wrong-tenant", "window", 2, []byte("{}"), "", otherTenant, 0); err != nil {
		t.Fatal(err)
	}
	if err := pg.DeployWorkflowDef(ctx, &WorkflowDef{Name: "other-window", Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pg.StartNewRun(ctx, "wrong-definition", "other-window", 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}

	filter := WorkflowFilter{OrderState: "rank", Status: "ready", DefName: "window", OrderAsc: true, IncludeState: true, Limit: 20}
	check := func(f WorkflowFilter, want []string) *QueryStateWindowResult {
		t.Helper()
		res, err := pg.SearchQueryStateWindow(ctx, f, 12)
		if err != nil {
			t.Fatal(err)
		}
		if got := publishedIDs2(res.Runs); !slices.Equal(got, want) {
			t.Fatalf("page = %v, want %v", got, want)
		}
		return res
	}
	asc := []string{"empty", "z-cut", "01-a", "02-nul", "03-long", "04-long", "missing", "null", "number", "object", "undeclared"}
	complete := check(filter, asc)
	if complete.Matched != len(asc) || complete.Scanned != 12 || complete.Unreadable != 1 || !complete.Exhausted {
		t.Fatalf("unexpected window counters: %+v", complete)
	}
	for i, run := range complete.Runs {
		v := run.ListSortValue
		if v == nil || v.Absent != (i >= 6) || run.StateVersion == nil {
			t.Fatalf("incorrect hydration for %s: %+v", run.ID, run)
		}
		if i == 4 || i == 5 {
			if string(v.Bytes) != prefix[:512] {
				t.Fatalf("wrong byte cut for %s: %d bytes", run.ID, len(v.Bytes))
			}
		}
	}
	if got := complete.Runs[3]; got.State["rank"] != "a\x00" || string(got.ListSortValue.Bytes) != "a" {
		t.Fatalf("wrong NUL handling for %s: %+v", got.ID, got)
	}
	filter.OrderAsc = false
	check(filter, []string{"04-long", "03-long", "02-nul", "01-a", "z-cut", "empty", "undeclared", "object", "number", "null", "missing"})
	filter.OrderAsc = true
	filter.Limit = 4
	first := check(filter, asc[:4])
	filter.Offset, filter.Limit = 2, 2
	second := check(filter, publishedIDs2(first.Runs)[2:])
	if second.Matched != first.Matched {
		t.Fatalf("offset changed the match count: %d vs %d", second.Matched, first.Matched)
	}
	filter.QueryState = map[string]string{"keep": "yes"}
	filter.QueryStateNe = map[string]string{"unknown": "never"}
	filter.Offset = 0
	check(filter, []string{"01-a", "02-nul"})
	filter.QueryState, filter.QueryStateNe = nil, nil
	filter.MaxStateBytes = 12
	check(filter, asc[:2])
	filter.Offset, filter.Limit = 8, 2
	var budget *ListedStateTooLargeError
	if _, err := pg.SearchQueryStateWindow(ctx, filter, 12); !errors.As(err, &budget) || budget.Runs != 2 {
		t.Fatalf("budget error = %v, want refusal at the second winner", err)
	}
	filter.StateKeys = []string{"rank"}
	check(filter, asc[8:10])
	filter.After = &WorkflowListPosition{ID: "01-a"}
	if _, err := pg.SearchQueryStateWindow(ctx, filter, 12); !errors.Is(err, ErrQueryStateWindowOrder) {
		t.Fatalf("cursor error = %v", err)
	}
	seedStateWindowRun(t, db, "null-identity", 1, 0, `{"rank":"present"}`)
	if _, err := db.Exec("UPDATE workflow_payloads SET def_name = NULL, def_version = NULL WHERE id = 'null-identity'"); err != nil {
		t.Fatal(err)
	}
	absent, err := pg.SearchQueryStateWindow(ctx, WorkflowFilter{OrderState: "rank", IDPrefix: "null-identity"}, 1)
	if err != nil || len(absent.Runs) != 1 || absent.Runs[0].ListSortValue == nil || !absent.Runs[0].ListSortValue.Absent {
		t.Fatalf("null definition identity: page=%+v err=%v", absent, err)
	}

}

func TestOrderedStateWindowNativeIDParity(t *testing.T) {
	admin := testutil.SuiteTestDB(t, "windowlocaleadmin")
	ctx := context.Background()
	name := fmt.Sprintf("cleat_window_icu_%d", os.Getpid())
	if _, err := admin.Exec("CREATE DATABASE " + name + " TEMPLATE template0 LOCALE_PROVIDER icu ICU_LOCALE 'en-US' LC_COLLATE 'C' LC_CTYPE 'C'"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pq.NewConfig(testutil.PostgresTestDSN())
	if err != nil {
		t.Fatal("parse PostgreSQL test DSN")
	}
	cfg.Database = name
	conn, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { db.Close() })
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
	pg := NewPostgresStore(db)
	deployStateWindowDefs(t, pg)
	longID := strings.Repeat("z", 1025)
	for _, id := range []string{"a-1", "B-1", "b-2", "a-3", "B-3", "b-4", longID} {
		state := `{}`
		if slices.Contains([]string{"a-1", "B-1", "b-2", longID}, id) {
			state = `{"rank":"same"}`
		}
		seedStateWindowRun(t, db, id, 1, 0, state)
	}
	for _, asc := range []bool{true, false} {
		filter := WorkflowFilter{OrderState: "rank", DefName: "window", OrderAsc: asc, Limit: 20}
		win, err := pg.SearchQueryStateWindow(ctx, filter, 20)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"a-1", "B-1", "b-2", "a-3", "B-3", "b-4", longID}
		if !asc {
			slices.Reverse(want[:3])
			slices.Reverse(want[3:])
		}
		filter.Limit = 2
		var traversal []string
		for range 5 {
			page, err := pg.ListWorkflows(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			traversal = append(traversal, publishedIDs2(page)...)
			if len(page) < filter.Limit {
				break
			}
			last := page[len(page)-1]
			filter.After = &WorkflowListPosition{ID: last.ID, StateSortValue: last.ListSortValue}
		}
		if got := publishedIDs2(win.Runs); !slices.Equal(got, want) || !slices.Equal(got, traversal) {
			t.Fatalf("asc=%t: window=%v S3=%v want=%v", asc, shortWindowIDs(got), shortWindowIDs(traversal), shortWindowIDs(want))
		}
		for i, run := range win.Runs {
			if run.ListSortValue.Absent != (i >= 3) {
				t.Fatalf("asc=%t: wrong absence at position %d", asc, i)
			}
		}
	}
}

func shortWindowIDs(ids []string) []string {
	out := slices.Clone(ids)
	for i, id := range out {
		if len(id) > 1024 {
			out[i] = "<long ID>"
		}
	}
	return out
}
