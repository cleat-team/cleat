package pgvector

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#3890, on a real PostgreSQL.
//
// TestPluginMigrationsWithoutTheVectorExtension runs on CI's plain
// postgres:16.14 and is the degradation path: both migrations apply, Init
// succeeds, the vector calls refuse readably and the rest works.
//
// TestPgvectorWithTheVectorExtension needs a server that has the extension
// available (the pgvector/pgvector image). CI has none, so it SKIPS there, and
// the skip is declared in scripts/skip-ledger.d/. That makes these subtests
// LOCAL EVIDENCE: the PR says which image they ran on and CI does not repeat
// them.
//
// Both skip only when no PostgreSQL is configured (ScratchDatabase) or when the
// extension's availability is not what the test needs, and fail when a
// configured server is unreachable.

const pgSchema = "public"

func pgPlugin(t *testing.T, db *sql.DB, cfg string) (*Plugin, context.Context) {
	t.Helper()
	ctx := context.Background()
	p := &Plugin{}
	if err := plugin.RunMigrations(ctx, db, plugin.DialectPostgres, nil,
		[]*plugin.LoadedPlugin{{Plugin: p, Healthy: true}}, plugin.WithSchema(pgSchema)); err != nil {
		t.Fatalf("pgvector migrations: %v", err)
	}
	return initPlugin(t, p, db, cfg), ctx
}

// initPlugin runs Init on p over db. A second call on a fresh Plugin is a restart.
func initPlugin(t *testing.T, p *Plugin, db *sql.DB, cfg string) *Plugin {
	t.Helper()
	env := &plugin.Environment{
		DB:      &engine.SQLDBAdapter{DB: db, Dialect: plugin.DialectPostgres},
		Dialect: plugin.DialectPostgres,
		Config:  []byte(cfg),
	}
	if err := p.Init(context.Background(), env); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return p
}

func waitIndexes(t *testing.T, p *Plugin) {
	t.Helper()
	if p.indexesDone == nil {
		t.Fatal("no index build was started")
	}
	select {
	case <-p.indexesDone:
	case <-time.After(5 * time.Minute):
		t.Fatal("the index build did not finish in 5 minutes")
	}
}

// tenantCtxFor is the context a host call carries: the call context the plugin
// reads AND the tenant the database adapter scopes its transaction to.
func tenantCtxFor(tenant uuid.UUID) context.Context {
	ctx := auth.WithTenantID(context.Background(), tenant)
	return plugin.WithCallContext(ctx, &plugin.CallContext{TenantID: tenant.String(), WorkflowID: "w"})
}

func mustScalar[T any](t *testing.T, db *sql.DB, q string, args ...any) T {
	t.Helper()
	var v T
	if err := db.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	return v
}

func extensionAvailability(t *testing.T, db *sql.DB) (installed, available bool) {
	t.Helper()
	installed = mustScalar[int](t, db, `SELECT count(*) FROM pg_extension WHERE extname = 'vector'`) > 0
	available = mustScalar[int](t, db, `SELECT count(*) FROM pg_available_extensions WHERE name = 'vector'`) > 0
	return
}

func TestPluginMigrationsWithoutTheVectorExtension(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "pgvector")
	if installed, available := extensionAvailability(t, db); installed || available {
		t.Skipf("the vector extension is installed=%v available=%v here; this test is the path without it", installed, available)
	}
	p, _ := pgPlugin(t, db, `{"collections":[{"name":"docs","dimensions":3}]}`)
	if p.indexesDone != nil {
		t.Error("an index build was started without the extension")
	}
	if n := mustScalar[int](t, db, `SELECT count(*) FROM pg_extension WHERE extname = 'vector'`); n != 0 {
		t.Fatalf("the extension appeared: %d", n)
	}
	if got := mustScalar[string](t, db, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute
		WHERE attrelid = 'pgvector_embeddings'::regclass AND attname = 'embedding'`); got != "real[]" {
		t.Errorf("the embedding column is %q, want real[]", got)
	}

	tenant := tenantID()
	ctx := tenantCtxFor(tenant)
	_, err := p.search(ctx, `{"collection":"docs","query_vector":[1,2,3]}`)
	if err == nil || !strings.Contains(err.Error(), `"vector" extension`) || !strings.Contains(err.Error(), "CREATE EXTENSION vector") {
		t.Errorf("vector search err = %v, want the readable refusal", err)
	}
	if _, err := p.upsert(ctx, `{"collection":"docs","external_id":"a","embedding":[1,2,3]}`); err == nil {
		t.Error("an embedding write was accepted without the extension")
	}
	if _, err := p.upsert(ctx, `{"collection":"docs","external_id":"a","content":"hello","metadata":{"k":"v"}}`); err != nil {
		t.Errorf("upsert without an embedding: %v", err)
	}
	out, err := p.search(ctx, `{"collection":"docs","filter":{"k":"v"}}`)
	if err != nil || !strings.Contains(out, `"external_id":"a"`) {
		t.Errorf("search without a query vector = %q, %v", out, err)
	}
	if out, err := p.delete(ctx, `{"collection":"docs","external_id":"a"}`); err != nil || !strings.Contains(out, `"deleted":1`) {
		t.Errorf("delete = %q, %v", out, err)
	}
}

func TestPgvectorWithTheVectorExtension(t *testing.T) {
	base := testutil.ScratchDatabase(t, testutil.DialectPostgres, "pgvector")
	if _, available := extensionAvailability(t, base); !available {
		t.Skip("the vector extension is not available on this PostgreSQL (CI's plain image); these subtests are local evidence on the pgvector image")
	}
	version := mustScalar[string](t, base, `SELECT default_version FROM pg_available_extensions WHERE name = 'vector'`)
	t.Logf("pgvector extension default_version = %s; server %s", version,
		mustScalar[string](t, base, `SHOW server_version`))

	// All of these share one database and keep to their own collection names.
	p, _ := pgPlugin(t, base, `{"collections":[{"name":"docs","dimensions":4},{"name":"wide","dimensions":2001},{"name":"empty","dimensions":3},{"name":"other","dimensions":3}]}`)
	waitIndexes(t, p)
	collID := func(name string) uuid.UUID {
		return mustScalar[uuid.UUID](t, base, `SELECT id FROM pgvector_collections WHERE name = $1`, name)
	}
	tenantA := tenantID()
	tenantB := uuid.MustParse("00000000-0000-0000-0000-000000000002")

	t.Run("HNSWIndexIsCreatedPerCollection", func(t *testing.T) {
		name := indexName(collID("docs"))
		def := mustScalar[string](t, base, `SELECT indexdef FROM pg_indexes WHERE indexname = $1`, name)
		for _, want := range []string{"USING hnsw", "vector_cosine_ops", "vector(4)", "WHERE (collection_id = '" + collID("docs").String() + "'"} {
			if !strings.Contains(def, want) {
				t.Errorf("index definition lacks %q:\n%s", want, def)
			}
		}
		if !mustScalar[bool](t, base, `SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass`, name) {
			t.Error("the index is invalid")
		}
		if n := mustScalar[int](t, base, `SELECT count(*) FROM pg_indexes WHERE indexname = $1`, indexName(collID("wide"))); n != 0 {
			t.Errorf("an HNSW index was attempted for 2001 dimensions (the limit is 2000): %d", n)
		}
	})

	t.Run("TheIndexRefusesAWrongDimensionRowAtTheDatabase", func(t *testing.T) {
		_, err := base.Exec(`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, embedding)
			VALUES ($1, $2, 'bad3', '{1,2,3}')`, tenantA, collID("docs"))
		if err == nil || !strings.Contains(err.Error(), "expected 4 dimensions, not 3") {
			t.Fatalf("err = %v, want the index to refuse a 3-element row in a 4-dimension collection", err)
		}
	})

	t.Run("SearchRanksByCosineWithTheIndex", func(t *testing.T) {
		ctx := tenantCtxFor(tenantA)
		for _, in := range []string{
			`{"collection":"docs","external_id":"a","content":"A","embedding":[1,0,0,0]}`,
			`{"collection":"docs","external_id":"b","content":"B","embedding":[0.9,0.1,0,0]}`,
			`{"collection":"docs","external_id":"c","content":"C","embedding":[0,1,0,0]}`,
			`{"collection":"docs","external_id":"none","content":"no embedding"}`,
		} {
			if _, err := p.upsert(ctx, in); err != nil {
				t.Fatal(err)
			}
		}
		out, err := p.search(ctx, `{"collection":"docs","query_vector":[1,0,0,0],"top_k":10}`)
		if err != nil {
			t.Fatal(err)
		}
		var got searchOutput
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, r := range got.Results {
			order = append(order, r.ExternalID)
		}
		if fmt.Sprint(order) != "[a b c]" {
			t.Errorf("order = %v, want [a b c]; the NULL-embedding row must be absent", order)
		}
		if s := got.Results[0].Score; s < 0.999 || s > 1.001 {
			t.Errorf("the identical vector scored %v, want 1", s)
		}
		if s := got.Results[2].Score; s < -0.001 || s > 0.001 {
			t.Errorf("the orthogonal vector scored %v, want 0", s)
		}

		// The same query shape names the HNSW index once a scan of this size is not cheaper.
		conn, err := base.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(context.Background(), `SET enable_seqscan = off`); err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		rows, err := conn.QueryContext(context.Background(), fmt.Sprintf(`EXPLAIN SELECT id FROM pgvector_embeddings e
			WHERE e.collection_id = '%s' AND e.embedding IS NOT NULL
			ORDER BY (e.embedding::vector(4)) <=> $1::vector(4) LIMIT 3`, collID("docs")), "[1,0,0,0]")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			_ = rows.Scan(&line)
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if !strings.Contains(plan.String(), indexName(collID("docs"))) {
			t.Errorf("the plan does not use the per-collection index:\n%s", plan.String())
		}
	})

	t.Run("AStoredRowOfAnotherLengthIsRefusedAtQueryTime", func(t *testing.T) {
		// "empty" has an index too, so drop it: this is the no-valid-index path.
		if _, err := base.Exec(`DROP INDEX ` + indexName(collID("empty"))); err != nil {
			t.Fatal(err)
		}
		if _, err := base.Exec(`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, embedding)
			VALUES ($1, $2, 'short', '{1,2}')`, tenantB, collID("empty")); err != nil {
			t.Fatal(err)
		}
		_, err := p.search(tenantCtxFor(tenantB), `{"collection":"empty","query_vector":[1,2,3]}`)
		if err == nil || !strings.Contains(err.Error(), "holds a stored embedding whose length is not") {
			t.Fatalf("err = %v, want the readable refusal, not pgvector's raw one", err)
		}
		if _, recorded := p.conflictFor("empty"); recorded {
			t.Error("a per-tenant row was recorded against the whole collection")
		}
		// Another tenant, which has no such row, still searches it.
		if _, err := p.search(tenantCtxFor(tenantA), `{"collection":"empty","query_vector":[1,2,3]}`); err != nil {
			t.Errorf("another tenant was denied the collection: %v", err)
		}
	})

	t.Run("AConfiguredDimensionThatDiffersIsRefused", func(t *testing.T) {
		restarted := initPlugin(t, &Plugin{}, base, `{"collections":[{"name":"docs","dimensions":8},{"name":"other","dimensions":3}]}`)
		waitIndexes(t, restarted)
		_, err := restarted.search(tenantCtxFor(tenantA), `{"collection":"docs","query_vector":[1,0,0,0]}`)
		if err == nil || !strings.Contains(err.Error(), "says 8 dimensions") || !strings.Contains(err.Error(), "has 4") {
			t.Errorf("err = %v, want both 4 and 8 named", err)
		}
		if _, err := restarted.search(tenantCtxFor(tenantA), `{"collection":"other","query_vector":[1,2,3]}`); err != nil {
			t.Errorf("another collection was refused with it: %v", err)
		}
	})

	t.Run("StoredRowsThatConflictRefuseTheCollection", func(t *testing.T) {
		id := uuid.New()
		if _, err := base.Exec(`INSERT INTO pgvector_collections (id, name, dimensions) VALUES ($1, 'mixed', 4)`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := base.Exec(`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, embedding)
			VALUES ($1, $2, 'ok', '{1,2,3,4}'), ($1, $2, 'bad', '{1,2,3}')`, tenantA, id); err != nil {
			t.Fatal(err)
		}
		restarted := initPlugin(t, &Plugin{}, base, `{"collections":[{"name":"mixed","dimensions":4}]}`)
		waitIndexes(t, restarted)
		_, err := restarted.search(tenantCtxFor(tenantA), `{"collection":"mixed","query_vector":[1,2,3,4]}`)
		if err == nil || !strings.Contains(err.Error(), "stored rows do not all have 4 dimensions") {
			t.Errorf("err = %v, want the collection refused for its stored rows", err)
		}
		if n := mustScalar[int](t, base, `SELECT count(*) FROM pg_indexes WHERE indexname = $1`, indexName(id)); n != 0 {
			t.Errorf("a failed build left %d (invalid) index behind", n)
		}
		// delete is the repair path and is not refused.
		if out, err := restarted.delete(tenantCtxFor(tenantA), `{"collection":"mixed","external_id":"bad"}`); err != nil || !strings.Contains(out, `"deleted":1`) {
			t.Errorf("delete on a conflicted collection = %q, %v", out, err)
		}
	})

	t.Run("UpsertBatchIsOneStatementAndKeepsOrder", func(t *testing.T) {
		ctx := tenantCtxFor(tenantA)
		build := func(n int, suffix string, withEmbedding bool) string {
			items := make([]map[string]any, n)
			for i := range items {
				it := map[string]any{"external_id": fmt.Sprintf("b%04d", i), "content": fmt.Sprintf("chunk %d%s", i, suffix)}
				if withEmbedding {
					it["embedding"] = []float64{float64(i%7) + 1, float64(i % 5), 1, 0}
				}
				items[i] = it
			}
			in, _ := json.Marshal(map[string]any{"collection": "docs", "items": items})
			return string(in)
		}
		out, err := p.upsertBatch(ctx, build(1000, "", true))
		if err != nil {
			t.Fatalf("1000 items (4001 bind parameters): %v", err)
		}
		var res upsertBatchOutput
		if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.IDs) != 1000 {
			t.Fatalf("ids = %d, err %v", len(res.IDs), err)
		}
		for _, i := range []int{0, 1, 499, 999} {
			ext := mustScalar[string](t, base, `SELECT external_id FROM pgvector_embeddings WHERE id = $1`, res.IDs[i])
			if want := fmt.Sprintf("b%04d", i); ext != want {
				t.Errorf("ids[%d] belongs to %s, want %s", i, ext, want)
			}
		}
		// Re-batch without embeddings: contents update, stored embeddings survive, ids are stable.
		out2, err := p.upsertBatch(ctx, build(1000, " v2", false))
		if err != nil {
			t.Fatal(err)
		}
		var res2 upsertBatchOutput
		_ = json.Unmarshal([]byte(out2), &res2)
		if fmt.Sprint(res.IDs) != fmt.Sprint(res2.IDs) {
			t.Error("a second batch for the same external ids returned different ids")
		}
		if n := mustScalar[int](t, base, `SELECT count(*) FROM pgvector_embeddings WHERE collection_id = $1 AND external_id LIKE 'b%' AND content LIKE '% v2' AND embedding IS NOT NULL`, collID("docs")); n != 1000 {
			t.Errorf("%d of 1000 rows updated with their embedding kept", n)
		}
	})

	t.Run("AnOldV1DatabaseIsConvertedByV2", anOldV1DatabaseIsConvertedByV2)
	// hnsw.iterative_scan arrived in 0.8.0; before it there is nothing to measure,
	// and registering the subtest only where it applies keeps a skip out of the
	// ledger for an older image.
	if extAtLeast(version, iterativeScanVersion) {
		t.Run("ASmallTenantGetsTopKUnderRLS", aSmallTenantGetsTopKUnderRLS)
	} else {
		t.Logf("ASmallTenantGetsTopKUnderRLS not run: pgvector %s has no hnsw.iterative_scan (0.8.0)", version)
	}

	t.Run("AnEmbeddingOfTheWrongLengthIsRefusedByTheServerEvenIfTheGoCheckWereSkipped", func(t *testing.T) {
		// The Go check is the first line; the index is the second. Insert past the Go check.
		_, err := base.Exec(`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, embedding)
			VALUES ($1, $2, 'direct', '{1}')`, tenantA, collID("docs"))
		if err == nil {
			t.Error("the database accepted a 1-element row in a 4-dimension collection")
		}
	})
}

// anOldV1DatabaseIsConvertedByV2 runs as a subtest of
// TestPgvectorWithTheVectorExtension, on a database of its own.
func anOldV1DatabaseIsConvertedByV2(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "pgvector")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		t.Fatal(err)
	}
	// The old binary's runner applied version 1 as it was: a vector(1536) column.
	old := &oldV1Plugin{}
	if err := plugin.RunMigrations(ctx, db, plugin.DialectPostgres, nil,
		[]*plugin.LoadedPlugin{{Plugin: old, Healthy: true}}, plugin.WithSchema(pgSchema)); err != nil {
		t.Fatalf("old version 1: %v", err)
	}
	for _, q := range []string{
		`INSERT INTO pgvector_collections (name, dimensions) VALUES ('old', 1536), ('zero', 0)`,
		`INSERT INTO pgvector_embeddings (tenant_id, collection_id, external_id, content, embedding)
			SELECT '00000000-0000-0000-0000-000000000001', id, 'row', 'kept', array_fill(0.5::real, ARRAY[1536])::vector
			FROM pgvector_collections WHERE name = 'old'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	p, _ := pgPlugin(t, db, `{"collections":[{"name":"old","dimensions":1536}]}`)
	waitIndexes(t, p)

	if got := mustScalar[string](t, db, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute
		WHERE attrelid = 'pgvector_embeddings'::regclass AND attname = 'embedding'`); got != "real[]" {
		t.Errorf("the embedding column is %q after v2, want real[]", got)
	}
	if n := mustScalar[int](t, db, `SELECT array_length(embedding, 1) FROM pgvector_embeddings WHERE external_id = 'row'`); n != 1536 {
		t.Errorf("the converted row holds %d elements, want its 1536", n)
	}
	if mustScalar[bool](t, db, `SELECT convalidated FROM pg_constraint WHERE conname = 'pgvector_collections_dimensions_range'`) {
		t.Error("the range CHECK was validated against an old row with dimensions = 0; it must be NOT VALID")
	}

	// The 1536-dimension collection is indexed and searchable.
	oldID := mustScalar[uuid.UUID](t, db, `SELECT id FROM pgvector_collections WHERE name = 'old'`)
	if !mustScalar[bool](t, db, `SELECT indisvalid FROM pg_index WHERE indexrelid = $1::regclass`, indexName(oldID)) {
		t.Error("the converted collection's index is invalid")
	}
	q := make([]float64, 1536)
	for i := range q {
		q[i] = 0.5
	}
	qj, _ := json.Marshal(map[string]any{"collection": "old", "query_vector": q})
	if out, err := p.search(tenantCtxFor(tenantID()), string(qj)); err != nil || !strings.Contains(out, `"external_id":"row"`) {
		t.Errorf("search on the converted collection = %.80q, %v", out, err)
	}

	// The 0-dimension collection is not configured, so Init never saw it: no index, and every call refused.
	zeroID := mustScalar[uuid.UUID](t, db, `SELECT id FROM pgvector_collections WHERE name = 'zero'`)
	if n := mustScalar[int](t, db, `SELECT count(*) FROM pg_indexes WHERE indexname = $1`, indexName(zeroID)); n != 0 {
		t.Errorf("an index was built for a collection of 0 dimensions")
	}
	_, err := p.search(tenantCtxFor(tenantID()), `{"collection":"zero","query_vector":[1]}`)
	if err == nil || !strings.Contains(err.Error(), "stored dimensions are 0") {
		t.Errorf("err = %v, want the out-of-range refusal before any cast", err)
	}
}

// oldV1Plugin is pgvector as it was before cleat#3890: the same tables and the
// same policy, with `embedding vector(1536)`. Its name is the real plugin's, so
// the runner's record of version 1 is the one a custom binary would have left.
type oldV1Plugin struct{ Plugin }

func (*oldV1Plugin) Migrations() []plugin.Migration {
	m := (&Plugin{}).Migrations()[0]
	m.Up = strings.Replace(m.Up, "embedding       REAL[],", "embedding       vector(1536),", 1)
	return []plugin.Migration{m}
}

// nearRows is how many rows the large tenant holds in the small-tenant test.
// The committed value is cell C1 of cleat#3890's measurement; the PR records the
// larger cell that was run once and not committed.
const nearRows = 5000

// The small tenant holds smallRows rows and asks for wantRows. wantRows is below
// smallRows on purpose: HNSW does not guarantee that every row is reachable (in a
// 5005-row graph of 64-dimension random vectors, an unfiltered iterative scan
// reached 4985), so asking for all of them would make this test flaky for a
// reason that is not the code's.
const (
	smallRows = 5
	wantRows  = 3
)

// aSmallTenantGetsTopKUnderRLS is item 3 of cleat#3890: one HNSW index serves
// every tenant, row-level security discards other tenants' rows AFTER the index
// returns its candidates, and so a tenant with 5 rows among 5000 of another's
// would get nothing back. hnsw.iterative_scan is what makes the index keep
// scanning until LIMIT rows survive.
//
// The tenant is the one RLS applies to: a non-superuser, non-owner role, since
// a superuser bypasses the policy and would measure nothing.
func aSmallTenantGetsTopKUnderRLS(t *testing.T) {
	su := testutil.ScratchDatabase(t, testutil.DialectPostgres, "pgvector")
	// The planner must be able to choose the HNSW index: on a table this small a
	// sequential scan is cheaper, and a sequential scan returns the right rows
	// whatever the settings are, which would make this measure nothing.
	dbName := mustScalar[string](t, su, `SELECT current_database()`)
	mustExec(t, su, `ALTER DATABASE `+dbName+` SET enable_seqscan = off`)

	const dims = 32
	p, _ := pgPlugin(t, su, `{"collections":[{"name":"skew","dimensions":32}]}`)
	waitIndexes(t, p)

	rls := testutil.OpenPostgresRLSTestDB(t, su)
	t.Cleanup(func() { rls.Close() })
	for _, g := range []string{
		`GRANT USAGE ON SCHEMA public TO ` + testutil.PostgresRLSTestRole,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON pgvector_embeddings, pgvector_collections TO ` + testutil.PostgresRLSTestRole,
	} {
		mustExec(t, su, g)
	}
	pr := &Plugin{db: &engine.SQLDBAdapter{DB: rls, Dialect: plugin.DialectPostgres}, vec: p.vec}

	big := uuid.MustParse("00000000-0000-0000-0000-0000000000a1")
	small := uuid.MustParse("00000000-0000-0000-0000-0000000000b2")
	load := func(tenant uuid.UUID, n int, vec func(i int) []float64) {
		t.Helper()
		for start := 0; start < n; start += 1000 {
			end := start + 1000
			if end > n {
				end = n
			}
			items := make([]map[string]any, 0, end-start)
			for i := start; i < end; i++ {
				items = append(items, map[string]any{"external_id": fmt.Sprintf("r%06d", i), "embedding": vec(i)})
			}
			in, _ := json.Marshal(map[string]any{"collection": "skew", "items": items})
			if _, err := pr.upsertBatch(tenantCtxFor(tenant), string(in)); err != nil {
				t.Fatalf("loading %d rows: %v", n, err)
			}
		}
	}
	// Both tenants' rows are drawn from one distribution, so the index's nearest
	// 40 to any query hold about 40 of the big tenant's rows for every one of the
	// small tenant's. (Two shapes were tried first and are not fair tests: rows
	// pointing the OPPOSITE way, and a tight cluster with the small tenant just
	// outside it. HNSW prunes neighbour links to far points, so those rows are
	// unreachable from the entry point and no setting finds them.)
	rng := rand.New(rand.NewSource(20261230))
	randomVec := func(int) []float64 {
		v := make([]float64, dims)
		for i := range v {
			v[i] = rng.Float64() - 0.5
		}
		return v
	}
	load(big, nearRows, randomVec)
	load(small, smallRows, randomVec)
	mustExec(t, su, `ANALYZE pgvector_embeddings`)

	qj, _ := json.Marshal(map[string]any{"collection": "skew", "query_vector": randomVec(0), "top_k": wantRows})
	count := func(p *Plugin) int {
		t.Helper()
		out, err := p.search(tenantCtxFor(small), string(qj))
		if err != nil {
			t.Fatal(err)
		}
		var res searchOutput
		_ = json.Unmarshal([]byte(out), &res)
		return len(res.Results)
	}

	// The plan the planner chooses for the small tenant, through RLS, on the
	// shipped indexes with seqscan allowed again: recorded, not asserted.
	func() {
		tx, err := rls.Begin()
		if err != nil {
			return
		}
		defer tx.Rollback()
		_, _ = tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, small.String())
		_, _ = tx.Exec(`SET LOCAL enable_seqscan = on`)
		id := mustScalar[uuid.UUID](t, su, `SELECT id FROM pgvector_collections WHERE name = 'skew'`)
		rows, err := tx.Query(fmt.Sprintf(`EXPLAIN SELECT e.id FROM pgvector_embeddings e
			WHERE e.tenant_id = '%s' AND e.collection_id = '%s' AND e.embedding IS NOT NULL
			ORDER BY (e.embedding::vector(%d)) <=> '[%s]'::vector(%d) LIMIT 5`, small, id, dims, strings.TrimSuffix(strings.Repeat("0.1,", dims), ","), dims))
		if err != nil {
			t.Logf("natural plan: %v", err)
			return
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var l string
			_ = rows.Scan(&l)
			plan = append(plan, l)
		}
		t.Logf("natural plan for the small tenant (%d vs 5 rows):\n%s", nearRows, strings.Join(plan, "\n"))
	}()

	// Only the HNSW index can serve the tenant's query from here on, so the
	// planner has no exact path that would return the rows whatever the settings.
	for _, q := range []string{
		`DROP INDEX idx_pgvector_embeddings_tenant_collection`,
		`DROP INDEX idx_pgvector_embeddings_external_id`,
		`ALTER TABLE pgvector_embeddings DROP CONSTRAINT pgvector_embeddings_tenant_id_collection_id_external_id_key`,
	} {
		mustExec(t, su, q)
	}

	t.Run("IterativeScanIsWhatReturnsTopK", func(t *testing.T) {
		// Known-positive first: without the setting the index returns its
		// ef_search nearest candidates, all of them the big tenant's, and RLS
		// removes them. If this arm returns 5 the test is not measuring what it
		// says, and the arm below proves nothing.
		off := &Plugin{db: pr.db, vec: pr.vec, iterativeScanOff: true}
		offN := count(off)
		onN := count(pr)
		t.Logf("small tenant, top_k %d among %d other-tenant rows: iterative_scan off -> %d rows, on -> %d rows", wantRows, nearRows, offN, onN)
		if offN >= wantRows {
			t.Fatalf("with iterative_scan unset the small tenant already got %d rows: this arm cannot show the setting matters", offN)
		}
		if onN != wantRows {
			t.Errorf("with iterative_scan = strict_order the small tenant got %d rows, want %d", onN, wantRows)
		}
	})
	t.Run("ASmallTenantGetsItsRowsRankedFirstToLast", func(t *testing.T) {
		// strict_order: the five come back in distance order.
		out, err := pr.search(tenantCtxFor(small), string(qj))
		if err != nil {
			t.Fatal(err)
		}
		var res searchOutput
		_ = json.Unmarshal([]byte(out), &res)
		for i := 1; i < len(res.Results); i++ {
			if res.Results[i].Score > res.Results[i-1].Score {
				t.Errorf("results are not in descending score order: %v", res.Results)
			}
		}
	})
}
