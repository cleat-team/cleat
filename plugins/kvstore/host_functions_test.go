package kvstore

// Unit tests for the workflow-callable reads in host_functions.go.
//
// R4: these tests run against a fake driver that accepts the statements
// verbatim and applies the key/predicate arithmetic in Go. They prove the
// functions' own arithmetic -- the cap, the page budget, the cursor, the
// key-length bound -- and NOT SQL semantics. What proves ESCAPE '!', the
// keyset predicate and the identifier quoting on real SQL is
// a_list_prefix_is_a_prefix_on_every_dialect_test.go, and the tenant guard's
// real statement-level behaviour is a_host_function_reads_only_its_callers_tenant_test.go.
//
// The fake lives here rather than in kvstore_test.go because the existing fake
// dispatches on SQL text whose `AND key =` arm returns four columns while get
// selects two, and neither it nor anything else can express a rows type whose
// Next or Scan fails mid-stream.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// Fake driver for the two host statements
// ---------------------------------------------------------------------------

type hostConnector struct {
	store *fakeKVStore // the package's own store type, reused

	mu      sync.Mutex
	queries int   // statements dispatched, whether or not they failed
	failAll error // when set, every statement fails with this error

	nextErrAfter int // >0: the list rows type errors from Next after this many rows
	scanErrAt    int // >0: the Nth (1-based) list row fails to convert on Scan
}

func (c *hostConnector) Connect(context.Context) (driver.Conn, error) {
	return &hostConn{c: c}, nil
}

func (c *hostConnector) Driver() driver.Driver { return hostDriver{} }

func (c *hostConnector) count() {
	c.mu.Lock()
	c.queries++
	c.mu.Unlock()
}

func (c *hostConnector) queryCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.queries
}

type hostDriver struct{}

func (hostDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("hostDriver: use sql.OpenDB")
}

type hostConn struct{ c *hostConnector }

func (*hostConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("hostConn: unexpected Prepare call")
}
func (*hostConn) Close() error { return nil }
func (*hostConn) Begin() (driver.Tx, error) {
	return nil, errors.New("hostConn: unexpected Begin call")
}

func (h *hostConn) QueryContext(_ context.Context, rawQuery string, args []driver.NamedValue) (driver.Rows, error) {
	h.c.count()
	if h.c.failAll != nil {
		return nil, h.c.failAll
	}
	q := normalizeKVQuery(rawQuery)
	switch {
	case strings.Contains(q, "AND key LIKE"):
		return h.c.listRows(args)
	case strings.Contains(q, "AND key ="):
		return h.c.getRow(args)
	default:
		return nil, fmt.Errorf("hostConn: unexpected query: %s", q)
	}
}

func (c *hostConnector) getRow(args []driver.NamedValue) (driver.Rows, error) {
	tid, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	key, err := argString(args, 2)
	if err != nil {
		return nil, err
	}

	c.store.mu.RLock()
	defer c.store.mu.RUnlock()
	r, ok := c.store.data[kvStoreKey(uuid.MustParse(tid), key)]
	if !ok {
		return &hostFakeRows{cols: []string{"value", "version"}}, nil
	}
	return &hostFakeRows{
		cols: []string{"value", "version"},
		rows: []hostFakeRow{{key: r.key, version: r.version, value: append([]byte(nil), r.value...)}},
	}, nil
}

func (c *hostConnector) listRows(args []driver.NamedValue) (driver.Rows, error) {
	tid, err := argString(args, 1)
	if err != nil {
		return nil, err
	}
	pattern, err := argString(args, 2)
	if err != nil {
		return nil, err
	}
	after, err := argString(args, 3)
	if err != nil {
		return nil, err
	}
	limit, err := argInt64(args, 4)
	if err != nil {
		return nil, err
	}
	re, err := likeToRegexp(pattern)
	if err != nil {
		return nil, err
	}

	c.store.mu.RLock()
	var keys []string
	for sk, r := range c.store.data {
		if r.tenantID.String() != tid {
			continue
		}
		if r.key <= after || !re.MatchString(r.key) {
			continue
		}
		keys = append(keys, sk)
	}
	sort.Slice(keys, func(i, j int) bool { return c.store.data[keys[i]].key < c.store.data[keys[j]].key })
	if int64(len(keys)) > limit {
		keys = keys[:limit]
	}
	rows := make([]hostFakeRow, 0, len(keys))
	for _, sk := range keys {
		r := c.store.data[sk]
		rows = append(rows, hostFakeRow{key: r.key, version: r.version, value: append([]byte(nil), r.value...)})
	}
	c.store.mu.RUnlock()

	return &hostFakeRows{
		cols:         []string{"key", "version", "value"},
		rows:         rows,
		nextErrAfter: c.nextErrAfter,
		scanErrAt:    c.scanErrAt,
	}, nil
}

// likeToRegexp turns a LIKE pattern with ESCAPE '!' into an anchored regexp.
// % and _ are wildcards, a character after ! is literal, everything else is
// literal. It is deliberately narrow: it models only what list emits.
func likeToRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '!' && i+1 < len(pattern) {
			i++
			b.WriteString(regexp.QuoteMeta(string(pattern[i])))
			continue
		}
		switch ch {
		case '%':
			b.WriteString(".*")
		case '_':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

type hostFakeRow struct {
	key     string
	version int
	value   []byte
}

type hostFakeRows struct {
	cols         []string
	rows         []hostFakeRow
	i            int
	nextErrAfter int
	scanErrAt    int
}

func (r *hostFakeRows) Columns() []string { return r.cols }
func (r *hostFakeRows) Close() error      { return nil }

func (r *hostFakeRows) Next(dest []driver.Value) error {
	if r.i >= len(r.rows) {
		return io.EOF
	}
	if r.nextErrAfter > 0 && r.i >= r.nextErrAfter {
		return errors.New("hostFakeRows: injected Next error")
	}
	row := r.rows[r.i]
	r.i++

	for i, col := range r.cols {
		switch col {
		case "key":
			dest[i] = row.key
		case "version":
			if r.scanErrAt > 0 && r.i == r.scanErrAt {
				// A type database/sql cannot convert into the *int dest is a
				// Scan failure, which is why it is a string here: rows.Err()
				// never sees it, and that is exactly the arm under test.
				dest[i] = "not-an-int"
			} else {
				dest[i] = int64(row.version)
			}
		case "value":
			dest[i] = row.value
		default:
			return fmt.Errorf("hostFakeRows: unknown column %q", col)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func newHostTestPlugin(t *testing.T) (*Plugin, *hostConnector) {
	t.Helper()
	conn := &hostConnector{store: newFakeKVStore()}
	db := sql.OpenDB(conn)
	t.Cleanup(func() { _ = db.Close() })
	return &Plugin{
		db:      &engine.SQLDBAdapter{DB: db, Dialect: plugin.DialectPostgres},
		dialect: plugin.DialectPostgres,
		logger:  slog.Default(),
		config:  Config{MaxValueSize: 1 << 20},
	}, conn
}

func seedHostValue(t *testing.T, conn *hostConnector, tid uuid.UUID, key string, value string) {
	t.Helper()
	conn.store.mu.Lock()
	defer conn.store.mu.Unlock()
	conn.store.data[kvStoreKey(tid, key)] = &kvRow{
		tenantID: tid,
		key:      key,
		value:    []byte(value),
		version:  1,
	}
}

func hostCtx(tid uuid.UUID) context.Context {
	return plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: tid.String()})
}

// hostRecordingRegistry records what RegisterHostFunctions registers, without
// running any of it.
type hostRecordingRegistry struct {
	names []string
	opts  []plugin.FuncOptions
	fns   []plugin.PluginFunc
}

func (r *hostRecordingRegistry) Register(opts plugin.FuncOptions, fn plugin.PluginFunc) error {
	r.names = append(r.names, opts.Name)
	r.opts = append(r.opts, opts)
	r.fns = append(r.fns, fn)
	return nil
}

// registeredFunc returns the PluginFunc RegisterTyped registered for name, so
// a test can assert on the exact JSON a workflow receives rather than on a
// struct marshalled a second time here.
func registeredFunc(t *testing.T, p *Plugin, name string) plugin.PluginFunc {
	t.Helper()
	reg := &hostRecordingRegistry{}
	if err := p.RegisterHostFunctions(reg); err != nil {
		t.Fatalf("RegisterHostFunctions: %v", err)
	}
	for i, n := range reg.names {
		if n == name {
			return reg.fns[i]
		}
	}
	t.Fatalf("host function %q was not registered", name)
	return nil
}

// ---------------------------------------------------------------------------
// Registration and the tenant helper
// ---------------------------------------------------------------------------

func TestKvstoreRegisterHostFunctions(t *testing.T) {
	p, _ := newHostTestPlugin(t)
	reg := &hostRecordingRegistry{}
	if err := p.RegisterHostFunctions(reg); err != nil {
		t.Fatalf("RegisterHostFunctions: %v", err)
	}
	if want := []string{"get", "list", "put", "delete"}; !reflect.DeepEqual(reg.names, want) {
		t.Fatalf("registered %v, want %v", reg.names, want)
	}
	// Idempotent is PER NAME: the reads are idempotent (row 6), the writes are
	// not (design 5.2). SameValueOnReplay is false for all four.
	idempotent := map[string]bool{"get": true, "list": true, "put": false, "delete": false}
	for _, o := range reg.opts {
		if o.Idempotent != idempotent[o.Name] {
			t.Errorf("%s: Idempotent = %v, want %v", o.Name, o.Idempotent, idempotent[o.Name])
		}
		if o.SameValueOnReplay {
			t.Errorf("%s: SameValueOnReplay = true, want false", o.Name)
		}
	}

	var nilReg plugin.FuncRegistry
	if err := p.RegisterHostFunctions(nilReg); err == nil {
		t.Fatal("a nil registry must be refused")
	}
}

func TestKvstoreRequireTenant(t *testing.T) {
	p, _ := newHostTestPlugin(t)
	tid := uuid.New()

	cases := []struct {
		name string
		cc   *plugin.CallContext
		want string // substring; "" means no error
	}{
		{"absent", nil, "no tenant context"},
		{"empty", &plugin.CallContext{TenantID: ""}, "no tenant context"},
		{"not a uuid", &plugin.CallContext{TenantID: "not-a-uuid"}, "tenant \"not-a-uuid\" is not a UUID"},
		{"valid", &plugin.CallContext{TenantID: tid.String()}, ""},
	}
	for _, tc := range cases {
		for _, fn := range []string{"get", "list", "put", "delete"} {
			t.Run(tc.name+"/"+fn, func(t *testing.T) {
				ctx := context.Background()
				if tc.cc != nil {
					ctx = plugin.WithCallContext(ctx, tc.cc)
				}
				got, err := p.requireTenant(ctx, fn)
				if tc.want == "" {
					if err != nil {
						t.Fatalf("requireTenant: %v", err)
					}
					if got != tid {
						t.Fatalf("tenant = %v, want %v", got, tid)
					}
					return
				}
				if err == nil {
					t.Fatal("want an error, got nil")
				}
				if !strings.Contains(err.Error(), "kvstore: "+fn+": "+tc.want) {
					t.Fatalf("error = %q, want it to contain %q", err, "kvstore: "+fn+": "+tc.want)
				}
			})
		}
	}
}

func TestKvstoreRefusesTheTenantBeforeAnyStatement(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	conn.failAll = errors.New("injected: any statement at all is a defect here")

	if _, err := p.get(context.Background(), GetInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: get: no tenant context") {
		t.Fatalf("get error = %v, want kvstore: get: no tenant context", err)
	}
	if _, err := p.list(context.Background(), ListInput{}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: list: no tenant context") {
		t.Fatalf("list error = %v, want kvstore: list: no tenant context", err)
	}
	if _, err := p.put(context.Background(), PutInput{Key: "k", Value: json.RawMessage(`1`)}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: put: no tenant context") {
		t.Fatalf("put error = %v, want kvstore: put: no tenant context", err)
	}
	if _, err := p.delete(context.Background(), DeleteInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: delete: no tenant context") {
		t.Fatalf("delete error = %v, want kvstore: delete: no tenant context", err)
	}
	if n := conn.queryCount(); n != 0 {
		t.Fatalf("%d statement(s) reached the database; the tenant refusal must run first", n)
	}
}

func TestKvstoreRefusesTheTenantBeforeTheNilDatabase(t *testing.T) {
	p := &Plugin{dialect: plugin.DialectPostgres}
	if _, err := p.get(context.Background(), GetInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "no tenant context") {
		t.Fatalf("get error = %v, want the tenant refusal, not no database", err)
	}
	if _, err := p.list(context.Background(), ListInput{}); err == nil ||
		!strings.Contains(err.Error(), "no tenant context") {
		t.Fatalf("list error = %v, want the tenant refusal, not no database", err)
	}
	if _, err := p.put(context.Background(), PutInput{Key: "k", Value: json.RawMessage(`1`)}); err == nil ||
		!strings.Contains(err.Error(), "no tenant context") {
		t.Fatalf("put error = %v, want the tenant refusal, not no database", err)
	}
	if _, err := p.delete(context.Background(), DeleteInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "no tenant context") {
		t.Fatalf("delete error = %v, want the tenant refusal, not no database", err)
	}
}

func TestKvstoreRefusesANilDatabase(t *testing.T) {
	p := &Plugin{dialect: plugin.DialectPostgres}
	ctx := hostCtx(uuid.New())
	if _, err := p.get(ctx, GetInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: get: no database") {
		t.Fatalf("get error = %v, want kvstore: get: no database", err)
	}
	// The list arm needs a tenant and a valid (empty) cursor, so it reaches the
	// nil-db check. Note for the mutant list: deleting get's nil-db check reds
	// this by PANIC on the nil interface, not by an assertion.
	if _, err := p.list(ctx, ListInput{}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: list: no database") {
		t.Fatalf("list error = %v, want kvstore: list: no database", err)
	}
	if _, err := p.put(ctx, PutInput{Key: "k", Value: json.RawMessage(`1`)}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: put: no database") {
		t.Fatalf("put error = %v, want kvstore: put: no database", err)
	}
	if _, err := p.delete(ctx, DeleteInput{Key: "k"}); err == nil ||
		!strings.Contains(err.Error(), "kvstore: delete: no database") {
		t.Fatalf("delete error = %v, want kvstore: delete: no database", err)
	}
}

// ---------------------------------------------------------------------------
// get
// ---------------------------------------------------------------------------

func TestKvstoreGetRefusesAnEmptyKey(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	conn.failAll = errors.New("injected: no statement may run for an empty key")

	_, err := p.get(hostCtx(uuid.New()), GetInput{Key: ""})
	if err == nil || err.Error() != "kvstore: get: invalid_input: key is required" {
		t.Fatalf("error = %v, want the empty-key refusal", err)
	}
	if n := conn.queryCount(); n != 0 {
		t.Fatalf("%d statement(s) ran for an empty key", n)
	}
}

func TestKvstoreGetKeyLengthBound(t *testing.T) {
	const fourByte = "\U0001F600" // one code point, four UTF-8 bytes

	t.Run("empty", func(t *testing.T) {
		p, _ := newHostTestPlugin(t)
		_, err := p.get(hostCtx(uuid.New()), GetInput{Key: ""})
		if err == nil || !strings.Contains(err.Error(), "invalid_input: key is required") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("exactly 255 bytes in 66 runes is accepted", func(t *testing.T) {
		p, _ := newHostTestPlugin(t)
		key := strings.Repeat(fourByte, 63) + "abc" // 63*4 + 3 = 255 bytes
		if len(key) != 255 || len([]rune(key)) != 66 {
			t.Fatalf("fixture: %d bytes, %d runes; want 255 bytes in 66 runes", len(key), len([]rune(key)))
		}
		out, err := p.get(hostCtx(uuid.New()), GetInput{Key: key})
		if err != nil {
			t.Fatalf("a 255-byte key must be accepted, got %v", err)
		}
		if out.Found {
			t.Fatal("the fake seeded nothing, so Found must be false")
		}
	})

	t.Run("256 bytes in 67 runes is refused", func(t *testing.T) {
		p, _ := newHostTestPlugin(t)
		key := strings.Repeat(fourByte, 63) + "abcd"
		_, err := p.get(hostCtx(uuid.New()), GetInput{Key: key})
		if err == nil || !strings.Contains(err.Error(), "too_long: key is 256 bytes (255 max)") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("256 bytes in 64 runes is refused", func(t *testing.T) {
		// 64 code points, each four bytes: 64 runes, 256 bytes. A rune-counting
		// check would ACCEPT this, which is why the arm exists.
		p, _ := newHostTestPlugin(t)
		key := strings.Repeat(fourByte, 64)
		if len(key) != 256 || len([]rune(key)) != 64 {
			t.Fatalf("fixture: %d bytes, %d runes; want 256 bytes in 64 runes", len(key), len([]rune(key)))
		}
		_, err := p.get(hostCtx(uuid.New()), GetInput{Key: key})
		if err == nil || !strings.Contains(err.Error(), "too_long: key is 256 bytes (255 max)") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("300 ASCII bytes is refused", func(t *testing.T) {
		p, _ := newHostTestPlugin(t)
		_, err := p.get(hostCtx(uuid.New()), GetInput{Key: strings.Repeat("a", 300)})
		if err == nil || !strings.Contains(err.Error(), "too_long: key is 300 bytes (255 max)") {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestKvstoreGetReturnsAValue(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	seedHostValue(t, conn, tid, "k", `{"a":1,"b":[true,null]}`)

	fn := registeredFunc(t, p, "get")
	raw, err := fn(hostCtx(tid), `{"key":"k"}`)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var got struct {
		Found   bool            `json:"found"`
		Value   json.RawMessage `json:"value"`
		Version int             `json:"version"`
		Size    int             `json:"size"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if !got.Found || got.Version != 1 {
		t.Fatalf("found=%v version=%d, want true/1 (%s)", got.Found, got.Version, raw)
	}
	var want, have any
	if err := json.Unmarshal([]byte(`{"a":1,"b":[true,null]}`), &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(got.Value, &have); err != nil {
		t.Fatalf("value is not JSON: %v (%s)", err, got.Value)
	}
	if !reflect.DeepEqual(want, have) {
		t.Fatalf("value = %s, want the seeded JSON value", got.Value)
	}
	if w := len(`{"a":1,"b":[true,null]}`); got.Size != w {
		t.Fatalf("size = %d, want %d (the value's encoded length)", got.Size, w)
	}
	if len(raw) > maxEncodedResponseBytes {
		t.Fatalf("response is %d bytes, over the %d cap", len(raw), maxEncodedResponseBytes)
	}
}

func TestKvstoreGetReturnsNotFound(t *testing.T) {
	p, _ := newHostTestPlugin(t)
	fn := registeredFunc(t, p, "get")
	raw, err := fn(hostCtx(uuid.New()), `{"key":"missing"}`)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if raw != `{"found":false}` {
		t.Fatalf("response = %s, want exactly {\"found\":false}", raw)
	}
}

func TestKvstoreGetReturnsTooLargeWithoutAValue(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	// 20 480 literal '<' in one JSON string. json.Marshal HTML-escapes each to
	// the six bytes \u003c, so the encoded value is about 122 KB -- over the
	// cap although the stored length is 20 482 bytes, under it. That is the
	// point of measuring the ENCODED response (design row 5a).
	value := `"` + strings.Repeat("<", 20_480) + `"`
	seedHostValue(t, conn, tid, "big", value)

	fn := registeredFunc(t, p, "get")
	raw, err := fn(hostCtx(tid), `{"key":"big"}`)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	if string(got["too_large"]) != "true" {
		t.Fatalf("too_large = %s, want true", got["too_large"])
	}
	if _, ok := got["value"]; ok {
		t.Fatalf("the response carries a value: %s", raw)
	}
	var size int
	if err := json.Unmarshal(got["size"], &size); err != nil {
		t.Fatalf("size: %v", err)
	}
	if size <= maxEncodedResponseBytes {
		t.Fatalf("size = %d, want over the %d cap for this fixture", size, maxEncodedResponseBytes)
	}
	if string(got["version"]) != "1" {
		t.Fatalf("version = %s, want 1", got["version"])
	}
}

// TestKvstoreGetBracketsTheCap pins the cap decision at the boundary: the same
// fixture on both sides, one byte of value length apart. This pair is what
// shows a stored-length decision (the mutant) discriminates from an
// encoded-length one.
func TestKvstoreGetBracketsTheCap(t *testing.T) {
	t.Run("32 000 plain chars are returned", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		seedHostValue(t, conn, tid, "k", `"`+strings.Repeat("a", 32_000)+`"`)
		out, err := p.get(hostCtx(tid), GetInput{Key: "k"})
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if !out.Found || out.TooLarge || len(out.Value) == 0 {
			t.Fatalf("found=%v too_large=%v valueLen=%d, want the value", out.Found, out.TooLarge, len(out.Value))
		}
	})

	t.Run("33 000 plain chars are too large", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		seedHostValue(t, conn, tid, "k", `"`+strings.Repeat("a", 33_000)+`"`)
		out, err := p.get(hostCtx(tid), GetInput{Key: "k"})
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if !out.Found || !out.TooLarge || len(out.Value) != 0 {
			t.Fatalf("found=%v too_large=%v valueLen=%d, want too_large with no value", out.Found, out.TooLarge, len(out.Value))
		}
	})
}

func TestKvstoreGetWrapsAStoreError(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	conn.failAll = errors.New("injected store failure")
	_, err := p.get(hostCtx(uuid.New()), GetInput{Key: "k"})
	if err == nil || !strings.Contains(err.Error(), `kvstore: get: reading key "k"`) {
		t.Fatalf("error = %v, want the wrapped reading-key error", err)
	}
	if !errors.Is(err, conn.failAll) {
		t.Fatalf("error = %v, want it to wrap the injected failure", err)
	}
}

func TestKvstoreGetWrapsAnInvalidStoredValue(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	// SQL Server's value column is NVARCHAR(MAX) with no ISJSON check, so a
	// non-JSON string can be stored there and must surface as an error.
	seedHostValue(t, conn, tid, "k", "not json")
	_, err := p.get(hostCtx(tid), GetInput{Key: "k"})
	if err == nil || !strings.Contains(err.Error(), `kvstore: get: encoding key "k" stored value`) {
		t.Fatalf("error = %v, want the stored-value encoding error", err)
	}
}

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

func TestKvstoreListReturnsEntriesWithoutValues(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	seedHostValue(t, conn, tid, "p1", `{"value":"this key mentions value"}`)
	seedHostValue(t, conn, tid, "p2", `{"x":1}`)

	out, err := p.list(hostCtx(tid), ListInput{Prefix: "p"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(out.Entries))
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Entries []map[string]json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	for i, e := range page.Entries {
		if _, ok := e["value"]; ok {
			t.Fatalf("entry %d carries a value: %s", i, b)
		}
	}
	if len(b) > maxEncodedResponseBytes {
		t.Fatalf("page is %d bytes, over the cap", len(b))
	}
}

func TestKvstoreListEntrySizeAgreesWithGet(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	seedHostValue(t, conn, tid, "k", `{"a":1}`)

	got, err := p.get(hostCtx(tid), GetInput{Key: "k"})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	out, err := p.list(hostCtx(tid), ListInput{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out.Entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(out.Entries))
	}
	if out.Entries[0].Size != got.Size {
		t.Fatalf("list entry size = %d, get size = %d; a normal entry reports the same quantity", out.Entries[0].Size, got.Size)
	}
	if w := len(`{"a":1}`); got.Size != w {
		t.Fatalf("size = %d, want %d", got.Size, w)
	}
}

func TestKvstoreListReturnsEmptyEntriesNotNull(t *testing.T) {
	p, _ := newHostTestPlugin(t)
	fn := registeredFunc(t, p, "list")
	raw, err := fn(hostCtx(uuid.New()), `{}`)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if raw != `{"entries":[]}` {
		t.Fatalf("response = %s, want exactly {\"entries\":[]}", raw)
	}
}

func seedPrefixKeys(t *testing.T, conn *hostConnector, tid uuid.UUID, prefix string, n int) []string {
	t.Helper()
	keys := make([]string, 0, n)
	for i := 0; i < n; i++ {
		k := fmt.Sprintf("%s%04d", prefix, i)
		seedHostValue(t, conn, tid, k, "0")
		keys = append(keys, k)
	}
	return keys
}

func TestKvstoreListStopsAtOneHundred(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	seedPrefixKeys(t, conn, tid, "k-", 150)

	first, err := p.list(hostCtx(tid), ListInput{}) // Limit 0 -> 100
	if err != nil {
		t.Fatalf("list page 1: %v", err)
	}
	if len(first.Entries) != 100 || first.Next == "" {
		t.Fatalf("page 1: %d entries, next=%q; want 100 and a cursor", len(first.Entries), first.Next)
	}
	second, err := p.list(hostCtx(tid), ListInput{After: first.Next})
	if err != nil {
		t.Fatalf("list page 2: %v", err)
	}
	if len(second.Entries) != 50 || second.Next != "" {
		t.Fatalf("page 2: %d entries, next=%q; want 50 and no cursor", len(second.Entries), second.Next)
	}

	seen := map[string]int{}
	for _, page := range []ListOutput{first, second} {
		for _, e := range page.Entries {
			seen[e.Key]++
		}
	}
	if len(seen) != 150 {
		t.Fatalf("saw %d distinct keys, want 150", len(seen))
	}
	for k, n := range seen {
		if n != 1 {
			t.Fatalf("key %q appeared %d times", k, n)
		}
	}
}

func TestKvstoreListClampsTheLimit(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	seedPrefixKeys(t, conn, tid, "k-", 150)

	for _, limit := range []int{-1, 0, 101, 500} {
		t.Run(fmt.Sprintf("limit=%d", limit), func(t *testing.T) {
			out, err := p.list(hostCtx(tid), ListInput{Limit: limit})
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(out.Entries) != 100 || out.Next == "" {
				t.Fatalf("%d entries, next=%q; want 100 and a cursor", len(out.Entries), out.Next)
			}
		})
	}
}

// TestKvstoreListStopsOnTheEncodedPage is C3's test: the only bound on a list
// response is the encoded page, and it must stop before 100 entries when the
// page's encoded size crosses the budget.
func TestKvstoreListStopsOnTheEncodedPage(t *testing.T) {
	p, conn := newHostTestPlugin(t)
	tid := uuid.New()
	// 100 keys of 250 bytes; the entry plus the cursor crosses the 24 KiB
	// budget somewhere around 85 entries, well before the item bound.
	for i := 0; i < 100; i++ {
		seedHostValue(t, conn, tid, fmt.Sprintf("%s%04d", strings.Repeat("k", 246), i), "0")
	}

	out, err := p.list(hostCtx(tid), ListInput{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out.Entries) >= 100 {
		t.Fatalf("%d entries: the page did not stop on the encoded size", len(out.Entries))
	}
	if out.Next == "" {
		t.Fatal("a page cut by the byte budget must carry a cursor")
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > listPageByteBudget {
		t.Fatalf("page is %d bytes, over the %d budget", len(b), listPageByteBudget)
	}
}

// TestKvstoreListKeepsALongKeyPageUnderTheCap is C1's test. Every key is
// 3 000 bytes, so the cursor past any page is ~4 076 bytes and a reserve
// constant derived from a key-length premise is wrong by ~1 772 bytes per
// page. The arithmetic: six entries at ~3 031 bytes plus the 4 076-byte cursor
// is ~22.3 KB (under the 24 KiB budget); a seventh is ~25.3 KB (over it). A
// reserve of 2 304 would admit the seventh and deliver a page over the budget.
func TestKvstoreListKeepsALongKeyPageUnderTheCap(t *testing.T) {
	t.Run("3000-byte keys", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		for i := 0; i < 12; i++ {
			seedHostValue(t, conn, tid, fmt.Sprintf("%s%04d", strings.Repeat("k", 2996), i), "0")
		}

		seen := map[string]int{}
		after := ""
		for page := 1; page <= 20; page++ {
			out, err := p.list(hostCtx(tid), ListInput{After: after})
			if err != nil {
				t.Fatalf("page %d: %v", page, err)
			}
			b, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("page %d: %d entries, %d bytes, cursor %d bytes", page, len(out.Entries), len(b), len(out.Next))
			if len(b) > maxEncodedResponseBytes {
				t.Fatalf("page %d is %d bytes, over the %d cap", page, len(b), maxEncodedResponseBytes)
			}
			if len(b) > listPageByteBudget {
				t.Fatalf("page %d is %d bytes, over the %d budget", page, len(b), listPageByteBudget)
			}
			for _, e := range out.Entries {
				seen[e.Key]++
			}
			if out.Next == "" {
				break
			}
			after = out.Next
		}
		if len(seen) != 12 {
			t.Fatalf("saw %d distinct keys, want 12", len(seen))
		}
		for k, n := range seen {
			if n != 1 {
				t.Fatalf("key of %d bytes appeared %d times", len(k), n)
			}
		}
	})

	t.Run("a 290-byte key of control characters round-trips", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		// 290 \x01 characters JSON-escape to ~1 740 bytes, so the cursor
		// carries control characters. A second key shares those first 290
		// bytes and sorts after them, which is what gives this page a cursor.
		key := strings.Repeat("\x01", 290)
		after := key + "\x02"
		seedHostValue(t, conn, tid, key, "0")
		seedHostValue(t, conn, tid, after, "0")

		out, err := p.list(hostCtx(tid), ListInput{Prefix: key, Limit: 1})
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(out.Entries) != 1 || out.Entries[0].Key != key || out.Next == "" {
			t.Fatalf("entries=%d keyMatch=%v next=%q, want the control-character key and a cursor",
				len(out.Entries), len(out.Entries) == 1 && out.Entries[0].Key == key, out.Next)
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("page %d bytes, cursor %d bytes", len(b), len(out.Next))
		if len(b) > listPageByteBudget {
			t.Fatalf("page is %d bytes, over the %d budget", len(b), listPageByteBudget)
		}
		next, err := p.list(hostCtx(tid), ListInput{Prefix: key, Limit: 1, After: out.Next})
		if err != nil {
			t.Fatalf("page 2: %v", err)
		}
		if len(next.Entries) != 1 || next.Entries[0].Key != after {
			t.Fatalf("page 2 = %+v, want just the key after the control-character one", next.Entries)
		}
	})
}

// TestKvstoreListMarksAnUndeliverableFirstEntryTooLarge is C2's test: the
// decided behaviour when the page's FIRST entry alone exceeds the budget. Each
// band seeds a short key AFTER the long one so a cursor exists (form 3 is
// unreachable without one) and the long key sorts first.
func TestKvstoreListMarksAnUndeliverableFirstEntryTooLarge(t *testing.T) {
	const p = "c2-"

	bands := []struct {
		name    string
		keyLen  int
		wantErr bool
	}{
		{"form 1: 12000-byte key", 12_000, false},
		{"form 2: 18000-byte key", 18_000, false},
		{"form 3: 30000-byte key", 30_000, true},
	}

	for _, band := range bands {
		t.Run(band.name, func(t *testing.T) {
			pl, conn := newHostTestPlugin(t)
			tid := uuid.New()
			longKey := p + "a" + strings.Repeat("x", band.keyLen-len(p)-1)
			if len(longKey) != band.keyLen {
				t.Fatalf("fixture: key is %d bytes, want %d", len(longKey), band.keyLen)
			}
			seedHostValue(t, conn, tid, longKey, "0")
			seedHostValue(t, conn, tid, p+"z", "0")

			out, err := pl.list(hostCtx(tid), ListInput{})
			if band.wantErr {
				if err == nil {
					t.Fatalf("want the form-3 error for a %d-byte key, got page %+v", band.keyLen, out)
				}
				if !strings.Contains(err.Error(), fmt.Sprintf("a stored key of %d bytes", band.keyLen)) {
					t.Fatalf("error = %v, want it to name %d", err, band.keyLen)
				}
				return
			}
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(out.Entries) != 1 || !out.Entries[0].TooLarge || out.Next == "" {
				t.Fatalf("entries=%+v next=%q, want one too_large entry and a cursor", out.Entries, out.Next)
			}
			b, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d-byte key: page %d bytes, cursor %d bytes", band.keyLen, len(b), len(out.Next))
			if len(b) > maxEncodedResponseBytes {
				t.Fatalf("page is %d bytes, over the %d cap", len(b), maxEncodedResponseBytes)
			}

			// Size is the entry's OWN encoded length, not the value's (1 byte).
			normal, err := json.Marshal(ListEntry{Key: longKey, Version: 1, Size: 1})
			if err != nil {
				t.Fatal(err)
			}
			if out.Entries[0].Size != len(normal) {
				t.Fatalf("size = %d, want %d (the entry's own encoded length)", out.Entries[0].Size, len(normal))
			}

			switch band.keyLen {
			case 12_000:
				if out.Entries[0].Key != longKey {
					t.Fatalf("form 1 must carry the key, got %q", out.Entries[0].Key)
				}
			case 18_000:
				if out.Entries[0].Key != "" {
					t.Fatalf("form 2 must omit the key, got %q", out.Entries[0].Key)
				}
			}

			// The listing ADVANCES past a form-2 entry even though the entry
			// does not name its key: the key travels in the cursor.
			next, err := pl.list(hostCtx(tid), ListInput{After: out.Next})
			if err != nil {
				t.Fatalf("page 2: %v", err)
			}
			if len(next.Entries) != 1 || next.Entries[0].Key != p+"z" {
				t.Fatalf("page 2 = %+v, want just %q (a cursor past \"\" would repeat the long key)", next.Entries, p+"z")
			}
		})
	}
}

func TestKvstoreListReportsAMidStreamRowsError(t *testing.T) {
	t.Run("Next fails mid-stream", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		seedPrefixKeys(t, conn, tid, "k-", 3)
		conn.nextErrAfter = 1

		_, err := p.list(hostCtx(tid), ListInput{})
		if err == nil || !strings.Contains(err.Error(), "injected Next error") {
			t.Fatalf("error = %v, want the wrapped Next failure (not a one-entry page)", err)
		}
	})

	t.Run("Scan fails mid-stream", func(t *testing.T) {
		p, conn := newHostTestPlugin(t)
		tid := uuid.New()
		seedPrefixKeys(t, conn, tid, "k-", 3)
		conn.scanErrAt = 2

		_, err := p.list(hostCtx(tid), ListInput{})
		if err == nil || !strings.Contains(err.Error(), "reading keys with prefix") {
			t.Fatalf("error = %v, want the wrapped Scan failure (not a one-entry page)", err)
		}
	})
}

func TestKvstoreLikePrefixPattern(t *testing.T) {
	cases := []struct {
		prefix string
		d      plugin.Dialect
		want   string
	}{
		{"", plugin.DialectPostgres, "%"},
		{"a%", plugin.DialectPostgres, "a!%%"},
		{"a_", plugin.DialectPostgres, "a!_%"},
		{"a!", plugin.DialectPostgres, "a!!%"},
		{"a[", plugin.DialectPostgres, "a[%"},
		{"a]", plugin.DialectPostgres, "a]%"},
		{"a%", plugin.DialectMySQL, "a!%%"},
		{"a_", plugin.DialectMySQL, "a!_%"},
		{"a!", plugin.DialectMySQL, "a!!%"},
		{"a[", plugin.DialectMySQL, "a[%"},
		{"a]", plugin.DialectMySQL, "a]%"},
		{"a%", plugin.DialectMSSQL, "a!%%"},
		{"a_", plugin.DialectMSSQL, "a!_%"},
		{"a!", plugin.DialectMSSQL, "a!!%"},
		{"a[", plugin.DialectMSSQL, "a[[]%"},
		{"a]", plugin.DialectMSSQL, "a]%"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/%q", tc.d, tc.prefix), func(t *testing.T) {
			if got := likePrefixPattern(tc.prefix, tc.d); got != tc.want {
				t.Fatalf("likePrefixPattern(%q, %s) = %q, want %q", tc.prefix, tc.d, got, tc.want)
			}
		})
	}
}

func TestKvstoreListRefusesAStaleCursor(t *testing.T) {
	p, _ := newHostTestPlugin(t)
	tid := uuid.New()

	t.Run("malformed", func(t *testing.T) {
		_, err := p.list(hostCtx(tid), ListInput{After: "!!!not-base64!!!"})
		if err == nil || !strings.Contains(err.Error(), "invalid_input: cursor is not one this server issued") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("another listing's cursor", func(t *testing.T) {
		foreign := encodeListCursor(listHash(tid, "other-prefix"), "some-key")
		_, err := p.list(hostCtx(tid), ListInput{Prefix: "p", After: foreign})
		if err == nil || !strings.Contains(err.Error(), "invalid_input: cursor was issued for a different tenant or prefix") {
			t.Fatalf("error = %v", err)
		}
	})
}
