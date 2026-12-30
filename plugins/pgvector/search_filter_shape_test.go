package pgvector

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#3889. These assert the SQL the plugin SENDS, on the branch that
// carries a vector operator, which the real-PostgreSQL test cannot run: that
// database has no pgvector extension (see search_applies_its_metadata_filter_test.go).
// Both branches build the metadata predicate from one place, so this is the
// same predicate the real-database test measures.
func TestSearchVectorBranchCarriesTheFilter(t *testing.T) {
	run := func(t *testing.T, filter string) (*fakeConnector, error) {
		t.Helper()
		db, fc := fakeDB(t)
		fc.addCollection("docs", 3)
		p := &Plugin{db: &engine.SQLDBAdapter{DB: db}}
		in := `{"collection":"docs","query_vector":[0.1,0.2,0.3]`
		if filter != "" {
			in += `,"filter":` + filter
		}
		in += `}`
		_, err := p.search(tenantCtx(), in)
		return fc, err
	}
	last := func(t *testing.T, fc *fakeConnector) (string, []any) {
		t.Helper()
		if len(fc.queries) == 0 {
			t.Fatal("no statement reached the database")
		}
		i := len(fc.queries) - 1
		var args []any
		for _, a := range fc.queryArgs[i] {
			args = append(args, a.Value)
		}
		return strings.Join(strings.Fields(fc.queries[i]), " "), args
	}

	t.Run("a filter adds a parameterised containment predicate", func(t *testing.T) {
		fc, err := run(t, `{"source":"a","n":12345678901234567890}`)
		if err != nil {
			t.Fatal(err)
		}
		q, args := last(t, fc)
		if !strings.Contains(q, "e.metadata @> $4::jsonb") {
			t.Errorf("the vector branch has no containment predicate:\n%s", q)
		}
		if !strings.Contains(q, "e.embedding <=>") {
			t.Errorf("this is not the vector branch:\n%s", q)
		}
		if len(args) != 4 {
			t.Fatalf("got %d args, want 4 (tenant, collection, limit, filter): %v", len(args), args)
		}
		if got, want := args[3], `{"source":"a","n":12345678901234567890}`; got != want {
			t.Errorf("filter arg = %#v, want the caller's own text %q (digits unchanged)", got, want)
		}
		if strings.Contains(q, "12345678901234567890") || strings.Contains(q, `"source"`) {
			t.Errorf("the filter value was interpolated into the SQL instead of bound:\n%s", q)
		}
	})

	for _, filter := range []string{"", `null`, `{}`} {
		t.Run("no filter applies nothing: "+filter, func(t *testing.T) {
			fc, err := run(t, filter)
			if err != nil {
				t.Fatal(err)
			}
			q, args := last(t, fc)
			if strings.Contains(q, "@>") || strings.Contains(q, "$4") {
				t.Errorf("an absent filter changed the statement:\n%s", q)
			}
			if len(args) != 3 {
				t.Errorf("got %d args, want the 3 it always had: %v", len(args), args)
			}
		})
	}

	for _, bad := range []string{`[1]`, `"x"`, `5`, `true`} {
		t.Run("a non-object is refused before any query: "+bad, func(t *testing.T) {
			fc, err := run(t, bad)
			if err == nil || !strings.Contains(err.Error(), "filter must be a JSON object") {
				t.Fatalf("err = %v, want the readable refusal", err)
			}
			if len(fc.queries) != 0 {
				t.Errorf("%d statements ran for a refused filter: %v", len(fc.queries), fc.queries)
			}
		})
	}

	t.Run("a non-object metadata on upsert is refused before any query", func(t *testing.T) {
		db, fc := fakeDB(t)
		fc.addCollection("docs", 3)
		p := &Plugin{db: &engine.SQLDBAdapter{DB: db}}
		in, _ := json.Marshal(map[string]any{"collection": "docs", "metadata": []int{1}})
		_, err := p.upsert(tenantCtx(), string(in))
		if err == nil || !strings.Contains(err.Error(), "metadata must be a JSON object") {
			t.Fatalf("err = %v, want the readable refusal", err)
		}
		if len(fc.queries) != 0 {
			t.Errorf("%d statements ran for refused metadata: %v", len(fc.queries), fc.queries)
		}
	})
}
