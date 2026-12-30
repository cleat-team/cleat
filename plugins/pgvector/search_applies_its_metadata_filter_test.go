package pgvector

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#3889: search accepted a `filter`, documented it, and ignored it, so a
// caller who asked for {"source":"a"} got every row in the collection.
//
// REAL POSTGRESQL, because the question is what `metadata @> $4::jsonb` MEANS
// (key presence, equality of 1 and 1.0, nested containment, digits a float64
// cannot hold), and a fake database answers only what its author told it.
//
// NO pgvector EXTENSION: the CI PostgreSQL is plain postgres:16.14, so the
// embedding column is left out and search runs with no query vector, which
// takes the branch with no vector operator. The vector branch builds its
// metadata predicate from the same place and has its own shape test
// (search_filter_shape_test.go).
//
// It skips only when no PostgreSQL is configured (testutil.ScratchDatabase),
// and fails when one is configured and unreachable.
func TestSearchAppliesItsMetadataFilter(t *testing.T) {
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "pgvector")
	mustExec(t, db, `
		CREATE TABLE pgvector_collections (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			name TEXT NOT NULL UNIQUE,
			dimensions INTEGER NOT NULL DEFAULT 1536
		)`)
	// v1's pgvector_embeddings less the embedding column and its extension type.
	mustExec(t, db, `
		CREATE TABLE pgvector_embeddings (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			tenant_id UUID NOT NULL,
			collection_id UUID NOT NULL REFERENCES pgvector_collections(id) ON DELETE CASCADE,
			external_id TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL DEFAULT '',
			metadata JSONB NOT NULL DEFAULT '{}',
			created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
			UNIQUE (tenant_id, collection_id, external_id)
		)`)
	mustExec(t, db, `INSERT INTO pgvector_collections (name) VALUES ('docs')`)

	p := &Plugin{db: &engine.SQLDBAdapter{DB: db, Dialect: plugin.DialectPostgres}}
	tenantA := tenantID()
	tenantB := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	ctxFor := func(tenant uuid.UUID) context.Context {
		return plugin.WithCallContext(context.Background(), &plugin.CallContext{TenantID: tenant.String(), WorkflowID: "w"})
	}

	upsert := func(t *testing.T, tenant uuid.UUID, ext, meta string) {
		t.Helper()
		in := fmt.Sprintf(`{"collection":"docs","external_id":%q,"content":%q,"metadata":%s}`, ext, ext, meta)
		if _, err := p.upsert(ctxFor(tenant), in); err != nil {
			t.Fatalf("upsert %s: %v", ext, err)
		}
	}
	// ids returns the external ids a search returned, sorted.
	search := func(t *testing.T, tenant uuid.UUID, filter string) []string {
		t.Helper()
		in := `{"collection":"docs","top_k":50`
		if filter != "" {
			in += `,"filter":` + filter
		}
		in += `}`
		out, err := p.search(ctxFor(tenant), in)
		if err != nil {
			t.Fatalf("search %s: %v", filter, err)
		}
		var res searchOutput
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range res.Results {
			ids = append(ids, r.ExternalID)
		}
		sort.Strings(ids)
		return ids
	}
	want := func(t *testing.T, got []string, exp ...string) {
		t.Helper()
		sort.Strings(exp)
		if strings.Join(got, ",") != strings.Join(exp, ",") {
			t.Errorf("got %v, want %v", got, exp)
		}
	}

	upsert(t, tenantA, "a-en", `{"source":"a","lang":"en"}`)
	upsert(t, tenantA, "a-fr", `{"source":"a","lang":"fr"}`)
	upsert(t, tenantA, "b-en", `{"source":"b","lang":"en"}`)
	upsert(t, tenantB, "b-tenant", `{"source":"a","lang":"en"}`)

	t.Run("matching", func(t *testing.T) {
		want(t, search(t, tenantA, `{"source":"a"}`), "a-en", "a-fr")
	})
	t.Run("non_matching", func(t *testing.T) {
		want(t, search(t, tenantA, `{"source":"zzz"}`))
	})
	t.Run("multi_key", func(t *testing.T) {
		want(t, search(t, tenantA, `{"source":"a","lang":"en"}`), "a-en")
	})
	t.Run("absent_null_and_empty", func(t *testing.T) {
		for _, f := range []string{"", `null`, `{}`} {
			want(t, search(t, tenantA, f), "a-en", "a-fr", "b-en")
		}
	})
	t.Run("tenant_scoping_unchanged", func(t *testing.T) {
		// B's row also matches {"source":"a"}; it must not appear for A, and A's
		// rows must not appear for B.
		want(t, search(t, tenantA, `{"source":"a"}`), "a-en", "a-fr")
		want(t, search(t, tenantB, `{"source":"a"}`), "b-tenant")
		want(t, search(t, tenantB, `{"source":"b"}`))
	})
	t.Run("large_integer", func(t *testing.T) {
		upsert(t, tenantA, "big", `{"n":12345678901234567890}`)
		upsert(t, tenantA, "near", `{"n":12345678901234567000}`)
		// A float64 round trip makes these two the same number; they are not.
		want(t, search(t, tenantA, `{"n":12345678901234567890}`), "big")
		want(t, search(t, tenantA, `{"n":12345678901234567000}`), "near")
	})
	t.Run("upsert_then_search_round_trip", func(t *testing.T) {
		upsert(t, tenantA, "rt", `{"rt":98765432109876543210}`)
		want(t, search(t, tenantA, `{"rt":98765432109876543210}`), "rt")
		var stored string
		if err := db.QueryRow(`SELECT metadata::text FROM pgvector_embeddings WHERE external_id = 'rt'`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(stored, "98765432109876543210") {
			t.Errorf("stored metadata %s does not keep the 20 digits", stored)
		}
	})
	t.Run("a_non_object_is_refused", func(t *testing.T) {
		for _, f := range []string{`[1]`, `"x"`} {
			in := `{"collection":"docs","filter":` + f + `}`
			if _, err := p.search(ctxFor(tenantA), in); err == nil || !strings.Contains(err.Error(), "filter must be a JSON object") {
				t.Errorf("search filter %s: err = %v, want the readable refusal", f, err)
			}
			in = `{"collection":"docs","external_id":"x","metadata":` + f + `}`
			if _, err := p.upsert(ctxFor(tenantA), in); err == nil || !strings.Contains(err.Error(), "metadata must be a JSON object") {
				t.Errorf("upsert metadata %s: err = %v, want the readable refusal", f, err)
			}
		}
	})
}

func mustExec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}
