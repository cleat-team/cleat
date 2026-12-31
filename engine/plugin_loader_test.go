package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/go-sql-driver/mysql"
	mssql "github.com/microsoft/go-mssqldb"
)

// ---------------------------------------------------------------------------
// Mock SQL driver for PluginLoader tests
//
// pluginLoaderMockDriver supports both Query and Exec with per-test
// configurable behavior (rows, errors, RowsAffected).
// ---------------------------------------------------------------------------

type plMockConfig struct {
	queryRows        [][]driver.Value // rows to return from Query
	queryErr         error            // if set, Query returns this error
	execRowsAffected int64            // RowsAffected value for Exec
	execErr          error            // if set, Exec returns this error
	queryCount       *int32           // if non-nil, incremented atomically on each Query call
}

var plMockState struct {
	mu      sync.Mutex
	counter int
}

func newPluginLoaderMockDB(cfg plMockConfig) *sql.DB {
	plMockState.mu.Lock()
	plMockState.counter++
	name := fmt.Sprintf("pl_mock_%d", plMockState.counter)
	plMockState.mu.Unlock()

	d := &plMockDriver{cfg: cfg}
	sql.Register(name, d)
	db, err := sql.Open(name, "")
	if err != nil {
		panic(err)
	}
	return db
}

type plMockDriver struct {
	driver.Driver
	cfg plMockConfig
}

func (d *plMockDriver) Open(name string) (driver.Conn, error) {
	return &plMockConn{driver: d}, nil
}

type plMockConn struct {
	driver.Conn
	driver *plMockDriver
}

func (c *plMockConn) Prepare(query string) (driver.Stmt, error) {
	return &plMockStmt{conn: c, query: query}, nil
}

func (c *plMockConn) Close() error { return nil }
func (c *plMockConn) Begin() (driver.Tx, error) {
	return &plMockTx{}, nil
}

type plMockTx struct{ driver.Tx }

func (t *plMockTx) Commit() error   { return nil }
func (t *plMockTx) Rollback() error { return nil }

type plMockStmt struct {
	conn  *plMockConn
	query string
}

func (s *plMockStmt) Close() error  { return nil }
func (s *plMockStmt) NumInput() int { return -1 }

func (s *plMockStmt) Exec(args []driver.Value) (driver.Result, error) {
	if s.conn.driver.cfg.execErr != nil {
		return nil, s.conn.driver.cfg.execErr
	}
	return &plMockResult{rowsAffected: s.conn.driver.cfg.execRowsAffected}, nil
}

type plMockResult struct {
	driver.Result
	rowsAffected int64
}

func (r *plMockResult) LastInsertId() (int64, error) { return 0, nil }
func (r *plMockResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

func (s *plMockStmt) Query(args []driver.Value) (driver.Rows, error) {
	if s.conn.driver.cfg.queryCount != nil {
		atomic.AddInt32(s.conn.driver.cfg.queryCount, 1)
	}
	if s.conn.driver.cfg.queryErr != nil {
		return nil, s.conn.driver.cfg.queryErr
	}
	rows := s.conn.driver.cfg.queryRows
	var cols []string
	if len(rows) > 0 {
		allCols := []string{"name", "version", "wasm_bytes", "config", "created_at", "deprecated"}
		n := len(rows[0])
		if n > len(allCols) {
			n = len(allCols)
		}
		cols = allCols[:n]
	}
	return &plMockRows{cols: cols, data: rows}, nil
}

type plMockRows struct {
	driver.Rows
	cols []string
	data [][]driver.Value
	pos  int
}

func (r *plMockRows) Columns() []string { return r.cols }
func (r *plMockRows) Close() error      { return nil }
func (r *plMockRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.pos])
	r.pos++
	return nil
}

// ---------------------------------------------------------------------------
// Shared wazero runtime for LoadPlugin and cache tests
// ---------------------------------------------------------------------------

var (
	testRT     *Runtime
	testRTOnce sync.Once
	testRTErr  error
)

func sharedRuntime(t *testing.T) *Runtime {
	t.Helper()
	testRTOnce.Do(func() {
		testRT, testRTErr = NewRuntime(context.Background(), 0, 0)
	})
	if testRTErr != nil {
		t.Fatalf("NewRuntime: %v", testRTErr)
	}
	return testRT
}

// ---------------------------------------------------------------------------
// Helper: build version rows for ResolvePlugin / ListPluginVersions tests
// ---------------------------------------------------------------------------

// makeVersionRows builds rows compatible with the plugin_defs SELECT (6 columns).
// Each version string is populated as: [name, version, wasm_bytes(nil), config({}),
// created_at(zero time), deprecated(false)].
func makeVersionRows(name string, versions []string) [][]driver.Value {
	rows := make([][]driver.Value, len(versions))
	for i, v := range versions {
		rows[i] = []driver.Value{name, v, nil, []byte("{}"), time.Time{}, false}
	}
	return rows
}

// standardCandidates is the common version set used across ResolvePlugin tests.
var standardVersions = []string{"1.0.0", "1.2.0", "1.3.0", "2.0.0", "2.1.0"}

// ============================================================================
// Section 1: ResolvePlugin
// ============================================================================

func TestPluginLoader_ResolveConstraintTypes(t *testing.T) {
	// Common set of deployed versions for a plugin named "myplugin".
	// The highest matching version should be returned for each constraint.
	tests := []struct {
		name       string
		constraint string
		want       string // expected resolved version, "" if error expected
		wantErr    bool
	}{
		{"empty/wildcard", "", "2.1.0", false},
		{"star wildcard", "*", "2.1.0", false},
		{"gte", ">=1.5.0", "2.1.0", false},
		{"tilde", "~1.2.0", "1.2.0", false},
		{"caret", "^1.2.0", "1.3.0", false},
		// These two were "exact_bug" and "bare_bug" until cleat#1243, asserting
		// wantErr: true with a comment calling it a KNOWN BUG. The defect was
		// pinned rather than fixed, so the suite went green on a resolver that
		// could not return the one version an exact constraint names -- and a
		// reader checking whether the forms were covered would have found that
		// they were.
		//
		// A pin is the right tool for a defect someone is tracking; it is the
		// wrong one when the fix is four lines, and it is actively harmful
		// without an issue number, because nothing ever brings it back up.
		{"exact", "=1.3.0", "1.3.0", false},
		{"bare", "2.0.0", "2.0.0", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newPluginLoaderMockDB(plMockConfig{
				queryRows: makeVersionRows("myplugin", standardVersions),
			})
			l := NewPluginLoader(db, nil)

			gotVer, gotDef, err := l.ResolvePlugin(context.Background(), "myplugin", tt.constraint)
			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error, got version=%q def=%v", gotVer, gotDef)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotVer != tt.want {
				t.Errorf("version = %q, want %q", gotVer, tt.want)
			}
			if gotDef == nil {
				t.Error("PluginDef should not be nil")
			} else if gotDef.Name != "myplugin" {
				t.Errorf("PluginDef.Name = %q, want %q", gotDef.Name, "myplugin")
			}
		})
	}
}

func TestPluginLoader_ResolveNoMatch(t *testing.T) {
	// DB has versions 1.0.0, 1.1.0, 1.2.0 but constraint requires >=2.0.0.
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: makeVersionRows("p", []string{"1.0.0", "1.1.0", "1.2.0"}),
	})
	l := NewPluginLoader(db, nil)

	_, _, err := l.ResolvePlugin(context.Background(), "p", ">=2.0.0")
	if err == nil {
		t.Fatal("expected error for no matching version")
	}
	if !strings.Contains(err.Error(), "no matching version") {
		t.Errorf("error should mention 'no matching version', got: %v", err)
	}
}

func TestPluginLoader_ResolveInvalidConstraint(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: makeVersionRows("p", standardVersions),
	})
	l := NewPluginLoader(db, nil)

	_, _, err := l.ResolvePlugin(context.Background(), "p", ">=notasemver")
	if err == nil {
		t.Fatal("expected error for invalid constraint")
	}
}

func TestPluginLoader_ResolvePluginNotFound(t *testing.T) {
	// DB has no rows for this plugin.
	db := newPluginLoaderMockDB(plMockConfig{}) // empty rows
	l := NewPluginLoader(db, nil)

	_, _, err := l.ResolvePlugin(context.Background(), "nonexistent", "")
	if err == nil {
		t.Fatal("expected error for nonexistent plugin")
	}
	if !strings.Contains(err.Error(), "no matching version") {
		t.Errorf("error should mention 'no matching version', got: %v", err)
	}
}

func TestPluginLoader_ResolveDBQueryError(t *testing.T) {
	queryErr := errors.New("db connection refused")
	db := newPluginLoaderMockDB(plMockConfig{queryErr: queryErr})
	l := NewPluginLoader(db, nil)

	_, _, err := l.ResolvePlugin(context.Background(), "p", "")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "db connection refused") {
		t.Errorf("error should wrap underlying DB error, got: %v", err)
	}
}

func TestPluginLoader_ResolveDBScanError(t *testing.T) {
	// Return rows with wrong number of columns (1 instead of 6) to trigger scan error.
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{"wrong_column_count"}},
	})
	l := NewPluginLoader(db, nil)

	_, _, err := l.ResolvePlugin(context.Background(), "p", "")
	if err == nil {
		t.Fatal("expected scan error")
	}
}

// ============================================================================
// Section 2: DeployPlugin
// ============================================================================

func TestPluginLoader_DeploySuccess(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)

	err := l.DeployPlugin(context.Background(), "p", "1.0.0", []byte{0x00, 0x61, 0x73, 0x6d}, map[string]any{"key": "val"})
	if err != nil {
		t.Fatalf("DeployPlugin: %v", err)
	}
}

func TestPluginLoader_DeployMarshalError(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)

	// Go channels cannot be JSON-marshaled.
	err := l.DeployPlugin(context.Background(), "p", "1.0.0", nil, map[string]any{"ch": make(chan int)})
	if err == nil {
		t.Fatal("expected marshal error for non-JSON-serializable config")
	}
	if !strings.Contains(err.Error(), "marshal config") {
		t.Errorf("error should mention 'marshal config', got: %v", err)
	}
}

func TestPluginLoader_DeployExecError(t *testing.T) {
	execErr := errors.New("disk full")
	db := newPluginLoaderMockDB(plMockConfig{execErr: execErr})
	l := NewPluginLoader(db, nil)

	err := l.DeployPlugin(context.Background(), "p", "1.0.0", nil, nil)
	if err == nil {
		t.Fatal("expected exec error")
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Errorf("error should wrap exec error, got: %v", err)
	}
}

// cleat#2135: plugin versions are immutable. INSERT ... ON CONFLICT DO
// NOTHING reports 0 rows affected when (name, version) already exists, which
// is what execRowsAffected: 0 models here -- the mock's Exec always returns
// this one configured value regardless of statement text, the same
// simplification every other test in this file already relies on. The
// subsequent SELECT (a Query call) then returns the stored bytes to compare.
//
// Known-positive for the pair below: on develop before this change,
// DeployPlugin issued an unconditional upsert and neither of these two
// bodies of code -- the no-op path and the refusal -- existed at all, so
// BOTH would have overwritten silently. Only the SECOND test (different
// bytes) is the known-positive proper: it is the case the issue is about,
// and it is refused ONLY because of this change.
func TestPluginLoader_DeployIdenticalBytesIsANoOp(t *testing.T) {
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	db := newPluginLoaderMockDB(plMockConfig{
		execRowsAffected: 0, // (name, version) already exists
		queryRows:        [][]driver.Value{{append([]byte(nil), wasmBytes...)}},
	})
	l := NewPluginLoader(db, nil)

	err := l.DeployPlugin(context.Background(), "p", "1.0.0", wasmBytes, nil)
	if err != nil {
		t.Fatalf("identical-bytes redeploy should be a no-op, got error: %v", err)
	}
}

// TestPluginLoader_DeployDifferentBytesIsRefused is the known-positive: the
// exact scenario cleat#2135 exists to fix. Before this change, this call
// would have overwritten the stored bytes and returned nil.
func TestPluginLoader_DeployDifferentBytesIsRefused(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{
		execRowsAffected: 0, // (name, version) already exists
		queryRows:        [][]driver.Value{{[]byte("old-bytes-on-record")}},
	})
	l := NewPluginLoader(db, nil)

	err := l.DeployPlugin(context.Background(), "p", "1.0.0", []byte("new-different-bytes"), nil)
	if err == nil {
		t.Fatal("expected a refusal for different bytes at an existing version")
	}
	if !strings.Contains(err.Error(), "refused") || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("error should say the deploy was refused because versions are immutable, got: %v", err)
	}
	oldSum := sha256.Sum256([]byte("old-bytes-on-record"))
	newSum := sha256.Sum256([]byte("new-different-bytes"))
	oldHex, newHex := hex.EncodeToString(oldSum[:]), hex.EncodeToString(newSum[:])
	if !strings.Contains(err.Error(), oldHex) {
		t.Errorf("error should name the installed checksum %s, got: %v", oldHex, err)
	}
	if !strings.Contains(err.Error(), newHex) {
		t.Errorf("error should name the offered checksum %s, got: %v", newHex, err)
	}
}

func TestPluginLoader_DeployReadExistingQueryError(t *testing.T) {
	queryErr := errors.New("connection reset")
	db := newPluginLoaderMockDB(plMockConfig{
		execRowsAffected: 0,
		queryErr:         queryErr,
	})
	l := NewPluginLoader(db, nil)

	err := l.DeployPlugin(context.Background(), "p", "1.0.0", []byte("bytes"), nil)
	if err == nil {
		t.Fatal("expected an error reading the existing row")
	}
	if !strings.Contains(err.Error(), "connection reset") {
		t.Errorf("error should wrap the query error, got: %v", err)
	}
}

// ============================================================================
// Section 3: DeployPluginWithCapabilities
// ============================================================================

func TestPluginLoader_DeployWithCapabilitiesPass(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)
	l.SetLimits(plugin.CapabilityLimits{
		Database: plugin.DatabaseAccessReadWrite,
	})

	declared := plugin.Capabilities{Database: true}
	err := l.DeployPluginWithCapabilities(context.Background(), "p", "1.0.0", nil, nil, declared)
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
}

func TestPluginLoader_DeployWithCapabilitiesDenied(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)
	// Set strict limits: no database access, no workflow start.
	l.SetLimits(plugin.CapabilityLimits{
		Database:      plugin.DatabaseAccessNone,
		StartWorkflow: false,
	})

	declared := plugin.Capabilities{Database: true, StartWorkflow: true}
	err := l.DeployPluginWithCapabilities(context.Background(), "p", "1.0.0", nil, nil, declared)
	if err == nil {
		t.Fatal("expected capability violation error")
	}
	if !strings.Contains(err.Error(), "capability violations") {
		t.Errorf("error should mention 'capability violations', got: %v", err)
	}
}

func TestPluginLoader_DeployWithCapabilitiesLimitsNotSet(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)
	// Limits are zero-value → IsSet() returns false → validation skipped.

	declared := plugin.Capabilities{Database: true, StartWorkflow: true}
	err := l.DeployPluginWithCapabilities(context.Background(), "p", "1.0.0", nil, nil, declared)
	if err != nil {
		t.Fatalf("expected success (limits not set), got: %v", err)
	}
}

func TestPluginLoader_DeployWithCapabilitiesCallPluginWildcard(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)
	l.SetLimits(plugin.CapabilityLimits{
		CallPlugin: []string{"*"},
	})

	declared := plugin.Capabilities{CallPlugin: []string{"other-plugin"}}
	err := l.DeployPluginWithCapabilities(context.Background(), "p", "1.0.0", nil, nil, declared)
	if err != nil {
		t.Fatalf("expected success with wildcard, got: %v", err)
	}
}

// ============================================================================
// Section 4: DeprecatePlugin
// ============================================================================

func TestPluginLoader_DeprecateSuccess(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 1})
	l := NewPluginLoader(db, nil)

	err := l.DeprecatePlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("DeprecatePlugin: %v", err)
	}
}

func TestPluginLoader_DeprecateNotFound(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{execRowsAffected: 0})
	l := NewPluginLoader(db, nil)

	err := l.DeprecatePlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected error for nonexistent plugin")
	}
	if !strings.Contains(err.Error(), "plugin not found") {
		t.Errorf("error should mention 'plugin not found', got: %v", err)
	}
}

func TestPluginLoader_DeprecateExecError(t *testing.T) {
	execErr := errors.New("constraint violation")
	db := newPluginLoaderMockDB(plMockConfig{execErr: execErr})
	l := NewPluginLoader(db, nil)

	err := l.DeprecatePlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected exec error")
	}
	if !strings.Contains(err.Error(), "constraint violation") {
		t.Errorf("error should wrap exec error, got: %v", err)
	}
}

func TestPluginLoader_DeprecateRemovesFromCache(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	// Single mock DB that supports both query (LoadPlugin) and exec (DeprecatePlugin).
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows:        [][]driver.Value{{wasmBytes}},
		execRowsAffected: 1,
	})
	l := NewPluginLoader(db, rt)

	// Load into cache.
	_, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin: %v", err)
	}

	// Deprecate — should succeed and remove from cache.
	if err := l.DeprecatePlugin(context.Background(), "p", "1.0.0"); err != nil {
		t.Fatalf("DeprecatePlugin: %v", err)
	}

	// Verify the cache was cleared: new mock with no rows. If cache was cleared,
	// LoadPlugin will query DB and get nothing.
	db2 := newPluginLoaderMockDB(plMockConfig{}) // no query rows
	l2 := NewPluginLoader(db2, rt)

	_, err = l2.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Error("LoadPlugin should fail after deprecation (cache cleared + plugin deprecated)")
	}
}

// ============================================================================
// Section 5: ListPluginVersions
// ============================================================================

func TestPluginLoader_ListMultipleVersions(t *testing.T) {
	// Return versions in non-sorted order; output should be sorted by semver descending.
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: makeVersionRows("p", []string{"1.0.0", "2.0.0", "1.5.0", "0.9.0"}),
	})
	l := NewPluginLoader(db, nil)

	versions, err := l.ListPluginVersions(context.Background(), "p")
	if err != nil {
		t.Fatalf("ListPluginVersions: %v", err)
	}
	if len(versions) != 4 {
		t.Fatalf("expected 4 versions, got %d", len(versions))
	}
	// Should be sorted descending: 2.0.0, 1.5.0, 1.0.0, 0.9.0
	expected := []string{"2.0.0", "1.5.0", "1.0.0", "0.9.0"}
	for i, want := range expected {
		if versions[i].Version != want {
			t.Errorf("versions[%d] = %q, want %q", i, versions[i].Version, want)
		}
	}
}

func TestPluginLoader_ListEmptyResult(t *testing.T) {
	db := newPluginLoaderMockDB(plMockConfig{}) // no rows
	l := NewPluginLoader(db, nil)

	versions, err := l.ListPluginVersions(context.Background(), "nonexistent")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(versions) != 0 {
		t.Errorf("expected empty slice, got %d versions", len(versions))
	}
}

func TestPluginLoader_ListQueryError(t *testing.T) {
	queryErr := errors.New("connection lost")
	db := newPluginLoaderMockDB(plMockConfig{queryErr: queryErr})
	l := NewPluginLoader(db, nil)

	_, err := l.ListPluginVersions(context.Background(), "p")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "connection lost") {
		t.Errorf("error should wrap query error, got: %v", err)
	}
}

// ============================================================================
// Section 6: LoadPlugin
// ============================================================================

func TestPluginLoader_LoadSuccess(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{wasmBytes}},
	})
	l := NewPluginLoader(db, rt)

	mod, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin: %v", err)
	}
	if mod == nil {
		t.Fatal("CompiledModule should not be nil")
	}
	mod.Close(context.Background())
}

func TestPluginLoader_LoadCacheHit(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{wasmBytes}},
	})
	l := NewPluginLoader(db, rt)

	// First load — from DB.
	mod1, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("first LoadPlugin: %v", err)
	}
	mod1.Close(context.Background())

	// Second load — should hit cache. Even though the mock DB still has rows,
	// the cached module should be returned.
	mod2, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("second LoadPlugin (cache hit): %v", err)
	}
	mod2.Close(context.Background())
}

func TestPluginLoader_LoadPluginNotFound(t *testing.T) {
	rt := sharedRuntime(t)
	db := newPluginLoaderMockDB(plMockConfig{}) // no rows
	l := NewPluginLoader(db, rt)

	_, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected error for nonexistent plugin")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestPluginLoader_LoadNilWasmBytes(t *testing.T) {
	rt := sharedRuntime(t)
	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{nil}}, // WASMBytes is nil
	})
	l := NewPluginLoader(db, rt)

	_, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected error for host-native plugin")
	}
	if !strings.Contains(err.Error(), "host-native") {
		t.Errorf("error should mention 'host-native', got: %v", err)
	}
}

func TestPluginLoader_LoadDeprecated(t *testing.T) {
	rt := sharedRuntime(t)
	// Simulate deprecated: query returns no rows (deprecated filter in WHERE).
	db := newPluginLoaderMockDB(plMockConfig{}) // empty
	l := NewPluginLoader(db, rt)

	_, err := l.LoadPlugin(context.Background(), "p", "2.0.0")
	if err == nil {
		t.Fatal("expected error for deprecated plugin")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestPluginLoader_LoadDBQueryError(t *testing.T) {
	rt := sharedRuntime(t)
	queryErr := errors.New("timeout")
	db := newPluginLoaderMockDB(plMockConfig{queryErr: queryErr})
	l := NewPluginLoader(db, rt)

	_, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "timeout") {
		t.Errorf("error should wrap query error, got: %v", err)
	}
}

func TestPluginLoader_LoadCompileError(t *testing.T) {
	rt := sharedRuntime(t)
	invalidWasm := []byte{0x00, 0x00, 0x00, 0x00} // not valid WASM

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{invalidWasm}},
	})
	l := NewPluginLoader(db, rt)

	_, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Fatal("expected compile error for invalid WASM")
	}
	if !strings.Contains(err.Error(), "compile") {
		t.Errorf("error should mention 'compile', got: %v", err)
	}
}

// ============================================================================
// Section 7: LRU cache behavior
// ============================================================================

func TestPluginLoader_CacheEviction(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	// Use a query counter to distinguish cache hits from DB queries.
	var queryCount int32

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows:  [][]driver.Value{{wasmBytes}},
		queryCount: &queryCount,
	})
	l := NewPluginLoader(db, rt, 2)

	// Load 3 unique plugins: p1, p2, p3. Cache size is 2, so p1 gets evicted.
	// Each LoadPlugin triggers 1 DB query initially.
	names := []string{"p1", "p2", "p3"}
	for _, name := range names {
		mod, err := l.LoadPlugin(context.Background(), name, "1.0.0")
		if err != nil {
			t.Fatalf("LoadPlugin %s: %v", name, err)
		}
		mod.Close(context.Background())
	}

	queriesAfterFirstLoads := atomic.LoadInt32(&queryCount)
	if queriesAfterFirstLoads != 3 {
		t.Fatalf("expected 3 DB queries for initial loads, got %d", queriesAfterFirstLoads)
	}

	// p1 was evicted. Loading p1 again triggers a DB query (and evicts p2).
	mod, err := l.LoadPlugin(context.Background(), "p1", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin p1 after eviction: %v", err)
	}
	mod.Close(context.Background())

	if atomic.LoadInt32(&queryCount) != 4 {
		t.Errorf("expected 4th DB query for evicted p1, got %d", queryCount)
	}

	// p3 should still be cached, so loading it should NOT trigger a DB query.
	mod3, err := l.LoadPlugin(context.Background(), "p3", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin p3 (cached): %v", err)
	}
	mod3.Close(context.Background())

	if atomic.LoadInt32(&queryCount) != 4 {
		t.Errorf("expected no DB query for cached p3, but query count is %d", queryCount)
	}
}

func TestPluginLoader_CacheRemove(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows:        [][]driver.Value{{wasmBytes}},
		execRowsAffected: 1,
	})
	l := NewPluginLoader(db, rt)

	// Load plugin into cache.
	mod, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin: %v", err)
	}
	mod.Close(context.Background())

	// Deprecate — this calls cacheRemove.
	if err := l.DeprecatePlugin(context.Background(), "p", "1.0.0"); err != nil {
		t.Fatalf("DeprecatePlugin: %v", err)
	}

	// Verify: create new mock with no rows. If cache was cleared, LoadPlugin
	// will query DB and get nothing.
	db2 := newPluginLoaderMockDB(plMockConfig{}) // empty
	l2 := NewPluginLoader(db2, rt)

	_, err = l2.LoadPlugin(context.Background(), "p", "1.0.0")
	if err == nil {
		t.Error("LoadPlugin should fail after cache remove + deprecation")
	}
}

func TestPluginLoader_CacheConcurrentAccess(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	db := newPluginLoaderMockDB(plMockConfig{
		queryRows: [][]driver.Value{{wasmBytes}},
	})
	l := NewPluginLoader(db, rt)

	const goroutines = 10
	errCh := make(chan error, goroutines)

	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			mod, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
			if err != nil {
				errCh <- err
				return
			}
			mod.Close(context.Background())
		}()
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Errorf("concurrent LoadPlugin failed: %v", err)
	}
}

// ============================================================================
// Section 8: Round-trip
// ============================================================================

func TestPluginLoader_RoundTrip(t *testing.T) {
	rt := sharedRuntime(t)
	wasmBytes := minimalWasm()

	// Mock DB that supports both Exec (for Deploy) and Query (for Load).
	db := newPluginLoaderMockDB(plMockConfig{
		execRowsAffected: 1,
		queryRows:        [][]driver.Value{{wasmBytes}},
	})
	l := NewPluginLoader(db, rt)

	// Deploy the plugin.
	err := l.DeployPlugin(context.Background(), "p", "1.0.0", wasmBytes, map[string]any{"type": "test"})
	if err != nil {
		t.Fatalf("DeployPlugin: %v", err)
	}

	// Load it back.
	mod, err := l.LoadPlugin(context.Background(), "p", "1.0.0")
	if err != nil {
		t.Fatalf("LoadPlugin: %v", err)
	}
	if mod == nil {
		t.Fatal("expected non-nil CompiledModule")
	}
	mod.Close(context.Background())
}

// ============================================================================
// cleat#4005: the loader's statements are written per dialect
// ============================================================================

// pluginLoaderStatementArgs is how many arguments each statement binds. It is
// the number of placeholders each dialect must emit, in order of appearance.
// A field of pluginLoaderSQL missing here fails the test below, so a new
// statement cannot be added without saying what it binds.
var pluginLoaderStatementArgs = map[string]int{
	"resolve":      2, // name, deprecated
	"load":         3, // name, version, deprecated
	"insert":       4, // name, version, wasm_bytes, config
	"readExisting": 2, // name, version
	"deprecate":    3, // deprecated, name, version
	"exists":       2, // name, version
	"list":         1, // name
}

var (
	plPgPlaceholder    = regexp.MustCompile(`\$(\d+)`)
	plMSSQLPlaceholder = regexp.MustCompile(`@p(\d+)`)
)

func TestPluginLoaderStatementsArePerDialect(t *testing.T) {
	for _, d := range []Dialect{DialectPostgres, DialectMySQL, DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			q := pluginLoaderStatements(d)
			v := reflect.ValueOf(q)
			for i := 0; i < v.NumField(); i++ {
				field := v.Type().Field(i).Name
				stmt := v.Field(i).String()
				want, ok := pluginLoaderStatementArgs[field]
				if !ok {
					t.Fatalf("pluginLoaderSQL.%s has no entry in pluginLoaderStatementArgs: say how many arguments it binds", field)
				}
				if stmt == "" {
					t.Fatalf("%s: statement %s is empty", d, field)
				}
				for _, banned := range []string{"NOT deprecated", "= true", "= false"} {
					if strings.Contains(stmt, banned) {
						t.Errorf("%s.%s contains %q, which is not valid on a SQL Server bit column; bind the boolean instead:\n%s",
							d, field, banned, stmt)
					}
				}
				hasOnConflict := strings.Contains(stmt, "ON CONFLICT")
				if wantOnConflict := d == DialectPostgres && field == "insert"; hasOnConflict != wantOnConflict {
					t.Errorf("%s.%s ON CONFLICT present = %v, want %v:\n%s", d, field, hasOnConflict, wantOnConflict, stmt)
				}

				switch d {
				case DialectMySQL:
					if strings.ContainsAny(stmt, "$@") {
						t.Errorf("mysql.%s carries a non-MySQL placeholder:\n%s", field, stmt)
					}
					if got := strings.Count(stmt, "?"); got != want {
						t.Errorf("mysql.%s has %d `?`, but binds %d arguments:\n%s", field, got, want, stmt)
					}
				case DialectPostgres:
					assertPlaceholderOrder(t, d, field, stmt, plPgPlaceholder, want, "?@")
				case DialectMSSQL:
					assertPlaceholderOrder(t, d, field, stmt, plMSSQLPlaceholder, want, "?$")
				}
			}
		})
	}
}

// assertPlaceholderOrder checks the numbered placeholders appear as 1..want in
// the order they are written, once each, and that no other style is present.
func assertPlaceholderOrder(t *testing.T, d Dialect, field, stmt string, re *regexp.Regexp, want int, foreign string) {
	t.Helper()
	if strings.ContainsAny(stmt, foreign) {
		t.Errorf("%s.%s carries a foreign placeholder style:\n%s", d, field, stmt)
	}
	var got []int
	for _, m := range re.FindAllStringSubmatch(stmt, -1) {
		n, _ := strconv.Atoi(m[1])
		got = append(got, n)
	}
	if len(got) != want {
		t.Errorf("%s.%s has %d placeholders %v, want %d:\n%s", d, field, len(got), got, want, stmt)
		return
	}
	for i, n := range got {
		if n != i+1 {
			t.Errorf("%s.%s placeholders appear as %v, want 1..%d in order of appearance:\n%s", d, field, got, want, stmt)
			return
		}
	}
}

// TestPluginLoaderIssuesOnlyTableStatements reads plugin_loader.go and checks
// that every statement a method sends is a field of the loader's per-dialect
// table. A hand-written literal beside the table would be PostgreSQL-shaped
// on the other two dialects and no mock-driver test would notice.
func TestPluginLoaderIssuesOnlyTableStatements(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "plugin_loader.go", nil, 0)
	if err != nil {
		t.Fatalf("parse plugin_loader.go: %v", err)
	}
	methods := map[string]bool{"QueryContext": true, "QueryRowContext": true, "ExecContext": true}
	used := map[string]bool{}
	calls := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !methods[sel.Sel.Name] {
			return true
		}
		// Only the loader's own handle: `l.db.<Method>`.
		recv, ok := sel.X.(*ast.SelectorExpr)
		if !ok || recv.Sel.Name != "db" {
			return true
		}
		calls++
		line := fset.Position(call.Pos()).Line
		if len(call.Args) < 2 {
			t.Errorf("plugin_loader.go:%d: %s has no statement argument", line, sel.Sel.Name)
			return true
		}
		stmt, ok := call.Args[1].(*ast.SelectorExpr)
		if !ok {
			t.Errorf("plugin_loader.go:%d: the statement passed to %s is not l.q.<field>", line, sel.Sel.Name)
			return true
		}
		q, ok := stmt.X.(*ast.SelectorExpr)
		if !ok || q.Sel.Name != "q" {
			t.Errorf("plugin_loader.go:%d: the statement passed to %s is not l.q.<field>", line, sel.Sel.Name)
			return true
		}
		used[stmt.Sel.Name] = true
		return true
	})
	if calls == 0 {
		t.Fatal("found no l.db.{Query,QueryRow,Exec}Context call in plugin_loader.go: this check matched nothing")
	}
	typ := reflect.TypeOf(pluginLoaderSQL{})
	for i := 0; i < typ.NumField(); i++ {
		if name := typ.Field(i).Name; !used[name] {
			t.Errorf("pluginLoaderSQL.%s is never sent by any method: a statement nothing runs", name)
		}
	}
}

func TestPluginDeployInsertOutcome(t *testing.T) {
	never := func() (int64, error) {
		t.Helper()
		t.Error("rows affected was consulted on a dialect that must not consult it")
		return 1, nil
	}
	rows := func(n int64) func() (int64, error) { return func() (int64, error) { return n, nil } }
	other := errors.New("some other failure")
	myDup := &mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}
	for _, tc := range []struct {
		name         string
		d            Dialect
		execErr      error
		rowsAffected func() (int64, error)
		wantInserted bool
		wantErr      bool
	}{
		{"pg inserted", DialectPostgres, nil, rows(1), true, false},
		{"pg existed", DialectPostgres, nil, rows(0), false, false},
		{"pg exec error", DialectPostgres, other, rows(1), false, true},
		{"mysql inserted, rows not consulted", DialectMySQL, nil, never, true, false},
		{"mysql duplicate", DialectMySQL, myDup, never, false, false},
		{"mysql duplicate, wrapped", DialectMySQL, fmt.Errorf("wrapped: %w", myDup), never, false, false},
		{"mysql syntax error", DialectMySQL, &mysql.MySQLError{Number: 1064, Message: "syntax"}, never, false, true},
		{"mysql other error", DialectMySQL, other, never, false, true},
		{"mssql inserted, rows not consulted", DialectMSSQL, nil, never, true, false},
		{"mssql 2627", DialectMSSQL, mssql.Error{Number: 2627, Message: "Violation of PRIMARY KEY constraint"}, never, false, false},
		{"mssql 2601", DialectMSSQL, mssql.Error{Number: 2601, Message: "Cannot insert duplicate key row"}, never, false, false},
		{"mssql 2627, wrapped", DialectMSSQL, fmt.Errorf("wrapped: %w", mssql.Error{Number: 2627}), never, false, false},
		{"mssql other error", DialectMSSQL, mssql.Error{Number: 102, Message: "Incorrect syntax"}, never, false, true},
		{"mssql plain error", DialectMSSQL, other, never, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inserted, err := deployInsertOutcome(tc.d, tc.execErr, tc.rowsAffected)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error: %v", err, tc.wantErr)
			}
			if inserted != tc.wantInserted {
				t.Errorf("inserted = %v, want %v", inserted, tc.wantInserted)
			}
		})
	}
}

func TestPluginLoaderConfigArgPerDialect(t *testing.T) {
	cfg := map[string]any{"k": "v"}
	for _, tc := range []struct {
		d      Dialect
		config map[string]any
		want   any
	}{
		{DialectPostgres, nil, []byte("null")},
		{DialectPostgres, cfg, []byte(`{"k":"v"}`)},
		{DialectMySQL, nil, []byte("null")},
		{DialectMySQL, cfg, []byte(`{"k":"v"}`)},
		{DialectMSSQL, nil, "{}"},
		{DialectMSSQL, cfg, `{"k":"v"}`},
	} {
		l, err := NewPluginLoaderForDialect(nil, nil, tc.d)
		if err != nil {
			t.Fatal(err)
		}
		got, err := l.configArg(tc.config)
		if err != nil {
			t.Fatalf("%s: %v", tc.d, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s config %v: got %T %q, want %T %q", tc.d, tc.config, got, got, tc.want, tc.want)
		}
	}
}

func TestNewPluginLoaderForDialectRefusesAnUnknownDialect(t *testing.T) {
	for _, d := range []Dialect{"sqlite", ""} {
		l, err := NewPluginLoaderForDialect(nil, nil, d)
		if err == nil || l != nil {
			t.Errorf("dialect %q: got loader %v, err %v; want an error and no loader", d, l, err)
		}
	}
	for _, d := range []Dialect{DialectPostgres, DialectMySQL, DialectMSSQL} {
		if _, err := NewPluginLoaderForDialect(nil, nil, d); err != nil {
			t.Errorf("dialect %q refused: %v", d, err)
		}
	}
}

// ============================================================================
// cleat#4005: the loader against a real database of each dialect
// ============================================================================

// pluginLoaderDialects is the real-database table. Each arm gets its database
// from testutil.TestDB, which skips when that dialect's DSN is unset and FAILS
// when it is set and unreachable.
var pluginLoaderDialects = []struct {
	name string
	td   testutil.Dialect
	d    Dialect
}{
	{"postgres", testutil.DialectPostgres, DialectPostgres},
	{"mysql", testutil.DialectMySQL, DialectMySQL},
	{"mssql", testutil.DialectMSSQL, DialectMSSQL},
}

// pluginLoaderRealDB opens the dialect's database and returns a loader built
// through the factory, plus a name unique to this run (plugin_defs is shared
// between tests, so no fixed name and no blanket DELETE).
func pluginLoaderRealDB(t *testing.T, td testutil.Dialect, d Dialect) (*PluginLoader, *sql.DB, string) {
	t.Helper()
	db := testutil.TestDB(t, td)
	name := fmt.Sprintf("pl4005-%s-%d", d, time.Now().UnixNano())
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(),
			"DELETE FROM plugin_defs WHERE name = "+d.placeholder(1), name)
		if err != nil {
			t.Errorf("cleanup of %s: %v", name, err)
		}
	})
	l, err := NewPluginLoaderForDialect(db, sharedRuntime(t), d)
	if err != nil {
		t.Fatalf("NewPluginLoaderForDialect(%s): %v", d, err)
	}
	return l, db, name
}

func pluginRowCount(t *testing.T, db *sql.DB, d Dialect, name, version string) int {
	t.Helper()
	var n int
	err := db.QueryRow("SELECT COUNT(*) FROM plugin_defs WHERE name = "+d.placeholder(1)+
		" AND version = "+d.placeholder(2), name, version).Scan(&n)
	if err != nil {
		t.Fatalf("count rows: %v", err)
	}
	return n
}

func TestPluginLoaderDeploysResolvesAndDeprecatesOnEveryDialect(t *testing.T) {
	for _, tc := range pluginLoaderDialects {
		t.Run(tc.name, func(t *testing.T) {
			l, db, name := pluginLoaderRealDB(t, tc.td, tc.d)
			ctx := context.Background()
			wasm := minimalWasm()

			// 1. two versions, one with a config.
			if err := l.DeployPlugin(ctx, name, "1.0.0", wasm, nil); err != nil {
				t.Fatalf("deploy 1.0.0: %v", err)
			}
			if err := l.DeployPlugin(ctx, name, "1.1.0", wasm, map[string]any{"k": "v"}); err != nil {
				t.Fatalf("deploy 1.1.0: %v", err)
			}

			// 2. resolve returns the highest in range, with its config decoded
			// (MySQL reformats JSON, so the text is not compared) and a real created_at.
			ver, def, err := l.ResolvePlugin(ctx, name, "^1.0.0")
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			if ver != "1.1.0" {
				t.Errorf("resolved %q, want 1.1.0", ver)
			}
			var cfg map[string]any
			if err := json.Unmarshal(def.Config, &cfg); err != nil || cfg["k"] != "v" {
				t.Errorf("config %q decoded to %v (err %v), want {k: v}", def.Config, cfg, err)
			}
			if def.CreatedAt.IsZero() {
				t.Error("created_at is the zero time")
			}
			if !bytes.Equal(def.WASMBytes, wasm) {
				t.Errorf("resolved wasm %x, want %x", def.WASMBytes, wasm)
			}

			// 3. load compiles the stored bytes.
			if _, err := l.LoadPlugin(ctx, name, "1.0.0"); err != nil {
				t.Errorf("load 1.0.0: %v", err)
			}

			// 4. list is newest first.
			list, err := l.ListPluginVersions(ctx, name)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(list) != 2 || list[0].Version != "1.1.0" || list[1].Version != "1.0.0" {
				t.Errorf("list = %+v, want [1.1.0, 1.0.0]", list)
			}

			// 5. identical bytes again: a no-op, one row.
			if err := l.DeployPlugin(ctx, name, "1.0.0", wasm, nil); err != nil {
				t.Errorf("redeploy identical bytes: %v", err)
			}
			if n := pluginRowCount(t, db, tc.d, name, "1.0.0"); n != 1 {
				t.Errorf("%d rows for 1.0.0 after an identical redeploy, want 1", n)
			}

			// 6. deprecate 1.1.0: resolve falls back, load refuses, a missing version is not found.
			if err := l.DeprecatePlugin(ctx, name, "1.1.0"); err != nil {
				t.Fatalf("deprecate 1.1.0: %v", err)
			}
			if ver, _, err := l.ResolvePlugin(ctx, name, "^1.0.0"); err != nil || ver != "1.0.0" {
				t.Errorf("resolve after deprecate = %q, %v; want 1.0.0", ver, err)
			}
			if _, err := l.LoadPlugin(ctx, name, "1.1.0"); err == nil || !strings.Contains(err.Error(), "not found or deprecated") {
				t.Errorf("load deprecated: err = %v, want 'not found or deprecated'", err)
			}
			if err := l.DeprecatePlugin(ctx, name, "9.9.9"); err == nil || !strings.Contains(err.Error(), "plugin not found") {
				t.Errorf("deprecate missing: err = %v, want 'plugin not found'", err)
			}

			// 6b. deprecating an already-deprecated version succeeds on every
			// dialect. MySQL reports rows CHANGED, so the UPDATE affects 0 rows
			// here and the loader must not read that as "no such version".
			if err := l.DeprecatePlugin(ctx, name, "1.1.0"); err != nil {
				t.Errorf("deprecate an already-deprecated version: %v", err)
			}

			// 7. redeploying the deprecated version with identical bytes is a
			// no-op and does not un-deprecate it.
			if err := l.DeployPlugin(ctx, name, "1.1.0", wasm, nil); err != nil {
				t.Errorf("redeploy deprecated version: %v", err)
			}
			list, err = l.ListPluginVersions(ctx, name)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(list) != 2 || !list[0].Deprecated || list[1].Deprecated {
				t.Errorf("deprecated flags after redeploy = %+v, want [true, false]", list)
			}

			// 8. nil bytes are a host-native plugin: stored as NULL, loaded as such.
			if err := l.DeployPlugin(ctx, name, "2.0.0", nil, nil); err != nil {
				t.Fatalf("deploy 2.0.0 with nil bytes: %v", err)
			}
			if _, err := l.LoadPlugin(ctx, name, "2.0.0"); err == nil || !strings.Contains(err.Error(), "host-native") {
				t.Errorf("load nil-bytes plugin: err = %v, want 'host-native'", err)
			}
		})
	}
}

func TestPluginLoaderRefusesDifferentBytesOnEveryDialect(t *testing.T) {
	for _, tc := range pluginLoaderDialects {
		t.Run(tc.name, func(t *testing.T) {
			l, db, name := pluginLoaderRealDB(t, tc.td, tc.d)
			ctx := context.Background()
			a := minimalWasm()
			b := append(minimalWasm(), 0x00)

			if err := l.DeployPlugin(ctx, name, "1.0.0", a, nil); err != nil {
				t.Fatalf("deploy A: %v", err)
			}
			err := l.DeployPlugin(ctx, name, "1.0.0", b, nil)
			if err == nil {
				t.Fatal("deploying different bytes at an existing version succeeded: the loader updated or ignored it")
			}
			sumA, sumB := sha256.Sum256(a), sha256.Sum256(b)
			for _, want := range []string{"refused", hex.EncodeToString(sumA[:]), hex.EncodeToString(sumB[:])} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal does not contain %q: %v", want, err)
				}
			}

			// Refused, not silently updated: the stored bytes are still A.
			var stored []byte
			if err := db.QueryRow("SELECT wasm_bytes FROM plugin_defs WHERE name = "+tc.d.placeholder(1)+
				" AND version = "+tc.d.placeholder(2), name, "1.0.0").Scan(&stored); err != nil {
				t.Fatalf("read back: %v", err)
			}
			if !bytes.Equal(stored, a) {
				t.Errorf("stored bytes are %x after a refused deploy, want %x (A)", stored, a)
			}
			if n := pluginRowCount(t, db, tc.d, name, "1.0.0"); n != 1 {
				t.Errorf("%d rows for 1.0.0, want 1", n)
			}
		})
	}
}

func TestPluginLoaderConcurrentDeploysOfOneVersionOnEveryDialect(t *testing.T) {
	for _, tc := range pluginLoaderDialects {
		t.Run(tc.name, func(t *testing.T) {
			l, db, name := pluginLoaderRealDB(t, tc.td, tc.d)
			ctx := context.Background()
			a := minimalWasm()
			b := append(minimalWasm(), 0x00)

			const racers = 8
			errs := make([]error, racers)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < racers; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					payload := a
					if i%2 == 1 {
						payload = b
					}
					<-start
					errs[i] = l.DeployPlugin(ctx, name, "1.0.0", payload, nil)
				}(i)
			}
			close(start)
			wg.Wait()

			var stored []byte
			if err := db.QueryRow("SELECT wasm_bytes FROM plugin_defs WHERE name = "+tc.d.placeholder(1)+
				" AND version = "+tc.d.placeholder(2), name, "1.0.0").Scan(&stored); err != nil {
				t.Fatalf("read back: %v", err)
			}
			if !bytes.Equal(stored, a) && !bytes.Equal(stored, b) {
				t.Fatalf("stored bytes %x are neither racer's", stored)
			}
			// Whichever racer won, a caller offering the stored bytes succeeded
			// and a caller offering the other bytes was refused. Only those two
			// outcomes are accepted: a lock or deadlock error from the driver is
			// neither, and is reported as the finding it would be.
			for i, err := range errs {
				offered := a
				if i%2 == 1 {
					offered = b
				}
				if bytes.Equal(offered, stored) {
					if err != nil {
						t.Errorf("racer %d offered the stored bytes and got %v", i, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "refused") {
					t.Errorf("racer %d offered the other bytes and got %v, want the refusal", i, err)
				}
			}
			if n := pluginRowCount(t, db, tc.d, name, "1.0.0"); n != 1 {
				t.Errorf("%d rows for 1.0.0, want 1", n)
			}
		})
	}
}
