package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#4547. An app with many subscribers per business owner finds one owner's webhooks with
// GET /webhooks?name_prefix=<owner>., and pages through them with limit and the X-Next-Cursor header.
//
// Every test runs on each configured dialect against a real store. Every name starts with a stem unique to
// the run, so rows left by another test, which MySQL's single default tenant can hold, are never matched.

type listedWebhook struct {
	ID        string    `json:"id"`
	Name      *string   `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// list sends GET /webhooks?query as tenant and returns the status, the rows (on 200), the X-Next-Cursor
// header and the raw body.
func (e *nameEnv) list(tenant uuid.UUID, query string) (int, []listedWebhook, string, []byte) {
	e.t.Helper()
	path := "/webhooks"
	if query != "" {
		path += "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, path, nil).WithContext(auth.WithTenantID(context.Background(), tenant))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var rows []listedWebhook
	if rec.Code == http.StatusOK {
		if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(&rows); err != nil {
			e.t.Fatalf("GET %s: decode %s: %v", path, rec.Body.Bytes(), err)
		}
	}
	return rec.Code, rows, rec.Header().Get(hdrWebhookNextCursor), rec.Body.Bytes()
}

// mustList is list for a request that must be a 200.
func (e *nameEnv) mustList(tenant uuid.UUID, query string) []listedWebhook {
	e.t.Helper()
	code, rows, _, body := e.list(tenant, query)
	if code != http.StatusOK {
		e.t.Fatalf("GET /webhooks?%s: %d %s", query, code, body)
	}
	return rows
}

// walk follows X-Next-Cursor from query until there is none, and returns each page.
func (e *nameEnv) walk(tenant uuid.UUID, query string) [][]listedWebhook {
	e.t.Helper()
	var pages [][]listedWebhook
	q := query
	for i := 0; i < 50; i++ {
		code, rows, next, body := e.list(tenant, q)
		if code != http.StatusOK {
			e.t.Fatalf("GET /webhooks?%s: %d %s", q, code, body)
		}
		pages = append(pages, rows)
		if next == "" {
			return pages
		}
		q = query + "&cursor=" + url.QueryEscape(next)
	}
	e.t.Fatalf("GET /webhooks?%s: still paging after 50 pages", query)
	return nil
}

// seedRow inserts a webhook with an explicit created_at, through the tenant-pinned adapter, so it passes the
// tenant policy. It creates no secret.
func (e *nameEnv) seedRow(tenant uuid.UUID, name string, createdAt time.Time) string {
	e.t.Helper()
	id := uuid.New()
	_, err := e.p.db.Exec(plugin.ForTenant(context.Background(), tenant), `
		INSERT INTO webhook_config (tenant_id, id, url, secret_configured, events, enabled, created_at, updated_at, name)
		VALUES ($1, $2, $3, false, $4, true, $5, $6, $7)`,
		tenant, id, nameTestURL, `[]`, createdAt, createdAt, name)
	if err != nil {
		e.t.Fatalf("seed %s: %v", name, err)
	}
	return id.String()
}

func names(rows []listedWebhook) []string {
	var out []string
	for _, r := range rows {
		if r.Name != nil {
			out = append(out, *r.Name)
		}
	}
	sort.Strings(out)
	return out
}

func sameNames(t *testing.T, what string, rows []listedWebhook, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := names(rows); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

// listEnv is the setup every test below shares: a plugin over a migrated schema, a fresh tenant where the
// dialect can have one, and a stem for this run's names. The returned function removes what it made; defer
// it AFTER be.Cleanup so it runs first.
func listEnv(t *testing.T, be testutil.PluginTestBackend, nTenants int) (e *nameEnv, tenants []uuid.UUID, run string, done func()) {
	t.Helper()
	e = newNameEnv(t, be)
	run = "lp" + uuid.NewString()[:8]
	if be.Dialect == testutil.DialectMySQL {
		// Single-tenant by constraint: the default tenant, which may hold other tests' rows.
		tn := uuid.MustParse(engine.DefaultTenantUUID)
		clear := e.clearPrefix(tn, run+".")
		return e, []uuid.UUID{tn}, run, clear
	}
	for i := 0; i < nTenants; i++ {
		tenants = append(tenants, uuid.New())
	}
	return e, tenants, run, e.seedTenants(tenants...)
}

func TestAWebhookListFiltersByNamePrefix(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			for _, n := range []string{".acme.1", ".acme.2", ".acmex.1", ".beta.1"} {
				e.mustCreate(tenant, ptr(run+n))
			}
			sameNames(t, "name_prefix=run.acme.", e.mustList(tenant, "name_prefix="+run+".acme."), run+".acme.1", run+".acme.2")
			sameNames(t, "name_prefix=run.acme", e.mustList(tenant, "name_prefix="+run+".acme"), run+".acme.1", run+".acme.2", run+".acmex.1")
			sameNames(t, "name_prefix=run", e.mustList(tenant, "name_prefix="+run), run+".acme.1", run+".acme.2", run+".acmex.1", run+".beta.1")
			sameNames(t, "a one-character prefix that matches these", e.mustList(tenant, "name_prefix="+run[:1]+"&name="+run+".beta.1"), run+".beta.1")
		})
	}
}

func TestANamePrefixMatchesAnUnderscoreLiterally(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			e.mustCreate(tenant, ptr(run+".a_b.1"))
			e.mustCreate(tenant, ptr(run+".axb.1"))
			// Known-positive in the same assertion: a_b.1 is there, so an empty answer cannot pass.
			sameNames(t, "name_prefix=run.a_b", e.mustList(tenant, "name_prefix="+run+".a_b"), run+".a_b.1")
			sameNames(t, "name_prefix=run.a", e.mustList(tenant, "name_prefix="+run+".a"), run+".a_b.1", run+".axb.1")
		})
	}
}

func TestAWebhookListRefusesABadNamePrefix(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, _, done := listEnv(t, be, 1)
			defer done()
			for label, q := range map[string]string{
				"empty":     "name_prefix=",
				"uppercase": "name_prefix=ACME",
				"percent":   "name_prefix=" + url.QueryEscape("acme%"),
				"129":       "name_prefix=" + strings.Repeat("a", 129),
			} {
				code, _, _, body := e.list(tn[0], q)
				var got struct{ Error string }
				_ = json.Unmarshal(body, &got)
				if code != http.StatusBadRequest || got.Error != webhookNamePrefixRule {
					t.Errorf("%s: status %d body %s, want 400 with the rule", label, code, body)
				}
			}
			// Known-positive: the longest allowed prefix is accepted.
			if code, _, _, body := e.list(tn[0], "name_prefix="+strings.Repeat("a", 128)); code != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
				t.Errorf("128 characters: status %d body %s, want 200 []", code, body)
			}
		})
	}
}

func TestNameAndNamePrefixBothApply(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			e.mustCreate(tenant, ptr(run+".acme.1"))
			e.mustCreate(tenant, ptr(run+".beta.1"))
			sameNames(t, "name and a matching prefix", e.mustList(tenant, "name="+run+".acme.1&name_prefix="+run+".acme"), run+".acme.1")
			sameNames(t, "name and a prefix it does not start with", e.mustList(tenant, "name="+run+".acme.1&name_prefix="+run+".beta"))
			code, _, _, body := e.list(tenant, "name=BAD&name_prefix="+run)
			if code != 400 || !strings.Contains(string(body), webhookNameRule) {
				t.Errorf("invalid name: %d %s, want 400 with the name rule", code, body)
			}
			code, _, _, body = e.list(tenant, "name="+run+".acme.1&name_prefix=BAD")
			if code != 400 || !strings.Contains(string(body), "name_prefix must be") {
				t.Errorf("invalid prefix: %d %s, want 400 with the prefix rule", code, body)
			}
		})
	}
}

func TestADeletedWebhookIsNotListedByPrefix(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			one := e.mustCreate(tenant, ptr(run+".del.1"))
			e.mustCreate(tenant, ptr(run+".del.2"))
			sameNames(t, "before the delete", e.mustList(tenant, "name_prefix="+run+".del."), run+".del.1", run+".del.2")
			if code, body := e.do(tenant, http.MethodDelete, "/webhooks/"+one.ID, nil); code/100 != 2 {
				t.Fatalf("delete: %d %s", code, body)
			}
			sameNames(t, "after the delete", e.mustList(tenant, "name_prefix="+run+".del."), run+".del.2")
		})
	}
}

func TestANamePrefixListIsScopedToTheTenant(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			if be.Dialect == testutil.DialectMySQL {
				t.Skip("MySQL is single-tenant by constraint (engine.DefaultTenantUUID, all zeros): a second tenant cannot be constructed")
			}
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 2)
			defer done()
			a, b := tn[0], tn[1]
			// Different names in the two tenants, so a leak shows by name.
			e.mustCreate(a, ptr(run+".acme.a1"))
			e.mustCreate(a, ptr(run+".acme.a2"))
			e.mustCreate(b, ptr(run+".acme.b1"))
			e.mustCreate(b, ptr(run+".acme.b2"))
			sameNames(t, "tenant B", e.mustList(b, "name_prefix="+run+".acme."), run+".acme.b1", run+".acme.b2")
			sameNames(t, "tenant A (known-positive)", e.mustList(a, "name_prefix="+run+".acme."), run+".acme.a1", run+".acme.a2")

			// A real cursor, end to end.
			q := "name_prefix=" + run + ".acme.&limit=1"
			code, first, cursor, body := e.list(a, q)
			if code != 200 || len(first) != 1 || cursor == "" {
				t.Fatalf("A's first page: %d %s cursor %q", code, body, cursor)
			}
			if code, _, _, body := e.list(b, q+"&cursor="+url.QueryEscape(cursor)); code != http.StatusBadRequest {
				t.Errorf("B with A's cursor: status %d %s, want 400", code, body)
			}
			code, second, _, body := e.list(a, q+"&cursor="+url.QueryEscape(cursor))
			if code != 200 || len(second) != 1 || second[0].ID == first[0].ID {
				t.Errorf("A with its own cursor: %d %s, want 200 with the other row", code, body)
			}
		})
	}
}

// 250 rows in groups of 30 equal created_at values, so the 100 and 200 boundaries fall inside a group, with
// 60 rows of another prefix interleaved by time, so the filter has something to hold against on every page.
func TestAWebhookListPagesEveryRowOnceAcrossEqualTimestamps(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			base := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
			pIDs := map[string]bool{}
			var groupOf = map[string]int{}
			for i := 0; i < 250; i++ {
				g := i / 30
				id := e.seedRow(tenant, fmt.Sprintf("%s.p.%03d", run, i), base.Add(time.Duration(g)*time.Minute))
				pIDs[id] = true
				groupOf[id] = g
			}
			// 9 groups: 8 gaps of 6, plus 6 before the first and 6 after the last.
			for i := 0; i < 60; i++ {
				gap := i / 6 // 0..9
				ts := base.Add(time.Duration(gap-1)*time.Minute + 30*time.Second)
				e.seedRow(tenant, fmt.Sprintf("%s.q.%03d", run, i), ts)
			}

			check := func(label string, pages [][]listedWebhook, wantPages []int) {
				t.Helper()
				if len(pages) != len(wantPages) {
					t.Fatalf("%s: %d pages, want %d", label, len(pages), len(wantPages))
				}
				seen := map[string]bool{}
				var prev *listedWebhook
				for i, pg := range pages {
					if len(pg) != wantPages[i] {
						t.Errorf("%s: page %d has %d rows, want %d", label, i+1, len(pg), wantPages[i])
					}
					for _, r := range pg {
						r := r
						if strings.HasPrefix(*r.Name, run+".q.") {
							t.Errorf("%s: page %d contains %s", label, i+1, *r.Name)
						}
						if seen[r.ID] {
							t.Errorf("%s: duplicate id %s", label, r.ID)
						}
						seen[r.ID] = true
						if prev != nil && r.CreatedAt.After(prev.CreatedAt) {
							t.Errorf("%s: created_at rose at %s", label, *r.Name)
						}
						prev = &r
					}
				}
				for id := range pIDs {
					if !seen[id] {
						t.Errorf("%s: missing id %s, got %d of %d", label, id, len(seen), len(pIDs))
						break
					}
				}
			}

			unpaged := e.mustList(tenant, "name_prefix="+run+".p.")
			if len(unpaged) != 250 {
				t.Fatalf("unpaged name_prefix list has %d rows, want 250", len(unpaged))
			}
			// (a)
			pages := e.walk(tenant, "name_prefix="+run+".p.&limit=100")
			check("(a) limit=100", pages, []int{100, 100, 50})
			var flat []listedWebhook
			for _, pg := range pages {
				flat = append(flat, pg...)
			}
			for i := range flat {
				if flat[i].ID != unpaged[i].ID {
					t.Fatalf("(a) the paged concatenation differs from the unpaged list at row %d", i)
				}
			}
			// (c) five full pages, the fifth with no header.
			pages = e.walk(tenant, "name_prefix="+run+".p.&limit=50")
			check("(c) limit=50", pages, []int{50, 50, 50, 50, 50})
			// (b) no prefix: the concatenation equals the unpaged tenant list, which holds all 310 rows.
			all := e.mustList(tenant, "")
			var cat []listedWebhook
			for _, pg := range e.walk(tenant, "limit=100") {
				cat = append(cat, pg...)
			}
			if len(all) < 310 || len(cat) != len(all) {
				t.Fatalf("(b) unpaged %d rows, paged %d, want equal and at least 310", len(all), len(cat))
			}
			for i := range all {
				if all[i].ID != cat[i].ID {
					t.Fatalf("(b) the paged concatenation differs from the unpaged list at row %d", i)
				}
			}
			// (d) PostgreSQL orders uuid by its 16 bytes: inside an equal-created_at group ids descend.
			if be.Dialect == testutil.DialectPostgres {
				byGroup := map[int][]uuid.UUID{}
				for _, r := range unpaged {
					byGroup[groupOf[r.ID]] = append(byGroup[groupOf[r.ID]], uuid.MustParse(r.ID))
				}
				for g, ids := range byGroup {
					for i := 1; i < len(ids); i++ {
						if bytes.Compare(ids[i-1][:], ids[i][:]) <= 0 {
							t.Errorf("(d) group %d: ids not descending at %d", g, i)
						}
					}
				}
			}
		})
	}
}

func TestAWebhookListWithNoNewParameterIsComplete(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			defer removeLeakedWebhookSecrets(t, be)
			e, tn, run, done := listEnv(t, be, 1)
			defer done()
			tenant := tn[0]
			base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
			for i := 0; i < 150; i++ {
				e.seedRow(tenant, fmt.Sprintf("%s.n.%03d", run, i), base.Add(time.Duration(i)*time.Second))
			}
			code, rows, next, body := e.list(tenant, "")
			if code != 200 || next != "" || !bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
				t.Fatalf("status %d, cursor %q, body starts %.20s; want 200, no cursor, a bare array", code, next, body)
			}
			have := map[string]bool{}
			for _, r := range rows {
				have[r.ID] = true
			}
			dbRows, err := e.p.db.Query(plugin.ForTenant(context.Background(), tenant),
				`SELECT id FROM webhook_config WHERE tenant_id = $1 AND deleted_at IS NULL`, tenant)
			if err != nil {
				t.Fatal(err)
			}
			defer dbRows.Close()
			n := 0
			for dbRows.Next() {
				var id uuid.UUID
				if err := plugin.ScanRow(dbRows, &id); err != nil {
					t.Fatal(err)
				}
				n++
				if !have[id.String()] {
					t.Errorf("the store holds %s and the list does not", id)
				}
			}
			if n < 150 || len(rows) != n {
				t.Errorf("the list has %d rows, the store %d, want equal and at least 150", len(rows), n)
			}
			for i := 1; i < len(rows); i++ {
				if rows[i].CreatedAt.After(rows[i-1].CreatedAt) {
					t.Fatalf("created_at rose at row %d", i)
				}
			}
		})
	}
}
