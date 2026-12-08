package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#4547. These tests run the handler over a recording stub in place of the store, so a test can tell
// "refused before the query" from "the query ran". What the query returns on a real database is the
// multi-database test file's subject.

type listStubDB struct {
	queries []string
	args    [][]any
	rows    plugin.Rows // nil means no rows
}

func (s *listStubDB) Query(_ context.Context, q string, a ...any) (plugin.Rows, error) {
	s.queries = append(s.queries, q)
	s.args = append(s.args, a)
	if s.rows != nil {
		return s.rows, nil
	}
	return emptyRows{}, nil
}
func (s *listStubDB) Exec(context.Context, string, ...any) (int64, error) {
	return 0, errors.New("listStubDB: Exec not expected")
}

type errScanner struct{}

func (errScanner) Scan(...any) error { return errors.New("listStubDB: QueryRow not expected") }
func (s *listStubDB) QueryRow(context.Context, string, ...any) plugin.RowScanner {
	return errScanner{}
}
func (s *listStubDB) Begin(context.Context) (plugin.PluginTx, error) {
	return nil, errors.New("listStubDB: Begin not expected")
}
func (s *listStubDB) Ping(context.Context) error { return nil }

type emptyRows struct{}

func (emptyRows) Next() bool        { return false }
func (emptyRows) Scan(...any) error { return nil }
func (emptyRows) Close() error      { return nil }
func (emptyRows) Err() error        { return nil }

// errRows ends at once and reports an error, as a connection lost mid-read does.
type errRows struct{ emptyRows }

func (errRows) Err() error { return errors.New("listStubDB: connection reset mid-read") }

func stubList(t *testing.T, stub *listStubDB, tenant uuid.UUID, query string) (int, string, http.Header) {
	t.Helper()
	p := &Plugin{db: stub, dialect: plugin.DialectPostgres, logger: slog.New(slog.DiscardHandler)}
	req := httptest.NewRequest(http.MethodGet, "/webhooks?"+query, nil).WithContext(auth.WithTenantID(context.Background(), tenant))
	rec := httptest.NewRecorder()
	p.handleListWebhooks(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

func errorOf(t *testing.T, body string) string {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return e.Error
}

func TestABadNamePrefixIsRefused(t *testing.T) {
	tenant := uuid.New()
	for _, c := range []struct{ label, query string }{
		{"empty", "name_prefix="},
		{"uppercase", "name_prefix=ACME"},
		{"percent", "name_prefix=" + url.QueryEscape("acme%")},
		{"bang", "name_prefix=" + url.QueryEscape("acme!")},
		{"space", "name_prefix=" + url.QueryEscape("a b")},
		{"leading dot", "name_prefix=.acme"},
		{"129 characters", "name_prefix=" + strings.Repeat("a", 129)},
	} {
		stub := &listStubDB{}
		code, body, _ := stubList(t, stub, tenant, c.query)
		if code != 400 || errorOf(t, body) != webhookNamePrefixRule || len(stub.queries) != 0 {
			t.Errorf("%s: status %d (the query ran: %v), body %s; want a 400 with the rule and no query", c.label, code, len(stub.queries) != 0, body)
		}
	}

	stub := &listStubDB{}
	code, body, _ := stubList(t, stub, tenant, "name_prefix=a&name_prefix=b")
	if code != 400 || !strings.Contains(errorOf(t, body), "may be given once") || len(stub.queries) != 0 {
		t.Errorf("repeated name_prefix: status %d, body %s, queries %d; want a 400 and no query", code, body, len(stub.queries))
	}

	// Known-positives: a check that refused everything would pass the cases above.
	for _, prefix := range []string{"a", "acme.", "acme_", strings.Repeat("a", 128), "a_b"} {
		stub := &listStubDB{}
		code, body, _ := stubList(t, stub, tenant, "name_prefix="+prefix)
		if code != 200 || len(stub.queries) != 1 {
			t.Errorf("prefix %.20q: status %d, queries %d, body %s; want 200 and one query", prefix, code, len(stub.queries), body)
		}
	}
	stub = &listStubDB{}
	stubList(t, stub, tenant, "name_prefix=a_b")
	if got := stub.args[0][len(stub.args[0])-1]; got != "a!_b%" {
		t.Errorf("pattern bound for a_b: %#v, want %q", got, "a!_b%")
	}
}

func TestAWebhookListCursorIsRefusedWhenItIsNotThisListings(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	row := webhookConfigJSON{ID: uuid.New(), CreatedAt: time.Now().UTC().Add(-time.Hour)}
	noFilter := webhookListHash(a, nil, nil)
	cursorA := encodeWebhookListCursor(noFilter, row)

	// An empty cursor is "not given": the first page, and not paged.
	stub := &listStubDB{}
	if code, body, _ := stubList(t, stub, a, "cursor="); code != 200 || len(stub.queries) != 1 || strings.Contains(stub.queries[0], "LIMIT") {
		t.Errorf("cursor=: status %d body %s queries %v; want 200 and an unpaged query", code, body, stub.queries)
	}

	x := "x"
	cursorX := encodeWebhookListCursor(webhookListHash(a, nil, &x), row)
	for _, c := range []struct {
		label  string
		tenant uuid.UUID
		query  string
		want   error
	}{
		{"not base64", a, "cursor=@@@", errWebhookCursorMalformed},
		{"wrong fields", a, "cursor=" + "dzE6eDp5Onos", errWebhookCursorMalformed}, // base64url of "w1:x:y:z,"
		{"another tenant's", b, "cursor=" + cursorA, errWebhookCursorOtherList},
		{"another prefix's", a, "name_prefix=y&cursor=" + cursorX, errWebhookCursorOtherList},
	} {
		stub := &listStubDB{}
		code, body, _ := stubList(t, stub, c.tenant, c.query)
		if code != 400 || errorOf(t, body) != c.want.Error() || len(stub.queries) != 0 {
			t.Errorf("%s: status %d body %s queries %d; want a 400 %q and no query", c.label, code, body, len(stub.queries), c.want)
		}
	}
	stub = &listStubDB{}
	if code, body, _ := stubList(t, stub, a, "cursor="+cursorA+"&cursor="+cursorA); code != 400 || len(stub.queries) != 0 {
		t.Errorf("repeated cursor: status %d body %s; want a 400 and no query", code, body)
	}

	// Known-positive: the listing's own cursor is accepted, and the position reaches the query in order:
	// created_at twice, then id.
	stub = &listStubDB{}
	if code, body, _ := stubList(t, stub, a, "cursor="+cursorA); code != 200 || len(stub.queries) != 1 {
		t.Fatalf("own cursor: status %d body %s queries %d; want 200 and one query", code, body, len(stub.queries))
	}
	args := stub.args[0]
	t1, ok1 := args[1].(time.Time)
	t2, ok2 := args[2].(time.Time)
	if !ok1 || !ok2 || !t1.Equal(row.CreatedAt) || !t2.Equal(row.CreatedAt) || args[3] != row.ID {
		t.Errorf("args %#v; want [tenant, %v, %v, %v, limit]", args, row.CreatedAt, row.CreatedAt, row.ID)
	}
}

func TestAWebhookListPageThatFailsMidReadIsA500WithNoCursor(t *testing.T) {
	tenant := uuid.New()
	code, body, h := stubList(t, &listStubDB{rows: errRows{}}, tenant, "limit=5")
	if code != 500 || errorOf(t, body) != "failed to list webhooks" || h.Get(hdrWebhookNextCursor) != "" {
		t.Errorf("status %d body %s cursor %q; want 500 and no cursor", code, body, h.Get(hdrWebhookNextCursor))
	}
	if code, body, _ := stubList(t, &listStubDB{}, tenant, "limit=5"); code != 200 || strings.TrimSpace(body) != "[]" {
		t.Errorf("known-positive: status %d body %s; want 200 []", code, body)
	}
}

func TestAWebhookListLimitFollowsTheNeighbours(t *testing.T) {
	tenant := uuid.New()
	row := webhookConfigJSON{ID: uuid.New(), CreatedAt: time.Now().UTC()}
	valid := encodeWebhookListCursor(webhookListHash(tenant, nil, nil), row)
	for _, c := range []struct {
		query string
		want  int // the bound limit, 0 meaning not paged
	}{
		{"limit=5", 6}, {"limit=0", 101}, {"limit=-3", 101}, {"limit=abc", 101},
		{"limit=1000", 1001}, {"limit=5000", 1001}, {"cursor=" + valid, 101},
		{"", 0}, {"name_prefix=a", 0}, {"limit=", 0}, {"cursor=", 0},
	} {
		stub := &listStubDB{}
		if code, body, _ := stubList(t, stub, tenant, c.query); code != 200 || len(stub.queries) != 1 {
			t.Fatalf("%q: status %d body %s", c.query, code, body)
		}
		q, args := stub.queries[0], stub.args[0]
		paged := strings.Contains(q, "LIMIT")
		if c.want == 0 {
			if paged {
				t.Errorf("%q: the query has a LIMIT, want none:\n%s", c.query, q)
			}
			continue
		}
		if !paged || args[len(args)-1] != c.want {
			t.Errorf("%q: bound %v (paged %v), want %s", c.query, args[len(args)-1], paged, strconv.Itoa(c.want))
		}
	}
}
