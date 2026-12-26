package main

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

type stateWindowTestConnector struct {
	sqldriver.Connector
	beforeQuery func(context.Context, string) error
}

func (c stateWindowTestConnector) Connect(ctx context.Context) (sqldriver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return stateWindowTestConn{Conn: conn, beforeQuery: c.beforeQuery}, nil
}

type stateWindowTestConn struct {
	sqldriver.Conn
	beforeQuery func(context.Context, string) error
}

func (c stateWindowTestConn) BeginTx(ctx context.Context, opts sqldriver.TxOptions) (sqldriver.Tx, error) {
	return c.Conn.(sqldriver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c stateWindowTestConn) QueryContext(ctx context.Context, query string, args []sqldriver.NamedValue) (sqldriver.Rows, error) {
	if err := c.beforeQuery(ctx, query); err != nil {
		return nil, err
	}
	return c.Conn.(sqldriver.QueryerContext).QueryContext(ctx, query, args)
}

func TestSealedStateOrderWindowRoute(t *testing.T) {
	ctx := context.Background()
	for i, tc := range []struct {
		name, suffix, message                    string
		disabled, sharded, markerFails, bigState bool
		deletions, status, winnerReads, total    int
		want                                     []string
	}{
		{name: "marked", status: 200, winnerReads: 1, total: 4, want: []string{"a", "b"}},
		{name: "offset", suffix: "&offset=2", status: 200, winnerReads: 1, total: 4, want: []string{"c", "d"}},
		{name: "reselect", status: 200, deletions: 1, bigState: true, winnerReads: 2, total: 3, want: []string{"b", "c"}},
		{name: "exhausted", status: 503, deletions: 3, winnerReads: 3},
		{name: "after_read_marker", status: 503, markerFails: true, bigState: true, winnerReads: 1},
		{name: "page_budget", status: 422, bigState: true, winnerReads: 1, message: "byte limit"},
		{name: "disabled", suffix: "&cursor=malformed", status: 422, disabled: true, message: "--query-state-search-window"},
		{name: "sharded", suffix: "&cursor=malformed", status: 422, sharded: true, message: "--encrypt-sensitive-payloads"},
		{name: "cursor", suffix: "&cursor=malformed", status: 400, message: "offset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.SuiteTestDB(t, fmt.Sprintf("statewindowroute%d", i))
			const name = "window-route"
			writer := engine.NewPostgresStore(db)
			if err := writer.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: name, Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"a", "b", "c", "d"} {
				if _, _, err := writer.StartNewRun(ctx, id, name, 1, []byte("{}"), "", engine.DefaultTenantUUID, 0); err != nil {
					t.Fatal(err)
				}
				if id == "d" {
					continue
				}
				extra := ""
				if tc.bigState && (tc.deletions == 0 && id == "a" || tc.deletions == 1 && id == "b") {
					extra = strings.Repeat("x", maxListedStateBytes)
				}
				if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = jsonb_build_object('rank', $1::text, 'extra', $2::text) WHERE id = $1`, id, extra); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.markerFails {
				if err := writer.MarkPayloadEncryptionEnabled(ctx); err != nil {
					t.Fatal(err)
				}
			}
			config, err := pq.NewConfig(testutil.PostgresTestDSN())
			if err != nil {
				t.Fatal("parse PostgreSQL test DSN")
			}
			if err := db.QueryRow("SELECT current_database()").Scan(&config.Database); err != nil {
				t.Fatal(err)
			}
			base, err := pq.NewConnectorConfig(config)
			if err != nil {
				t.Fatal(err)
			}
			winnerReads, markerReads := 0, 0
			pool := sql.OpenDB(stateWindowTestConnector{Connector: base, beforeQuery: func(ctx context.Context, query string) error {
				if strings.Contains(query, "SELECT EXISTS(SELECT 1 FROM payload_encryption_ever_enabled)") {
					markerReads++
					if tc.markerFails && markerReads == 2 {
						return errors.New("injected marker read failure")
					}
				}
				// The provisional second winner is oversized. Once the first
				// winner is gone, the next selection sees its updated state.
				if tc.deletions == 1 && winnerReads == 1 && strings.Contains(query, "row_number() OVER (ORDER BY c.id)") {
					if _, err := db.ExecContext(ctx, `UPDATE workflow_payloads SET query_state = '{"rank":"b"}' WHERE id = 'b'`); err != nil {
						return err
					}
				}
				if strings.Contains(query, "AND l.id IN (") {
					winnerReads++
					if winnerReads <= tc.deletions {
						id := string(rune('a' + winnerReads - 1))
						_, err := db.ExecContext(ctx, "DELETE FROM workflow_leases WHERE id = $1", id)
						return err
					}
				}
				return nil
			}})
			t.Cleanup(func() { pool.Close() })
			enc, err := engine.NewPayloadEncryption(base64.StdEncoding.EncodeToString(make([]byte, 32)))
			if err != nil {
				t.Fatal(err)
			}
			store := engine.NewPostgresStore(pool).WithEncryption(enc, true)
			api := newTestAPIServer(&mockStore{})
			api.store = store
			if tc.sharded {
				sh, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "a"}}, []engine.WorkflowStore{store}, []func() error{func() error { return nil }})
				if err != nil {
					t.Fatal(err)
				}
				api.store = sh
			}
			if !tc.disabled {
				api.queryStateSearchWindow = 10
			}
			rec := httptest.NewRecorder()
			api.handleWorkflowsList(rec, httptest.NewRequest(http.MethodGet, "/api/workflows?order_by=state.rank&direction=asc&def_name="+name+"&include=state&limit=2"+tc.suffix, nil))
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.message) ||
				winnerReads != tc.winnerReads || rec.Header().Get(hdrNextCursor) != "" {
				t.Fatalf("status=%d, winner reads=%d, headers=%v, body=%s", rec.Code, winnerReads, rec.Header(), rec.Body)
			}
			if tc.markerFails && markerReads != 2 {
				t.Fatalf("marker reads = %d, want 2", markerReads)
			}
			if tc.status != 200 {
				for _, header := range []string{"X-Total-Count", hdrQueryStateWindow, hdrQueryStateScanned, hdrQueryStateExhausted, hdrQueryStateUnreadable} {
					if rec.Header().Get(header) != "" {
						t.Fatalf("error includes success header %s", header)
					}
				}
				if tc.name == "exhausted" && rec.Header().Get("Retry-After") != "1" {
					t.Fatalf("missing retry header: %v", rec.Header())
				}
				return
			}
			count := fmt.Sprint(tc.total)
			if rec.Header().Get("X-Total-Count") != count || rec.Header().Get(hdrQueryStateScanned) != count ||
				rec.Header().Get(hdrQueryStateWindow) != "10" || rec.Header().Get(hdrQueryStateUnreadable) != "0" ||
				rec.Header().Get(hdrQueryStateExhausted) != "false" {
				t.Fatalf("window headers = %v", rec.Header())
			}
			var runs []engine.WorkflowInstance
			if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, run := range runs {
				ids = append(ids, run.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("ids = %v, want %v", ids, tc.want)
			}
		})
	}
}
