package pgvector

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#3890. These run on the fake driver: they assert the statements the
// plugin SENDS and how it classifies what comes back. What the database does
// with them is measured on a real pgvector in
// pgvector_with_the_vector_extension_test.go.

func newPlugin(t *testing.T) (*Plugin, *fakeConnector) {
	t.Helper()
	db, fc := fakeDB(t)
	return &Plugin{db: &engine.SQLDBAdapter{DB: db}}, fc
}

// loggedPlugin is newPlugin with a logger whose output the test can read.
func loggedPlugin(t *testing.T) (*Plugin, *fakeConnector, *bytes.Buffer) {
	t.Helper()
	p, fc := newPlugin(t)
	buf := &bytes.Buffer{}
	p.logger = slog.New(slog.NewTextHandler(&syncWriter{w: buf}, nil))
	return p, fc, buf
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}

func statements(fc *fakeConnector) []string {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	return append(append([]string{}, fc.queries...), fc.execs...)
}

func countContaining(stmts []string, sub string) int {
	n := 0
	for _, s := range stmts {
		if strings.Contains(strings.Join(strings.Fields(s), " "), sub) {
			n++
		}
	}
	return n
}

func TestANonPostgresWorkerRefusesEveryPgvectorCall(t *testing.T) {
	for _, d := range []plugin.Dialect{plugin.DialectMySQL, plugin.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			db, fc := fakeDB(t)
			fc.addCollection("docs", 3)
			p := &Plugin{}
			cfg := `{"default_collection":"docs","dimensions":3}`
			env := &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Dialect: d, Config: []byte(cfg)}
			if err := p.Init(context.Background(), env); err != nil {
				t.Fatalf("Init on %s: %v (the worker must boot)", d, err)
			}
			if got := statements(fc); len(got) != 0 {
				t.Fatalf("Init issued %d statements on %s: %v", len(got), d, got)
			}
			for name, call := range map[string]func(context.Context, string) (string, error){
				"search": p.search, "upsert": p.upsert, "upsert_batch": p.upsertBatch, "delete": p.delete,
			} {
				_, err := call(tenantCtx(), `{"collection":"docs","id":"x","items":[{"external_id":"a"}]}`)
				want := "requires PostgreSQL; this worker's database is " + string(d)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%s on %s: err = %v, want it to contain %q", name, d, err, want)
				}
			}
			if got := statements(fc); len(got) != 0 {
				t.Errorf("a refused call issued %d statements: %v", len(got), got)
			}
		})
	}

	t.Run("the empty dialect is PostgreSQL", func(t *testing.T) {
		db, fc := fakeDB(t)
		p := &Plugin{}
		env := &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Config: []byte(`{"default_collection":"docs"}`)}
		if err := p.Init(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if countContaining(statements(fc), "INSERT INTO pgvector_collections") != 1 {
			t.Errorf("the empty dialect did not take the PostgreSQL path: %v", statements(fc))
		}
	})

	t.Run("a nil database handle is a readable error, not a panic", func(t *testing.T) {
		p := &Plugin{}
		err := p.Init(context.Background(), &plugin.Environment{Dialect: plugin.DialectPostgres})
		if err == nil || !strings.Contains(err.Error(), "Environment.DB is nil") {
			t.Fatalf("err = %v, want the nil-handle message", err)
		}
	})
}

func TestAnUnconfiguredInitCreatesNoExtension(t *testing.T) {
	run := func(t *testing.T, cfg string) *fakeConnector {
		t.Helper()
		db, fc := fakeDB(t)
		fc.extVersion = "" // available to the server, not installed
		fc.onExec = func(q string, _ []driver.NamedValue) (error, bool) {
			if sqlMatch(q, "CREATE EXTENSION") {
				fc.extVersion = "0.8.1"
				return nil, true
			}
			return nil, false
		}
		p := &Plugin{}
		env := &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Config: []byte(cfg)}
		if err := p.Init(context.Background(), env); err != nil {
			t.Fatalf("Init: %v", err)
		}
		if p.indexesDone != nil {
			<-p.indexesDone
		}
		return fc
	}
	if fc := run(t, ``); countContaining(statements(fc), "CREATE EXTENSION") != 0 {
		t.Errorf("an UNCONFIGURED plugin created a database-wide extension: %v", statements(fc))
	}
	if fc := run(t, `{"collections":[{"name":"docs","dimensions":3}]}`); countContaining(statements(fc), "CREATE EXTENSION IF NOT EXISTS vector") != 1 {
		t.Errorf("a CONFIGURED plugin did not create the extension: %v", statements(fc))
	}
}

func TestACreateExtensionRefusalDoesNotStopInit(t *testing.T) {
	db, fc := fakeDB(t)
	fc.extVersion = ""
	fc.onExec = func(q string, _ []driver.NamedValue) (error, bool) {
		if sqlMatch(q, "CREATE EXTENSION") {
			return &pq.Error{Code: "42501", Message: "permission denied to create extension \"vector\""}, true
		}
		return nil, false
	}
	p := &Plugin{}
	env := &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Config: []byte(`{"default_collection":"docs","dimensions":3}`)}
	if err := p.Init(context.Background(), env); err != nil {
		t.Fatalf("Init failed on a refused CREATE EXTENSION: %v", err)
	}
	_, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3]}`)
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("err = %v, want the refusal to carry the server's reason", err)
	}
}

func TestAVectorCallIsRefusedReadablyWithoutTheExtension(t *testing.T) {
	p, fc := newPlugin(t)
	fc.extVersion = ""
	fc.addCollection("docs", 3)

	for name, call := range map[string]func() (string, error){
		"search": func() (string, error) {
			return p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3]}`)
		},
		"upsert": func() (string, error) {
			return p.upsert(tenantCtx(), `{"collection":"docs","external_id":"a","embedding":[1,2,3]}`)
		},
		"upsert_batch": func() (string, error) {
			return p.upsertBatch(tenantCtx(), `{"collection":"docs","items":[{"external_id":"a","embedding":[1,2,3]}]}`)
		},
	} {
		_, err := call()
		if err == nil || !strings.Contains(err.Error(), `"vector" extension`) || !strings.Contains(err.Error(), "CREATE EXTENSION vector") {
			t.Errorf("%s: err = %v, want a message naming the extension and CREATE EXTENSION vector", name, err)
		}
	}

	// Everything that needs no extension still works.
	if _, err := p.upsert(tenantCtx(), `{"collection":"docs","external_id":"a","content":"x"}`); err != nil {
		t.Errorf("upsert without an embedding: %v", err)
	}
	if _, err := p.search(tenantCtx(), `{"collection":"docs"}`); err != nil {
		t.Errorf("search without a query vector: %v", err)
	}
	if _, err := p.delete(tenantCtx(), `{"collection":"docs","external_id":"a"}`); err != nil {
		t.Errorf("delete: %v", err)
	}
	t.Run("an extension in a schema off the search_path is named", func(t *testing.T) {
		p, fc := newPlugin(t)
		fc.extSchema = "extensions"
		fc.addCollection("docs", 3)
		_, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3]}`)
		if err == nil || !strings.Contains(err.Error(), `"extensions"`) || !strings.Contains(err.Error(), "search_path") {
			t.Errorf("err = %v, want the schema and the search_path named", err)
		}
	})

	t.Run("a refused call looks again at most every 30 seconds", func(t *testing.T) {
		p, fc := newPlugin(t)
		fc.extVersion = ""
		fc.addCollection("docs", 3)
		in := `{"collection":"docs","query_vector":[1,2,3]}`
		if _, err := p.search(tenantCtx(), in); err == nil {
			t.Fatal("want a refusal")
		}
		fc.extVersion = "0.8.1" // installed after boot
		if _, err := p.search(tenantCtx(), in); err == nil {
			t.Error("a second call inside 30s re-checked pg_extension")
		}
		p.vecMu.Lock()
		p.vec.checked = time.Now().Add(-31 * time.Second)
		p.vecMu.Unlock()
		if _, err := p.search(tenantCtx(), in); err != nil {
			t.Errorf("after 30s the installed extension was not noticed: %v", err)
		}
	})
}

func TestUpsertBatchValidatesBeforeAnyQuery(t *testing.T) {
	item := func(ext string) map[string]any {
		return map[string]any{"external_id": ext, "content": "c", "embedding": []float64{1, 2, 3}}
	}
	many := make([]map[string]any, 1001)
	for i := range many {
		many[i] = item(fmt.Sprintf("e%d", i))
	}
	cases := []struct {
		name  string
		items any
		want  string
	}{
		{"no items", []any{}, "at least one item"},
		{"over the cap", many, "above the maximum of 1000"},
		{"missing external_id", []any{item("")}, "has no external_id"},
		{"duplicate external_id", []any{item("a"), item("b"), item("a")}, "items[0] and items[2] have the same external_id"},
		{"non-object metadata", []any{map[string]any{"external_id": "a", "metadata": []int{1}}}, "metadata must be a JSON object"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, fc := newPlugin(t)
			fc.addCollection("docs", 3)
			in, _ := json.Marshal(map[string]any{"collection": "docs", "items": c.items})
			_, err := p.upsertBatch(tenantCtx(), string(in))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if got := statements(fc); len(got) != 0 {
				t.Errorf("%d statements ran for a refused batch: %v", len(got), got)
			}
		})
	}

	t.Run("an element outside float32 range", func(t *testing.T) {
		p, fc := newPlugin(t)
		fc.addCollection("docs", 3)
		_, err := p.upsertBatch(tenantCtx(), `{"collection":"docs","items":[{"external_id":"a","embedding":[1,2,1e39]}]}`)
		if err == nil || !strings.Contains(err.Error(), "items[0] embedding element 2") {
			t.Fatalf("err = %v, want the item and position named", err)
		}
		if got := statements(fc); len(got) != 0 {
			t.Errorf("statements ran: %v", got)
		}
	})

	t.Run("a wrong length is one lookup and no write", func(t *testing.T) {
		p, fc := newPlugin(t)
		fc.addCollection("docs", 4)
		_, err := p.upsertBatch(tenantCtx(), `{"collection":"docs","items":[{"external_id":"a","embedding":[1,2,3]}]}`)
		if err == nil || !strings.Contains(err.Error(), "stores 4-dimensional embeddings") || !strings.Contains(err.Error(), "has 3") {
			t.Fatalf("err = %v, want both lengths named", err)
		}
		if n := countContaining(statements(fc), "FROM pgvector_collections"); n != 1 {
			t.Errorf("collection lookups = %d, want 1", n)
		}
		if n := countContaining(statements(fc), "INSERT INTO pgvector_embeddings"); n != 0 {
			t.Errorf("%d writes ran", n)
		}
	})
}

func TestCheckFiniteRefusesNaNAndInfinity(t *testing.T) {
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e39, -1e39} {
		if err := checkFinite([]float64{0, v}, "embedding"); err == nil || !strings.Contains(err.Error(), "element 1") {
			t.Errorf("checkFinite(%v) = %v, want a refusal naming element 1", v, err)
		}
	}
	if err := checkFinite([]float64{math.MaxFloat32, -math.MaxFloat32, 0}, "embedding"); err != nil {
		t.Errorf("float32's own extremes were refused: %v", err)
	}
}

func TestUpsertBatchBuildsOneStatementAndMapsReturning(t *testing.T) {
	p, fc := newPlugin(t)
	collID := fc.addCollection("docs", 3)
	var ids = map[string]uuid.UUID{"a": uuid.New(), "b": uuid.New(), "c": uuid.New()}
	fc.onQuery = func(q string, args []driver.NamedValue) (*fakeRows, error, bool) {
		if !sqlMatch(q, "INSERT INTO pgvector_embeddings") {
			return nil, nil, false
		}
		// Return the rows in an order that is NOT the input's: RETURNING makes
		// no promise about order.
		return &fakeRows{cols: []string{"id", "external_id"}, data: [][]driver.Value{
			{ids["c"].String(), "c"}, {ids["a"].String(), "a"}, {ids["b"].String(), "b"},
		}}, nil, true
	}
	out, err := p.upsertBatch(tenantCtx(), `{"collection":"docs","items":[
		{"external_id":"a","content":"A","embedding":[1,2,3]},
		{"external_id":"b","content":"B","metadata":{"k":1}},
		{"external_id":"c","content":"C","embedding":[0.5,0.25,1e-50]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	var got upsertBatchOutput
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if want := []string{ids["a"].String(), ids["b"].String(), ids["c"].String()}; fmt.Sprint(got.IDs) != fmt.Sprint(want) {
		t.Errorf("ids = %v, want them in the order of the input items: %v", got.IDs, want)
	}
	if n := countContaining(statements(fc), "INSERT INTO pgvector_embeddings"); n != 1 {
		t.Fatalf("%d INSERT statements, want ONE for the whole batch", n)
	}
	var insert string
	var args []driver.NamedValue
	for i, q := range fc.queries {
		if sqlMatch(q, "INSERT INTO pgvector_embeddings") {
			insert, args = strings.Join(strings.Fields(q), " "), fc.queryArgs[i]
		}
	}
	if len(args) != 4*3+1 {
		t.Errorf("%d args, want 4n+1 = 13", len(args))
	}
	if !strings.Contains(insert, "COALESCE(EXCLUDED.embedding, pgvector_embeddings.embedding)") {
		t.Errorf("an item without an embedding would erase the stored one:\n%s", insert)
	}
	if !strings.Contains(insert, "'"+collID.String()+"'") {
		t.Errorf("the collection id is not in the statement:\n%s", insert)
	}
	if args[4].Value == nil || args[8].Value != nil {
		t.Errorf("embedding args: item a (index 4) must be present and item b (index 8) NULL; got %v / %v", args[4].Value, args[8].Value)
	}
	if got, want := args[12].Value, "{0.5,0.25,0}"; got != want {
		t.Errorf("1e-50 must be rounded to float32 here, not left to fail as out-of-range on the server: got %v, want %v", got, want)
	}
}

func TestEnsureIndexClassifiesEachOutcome(t *testing.T) {
	id := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	idx := "pgvector_hnsw_11111111222233334444555555555555"
	if len(idx) != 46 || indexName(id) != idx {
		t.Fatalf("indexName = %q (%d), want %q (46)", indexName(id), len(indexName(id)), idx)
	}

	type outcome struct {
		name      string
		state     string // "" none, "valid", "invalid"
		building  bool
		createErr error
		wantExecs []string // statement prefixes, in order
		wantWarn  string
		conflict  bool
	}
	create := "CREATE INDEX CONCURRENTLY IF NOT EXISTS " + idx
	drop := "DROP INDEX CONCURRENTLY IF EXISTS " + idx
	cases := []outcome{
		{name: "valid index is left alone", state: "valid"},
		{name: "invalid but building is left alone", state: "invalid", building: true},
		{name: "invalid and idle is dropped and rebuilt", state: "invalid", wantExecs: []string{drop, create}, wantWarn: "earlier index build did not finish"},
		{name: "absent is built", wantExecs: []string{create}},
		{name: "lost race 42P07 is success", createErr: &pq.Error{Code: "42P07"}, wantExecs: []string{create}},
		{name: "lost race 23505 is success", createErr: &pq.Error{Code: "23505"}, wantExecs: []string{create}},
		{name: "42501 warns with the owner's SQL", createErr: &pq.Error{Code: "42501", Message: "must be owner"}, wantExecs: []string{create},
			wantWarn: "CREATE INDEX IF NOT EXISTS " + idx + " ON pgvector_embeddings USING hnsw"},
		{name: "a dimension error drops the invalid index and records the conflict",
			createErr: &pq.Error{Code: "22000", Message: "expected 4 dimensions, not 3"}, wantExecs: []string{create, drop}, conflict: true,
			wantWarn: "collection refused until restart"},
		{name: "a NaN data error is not a conflict",
			createErr: &pq.Error{Code: "22000", Message: "NaN not allowed in vector"}, wantExecs: []string{create}, wantWarn: "index build failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, fc, logs := loggedPlugin(t)
			fc.onQuery = func(q string, _ []driver.NamedValue) (*fakeRows, error, bool) {
				switch {
				case sqlMatch(q, "FROM pg_index"):
					rows := &fakeRows{cols: []string{"indisvalid"}}
					if c.state != "" {
						rows.data = [][]driver.Value{{c.state == "valid"}}
					}
					return rows, nil, true
				case sqlMatch(q, "FROM pg_stat_progress_create_index"):
					n := int64(0)
					if c.building {
						n = 1
					}
					return &fakeRows{cols: []string{"count"}, data: [][]driver.Value{{n}}}, nil, true
				}
				return nil, nil, false
			}
			fc.onExec = func(q string, _ []driver.NamedValue) (error, bool) {
				if sqlMatch(q, "CREATE INDEX CONCURRENTLY") {
					return c.createErr, true
				}
				return nil, true
			}
			p.ensureIndex(context.Background(), id, "docs", 4)

			fc.mu.Lock()
			execs := append([]string{}, fc.execs...)
			fc.mu.Unlock()
			if len(execs) != len(c.wantExecs) {
				t.Fatalf("statements = %v, want prefixes %v", execs, c.wantExecs)
			}
			for i, w := range c.wantExecs {
				if got := strings.Join(strings.Fields(execs[i]), " "); !strings.HasPrefix(got, w) {
					t.Errorf("statement %d = %q, want prefix %q", i, got, w)
				}
			}
			if c.wantWarn != "" && !strings.Contains(logs.String(), c.wantWarn) {
				t.Errorf("log lacks %q:\n%s", c.wantWarn, logs.String())
			}
			if c.wantWarn == "" && strings.Contains(logs.String(), "level=WARN") {
				t.Errorf("an expected outcome warned:\n%s", logs.String())
			}
			_, got := p.conflictFor("docs")
			if got != c.conflict {
				t.Errorf("conflict recorded = %v, want %v", got, c.conflict)
			}
		})
	}
}

func TestBuildIndexesSkipsACollectionItCannotIndex(t *testing.T) {
	p, fc, logs := loggedPlugin(t)
	p.vec = vectorState{present: true, version: "0.8.1"}
	fc.addCollection("zero", 0) // an old-version-1 row
	fc.addCollection("huge", 3000)
	fc.addCollection("fine", 4)
	p.buildIndexes(context.Background())
	creates := 0
	for _, q := range fc.execs {
		if sqlMatch(q, "CREATE INDEX CONCURRENTLY") {
			creates++
			if !sqlMatch(q, "vector(4)") {
				t.Errorf("built an index that is not the 4-dimension one: %s", q)
			}
		}
	}
	if creates != 1 {
		t.Errorf("%d indexes built, want 1 (dimensions 0 and 3000 cannot be indexed): %v", creates, fc.execs)
	}
	if !strings.Contains(logs.String(), "collection=zero") || !strings.Contains(logs.String(), "out of range") {
		t.Errorf("the out-of-range collection was not named in a WARN:\n%s", logs.String())
	}
}

func TestACollectionWithStoredDimensionsOutsideTheRangeIsRefusedBeforeAnyCast(t *testing.T) {
	p, fc := newPlugin(t)
	fc.addCollection("zero", 0)
	_, err := p.search(tenantCtx(), `{"collection":"zero","query_vector":[1]}`)
	if err == nil || !strings.Contains(err.Error(), "stored dimensions are 0") {
		t.Fatalf("err = %v, want the stored value named", err)
	}
	if n := countContaining(statements(fc), "<=>"); n != 0 {
		t.Errorf("a cast to vector(0) was sent: %v", statements(fc))
	}
	_, err = p.upsert(tenantCtx(), `{"collection":"zero","external_id":"a"}`)
	if err == nil || !strings.Contains(err.Error(), "stored dimensions are 0") {
		t.Errorf("upsert err = %v, want the same refusal", err)
	}
}

func TestVectorSearchSetsTheHNSWSettingsInItsTransaction(t *testing.T) {
	cases := []struct {
		version   string
		topK      int
		wantEf    string
		iterative bool
	}{
		{"0.8.0", 0, "40", true},
		{"0.10.0", 100, "100", true}, // 0.10 is newer than 0.8; a string comparison says otherwise
		{"0.7.4", 5, "40", false},
	}
	for _, c := range cases {
		t.Run(c.version, func(t *testing.T) {
			p, fc := newPlugin(t)
			fc.extVersion = c.version
			collID := fc.addCollection("docs", 3)
			in := `{"collection":"docs","query_vector":[1,2,3]`
			if c.topK > 0 {
				in += fmt.Sprintf(`,"top_k":%d`, c.topK)
			}
			if _, err := p.search(tenantCtx(), in+`}`); err != nil {
				t.Fatal(err)
			}
			fc.mu.Lock()
			defer fc.mu.Unlock()
			if fc.commits != 1 {
				t.Errorf("commits = %d, want the settings and the query in ONE committed transaction", fc.commits)
			}
			ef := -1
			for i, q := range fc.execs {
				if sqlMatch(q, "set_config('hnsw.ef_search'") {
					ef = i
				}
			}
			if ef < 0 {
				t.Fatalf("hnsw.ef_search was not set: %v", fc.execs)
			}
			if args := fc.execArgs[ef]; len(args) != 1 || fmt.Sprint(args[0].Value) != c.wantEf {
				t.Errorf("hnsw.ef_search was set to %v at top_k %d, want %s", args, c.topK, c.wantEf)
			}
			if got := countContaining(fc.execs, "set_config('hnsw.iterative_scan', 'strict_order', true)"); (got == 1) != c.iterative {
				t.Errorf("iterative_scan set %d times at %s, want set=%v", got, c.version, c.iterative)
			}
			last := len(fc.queries) - 1
			q := strings.Join(strings.Fields(fc.queries[last]), " ")
			for _, want := range []string{"e.embedding IS NOT NULL", "(e.embedding::vector(3)) <=> $3::vector(3)", "e.collection_id = '" + collID.String() + "'"} {
				if !strings.Contains(q, want) {
					t.Errorf("the query lacks %q:\n%s", want, q)
				}
			}
		})
	}

	t.Run("the iterative-scan test field leaves it unset", func(t *testing.T) {
		p, fc := newPlugin(t)
		p.iterativeScanOff = true
		fc.addCollection("docs", 3)
		if _, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3]}`); err != nil {
			t.Fatal(err)
		}
		if n := countContaining(fc.execs, "hnsw.iterative_scan"); n != 0 {
			t.Errorf("iterative_scan was set with iterativeScanOff: %v", fc.execs)
		}
	})
}

func TestAStoredDimensionErrorAtQueryTimeIsTheConflictRefusal(t *testing.T) {
	run := func(t *testing.T, e error) (*Plugin, error) {
		t.Helper()
		p, fc := newPlugin(t)
		fc.addCollection("docs", 4)
		fc.onQuery = func(q string, _ []driver.NamedValue) (*fakeRows, error, bool) {
			if sqlMatch(q, "<=>") {
				return nil, e, true
			}
			return nil, nil, false
		}
		_, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3,4]}`)
		return p, err
	}
	p, err := run(t, &pq.Error{Code: "22000", Message: "expected 4 dimensions, not 3"})
	if err == nil || !strings.Contains(err.Error(), "holds a stored embedding whose length is not") {
		t.Fatalf("err = %v, want the readable collection refusal", err)
	}
	if _, recorded := p.conflictFor("docs"); recorded {
		t.Error("a per-tenant row was recorded as a collection-wide conflict: every tenant would be denied until restart")
	}
	_, err = run(t, &pq.Error{Code: "22000", Message: "NaN not allowed in vector"})
	if err == nil || strings.Contains(err.Error(), "holds a stored embedding") || !strings.Contains(err.Error(), "NaN not allowed") {
		t.Errorf("err = %v, want the raw error: 22000 alone is not a dimension mismatch", err)
	}
}

func TestAWrongLengthEmbeddingIsRefused(t *testing.T) {
	p, fc := newPlugin(t)
	fc.addCollection("docs", 4)
	_, err := p.upsert(tenantCtx(), `{"collection":"docs","external_id":"a","embedding":[1,2,3]}`)
	if err == nil || !strings.Contains(err.Error(), `collection "docs" stores 4-dimensional embeddings; this embedding has 3`) {
		t.Errorf("upsert err = %v", err)
	}
	_, err = p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3,4,5]}`)
	if err == nil || !strings.Contains(err.Error(), `collection "docs" stores 4-dimensional embeddings; this query_vector has 5`) {
		t.Errorf("search err = %v", err)
	}
	if n := countContaining(statements(fc), "INSERT INTO pgvector_embeddings"); n != 0 {
		t.Errorf("%d writes ran for a refused embedding", n)
	}
}

func TestTopKAbove1000IsRefused(t *testing.T) {
	p, fc := newPlugin(t)
	fc.addCollection("docs", 3)
	_, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3],"top_k":1001}`)
	if err == nil || !strings.Contains(err.Error(), "top_k 1001 is above the maximum of 1000") {
		t.Fatalf("err = %v", err)
	}
	if got := statements(fc); len(got) != 0 {
		t.Errorf("statements ran: %v", got)
	}
	if _, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3],"top_k":1000}`); err != nil {
		t.Errorf("top_k 1000 refused: %v", err)
	}
}

func TestAConfiguredDimensionThatDiffersFromTheStoredOneRefusesOnlyThatCollection(t *testing.T) {
	db, fc := fakeDB(t)
	fc.addCollection("docs", 4)
	fc.addCollection("other", 3)
	p := &Plugin{}
	cfg := `{"collections":[{"name":"docs","dimensions":8},{"name":"other","dimensions":3}]}`
	if err := p.Init(context.Background(), &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Config: []byte(cfg)}); err != nil {
		t.Fatalf("Init must not fail on a conflict: %v", err)
	}
	if p.indexesDone != nil {
		<-p.indexesDone
	}
	_, err := p.search(tenantCtx(), `{"collection":"docs","query_vector":[1,2,3,4]}`)
	if err == nil || !strings.Contains(err.Error(), "says 8 dimensions") || !strings.Contains(err.Error(), "has 4") {
		t.Errorf("err = %v, want both values named", err)
	}
	if _, err := p.search(tenantCtx(), `{"collection":"other","query_vector":[1,2,3]}`); err != nil {
		t.Errorf("an unrelated collection was refused: %v", err)
	}
}

func TestInitRefusesAnInvalidConfig(t *testing.T) {
	for name, cfg := range map[string]string{
		"dimensions 0":          `{"dimensions":0}`,
		"dimensions 16001":      `{"dimensions":16001}`,
		"unnamed collection":    `{"collections":[{"dimensions":3}]}`,
		"duplicate collection":  `{"default_collection":"a","collections":[{"name":"a"}]}`,
		"collection dimensions": `{"collections":[{"name":"a","dimensions":-1}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			db, _ := fakeDB(t)
			p := &Plugin{}
			err := p.Init(context.Background(), &plugin.Environment{DB: &engine.SQLDBAdapter{DB: db}, Config: []byte(cfg)})
			if err == nil || !strings.Contains(err.Error(), "invalid config") {
				t.Errorf("err = %v, want an invalid-config error", err)
			}
		})
	}
}

func TestExtAtLeastComparesNumerically(t *testing.T) {
	for _, c := range []struct {
		have, want string
		ok         bool
	}{
		{"0.8.0", "0.8.0", true}, {"0.10.0", "0.8.0", true}, {"0.7.4", "0.8.0", false},
		{"1.0", "0.8.0", true}, {"0.8", "0.8.0", true}, {"0.8.0-dev", "0.8.0", true},
		{"", "0.8.0", false}, {"garbage", "0.5.0", false},
	} {
		if got := extAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("extAtLeast(%q, %q) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

func TestEveryMigrationIsExtensionFree(t *testing.T) {
	for _, m := range (&Plugin{}).Migrations() {
		for _, sql := range []string{m.Up, m.Down} {
			low := strings.ToLower(sql)
			if strings.Contains(low, "vector(") || strings.Contains(low, "extension") {
				t.Errorf("migration %d names the vector type or an extension, which is the fatal statement on a PostgreSQL without it:\n%s", m.Version, sql)
			}
		}
		if m.DialectSpecific == "" {
			t.Errorf("migration %d carries no DialectSpecific reason", m.Version)
		}
	}
}

// A write whose COMMIT is refused must not be reported as done: the workflow
// records a returned result as the call's outcome and does not retry it.
// Query on a tenant-scoped adapter commits when its rows run out and drops the
// commit's error, so upsert_batch holds the transaction itself.
func TestUpsertBatchReportsACommitThatFailed(t *testing.T) {
	p, fc := newPlugin(t)
	fc.addCollection("docs", 3)
	id := uuid.New()
	fc.onQuery = func(q string, _ []driver.NamedValue) (*fakeRows, error, bool) {
		if !sqlMatch(q, "INSERT INTO pgvector_embeddings") {
			return nil, nil, false
		}
		return &fakeRows{cols: []string{"id", "external_id"}, data: [][]driver.Value{{id.String(), "a"}}}, nil, true
	}
	in := `{"collection":"docs","items":[{"external_id":"a","content":"A","embedding":[1,2,3]}]}`

	if _, err := p.upsertBatch(tenantCtx(), in); err != nil {
		t.Fatalf("control: with a COMMIT that succeeds, err = %v", err)
	}

	fc.mu.Lock()
	fc.commitErr = errors.New("driver: bad connection")
	fc.mu.Unlock()
	out, err := p.upsertBatch(tenantCtx(), in)
	if err == nil || !strings.Contains(err.Error(), "bad connection") {
		t.Fatalf("out = %q, err = %v, want the failed COMMIT returned and no ids", out, err)
	}
}
