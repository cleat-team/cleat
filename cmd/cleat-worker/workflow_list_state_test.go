package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

func TestStateOrderCursorRules(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		value       any
		remove      bool
		shards      []string
		want        error
	}{
		{name: "empty bytes"},
		{name: "another version", field: "v", value: 1, want: errCursorMalformed},
		{name: "invalid key", field: "k", value: "bad key", want: errCursorMalformed},
		{name: "forged key with matching hash", field: "k", value: "other", want: errCursorMalformed},
		{name: "empty id", field: "id", value: "", want: errCursorMalformed},
		{name: "no absent flag", field: "a", remove: true, want: errCursorMalformed},
		{name: "missing present value", field: "sv", remove: true, want: errCursorMalformed},
		{name: "null present value", field: "sv", want: errCursorMalformed},
		{name: "number as value", field: "sv", value: 1, want: errCursorMalformed},
		{name: "absent with value", field: "a", value: true, want: errCursorMalformed},
		{name: "bad base64", field: "sv", value: "YQ", want: errCursorMalformed},
		{name: "nonzero pad bits", field: "sv", value: "YR==", want: errCursorMalformed},
		{name: "wrapped base64", field: "sv", value: "YQ==\r\n", want: errCursorMalformed},
		{name: "trailing zero", field: "sv", value: "YQA=", want: errCursorMalformed},
		{name: "over 512 bytes", field: "sv", value: base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{'x'}, 513)), want: errCursorMalformed},
		{name: "shard omitted", shards: []string{"a"}, want: errCursorMalformed},
		{name: "null shard", field: "sh", shards: []string{"a"}, want: errCursorMalformed},
		{name: "empty shard", field: "sh", value: "", shards: []string{"a"}, want: errCursorMalformed},
		{name: "unknown shard", field: "sh", value: "b", shards: []string{"a"}, want: errCursorMalformed},
		{name: "known shard", field: "sh", value: "a", shards: []string{"a"}},
		{name: "single store shard", field: "sh", value: "a", want: errCursorMalformed},
		{name: "single store null shard", field: "sh", want: errCursorMalformed},
		{name: "wrong hash", field: "h", value: "other", want: errCursorOtherList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := map[string]any{"v": 2, "k": "rank.v1", "a": false, "sv": "", "id": "id", "h": "hash"}
			if tc.remove {
				delete(doc, tc.field)
			} else if tc.field != "" {
				doc[tc.field] = tc.value
			}
			b, _ := json.Marshal(doc)
			token := base64.RawURLEncoding.EncodeToString(b)
			pos, err := decodeStateCursor(token, "rank.v1", "hash", tc.shards)
			if !errors.Is(err, tc.want) {
				t.Fatalf("position %v, err %v, want %v", pos, err, tc.want)
			}
			if err == nil && (pos.StateSortValue.Absent || len(pos.StateSortValue.Bytes) != 0) {
				t.Fatalf("empty value: %+v", pos.StateSortValue)
			}
			if _, err := decodeListCursor(token); !errors.Is(err, errCursorMalformed) {
				t.Fatalf("old route accepted token: %v", err)
			}
		})
	}
}

type stateOrderTestStore struct {
	*mockStore
	resolve func() error
	marker  func() (bool, error)
	catalog func() ([]string, error)
}

func (st *stateOrderTestStore) ResolveStateOrder(_ context.Context, _ engine.WorkflowFilter, key string) error {
	if key != "rank.v1" {
		return errors.New("key was not preserved")
	}
	return st.resolve()
}
func (st *stateOrderTestStore) MarkPayloadEncryptionEnabled(context.Context) error { return nil }
func (st *stateOrderTestStore) PayloadEncryptionEverEnabled(context.Context) (bool, error) {
	return st.marker()
}
func (st *stateOrderTestStore) ActiveStateOrderShardNames(context.Context) ([]string, error) {
	return st.catalog()
}

func TestStateOrderRoutePrecedence(t *testing.T) {
	outage := errors.New("read failed")
	order := listOrderParams{StateKey: "rank.v1"}
	q := url.Values{paramOrderBy: {"state.rank.v1"}}
	token := encodeStateCursor(engine.WorkflowInstance{ID: "previous", ListSortValue: &engine.StateSortValue{Bytes: []byte("a")}}, order, stateOrderHash(q, "", order))

	for _, tc := range []struct {
		name, query, calls, mention     string
		resolver, marker, catalog, list error
		sealed                          bool
		status                          int
	}{
		{name: "dotted key", calls: "rmclm", status: 200},
		{name: "redaction before reads", query: "&redact=true&cursor=invalid", mention: "redact", status: 400},
		{name: "nonnegative offset required", query: "&offset=-1", mention: "nonnegative", status: 400},
		{name: "undeclared before decode", query: "&cursor=invalid", calls: "r", resolver: engine.ErrStateKeyNotDeclared, status: 400},
		{name: "resolver failure before decode", query: "&cursor=invalid", calls: "r", resolver: outage, status: 503},
		{name: "sealed before catalog or decode", query: "&cursor=invalid", calls: "rm", sealed: true, catalog: engine.ErrStateOrderShardNotEligible, mention: "--encrypt-sensitive-payloads", status: 422},
		{name: "marker failure before catalog or decode", query: "&cursor=invalid", calls: "rm", marker: outage, catalog: engine.ErrStateOrderShardNotEligible, status: 503},
		{name: "catalog refusal before decode", query: "&cursor=invalid", calls: "rmc", catalog: engine.ErrStateOrderShardNotEligible, status: 422},
		{name: "catalog failure before decode", query: "&cursor=invalid", calls: "rmc", catalog: outage, status: 503},
		{name: "positive offset on unsealed route", query: "&offset=1", calls: "rmc", mention: "cursor", status: 400},
		{name: "decode on unsealed route", query: "&cursor=invalid", calls: "rmc", mention: "X-Next-Cursor", status: 400},
		{name: "reselection exhausted", calls: "rmcl", list: engine.ErrListReselectExhausted, status: 503},
		{name: "state budget exhausted on a cursor page", query: "&cursor=" + token, calls: "rmcl", list: &engine.ListedStateTooLargeError{Limit: 5, Runs: 1}, status: 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := ""
			st := &stateOrderTestStore{
				mockStore: &mockStore{},
				resolve:   func() error { calls += "r"; return tc.resolver },
				marker:    func() (bool, error) { calls += "m"; return tc.sealed, tc.marker },
				catalog:   func() ([]string, error) { calls += "c"; return nil, tc.catalog },
			}
			st.countWorkflowsFn = func(context.Context, engine.WorkflowFilter) (int, error) { return 1, nil }
			st.listWorkflowsFn = func(ctx context.Context, f engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
				calls += "l"
				if tc.list != nil {
					return nil, tc.list
				}
				if err := f.AfterStateOrderRead(ctx); err != nil {
					return nil, err
				}
				return []engine.WorkflowInstance{{ID: "id", ListSortValue: &engine.StateSortValue{}}}, nil
			}
			rec := httptest.NewRecorder()
			api := newTestAPIServer(st.mockStore)
			api.store = st
			api.handleWorkflowsList(rec, httptest.NewRequest(http.MethodGet, "/api/workflows?order_by=state.rank.v1&limit=1"+tc.query, nil))
			if rec.Code != tc.status || calls != tc.calls || !strings.Contains(rec.Body.String(), tc.mention) {
				t.Fatalf("status=%d calls=%q body=%s", rec.Code, calls, rec.Body.String())
			}
			if (rec.Header().Get(hdrNextCursor) != "") != (tc.status == 200) {
				t.Fatalf("unexpected cursor: %v", rec.Header())
			}
			if errors.Is(tc.list, engine.ErrListReselectExhausted) && rec.Header().Get("Retry-After") != "1" {
				t.Fatalf("unexpected retry header: %v", rec.Header())
			}
		})
	}
}

func TestStateOrderMarkerCacheKeepsStoresSeparate(t *testing.T) {
	api := newTestAPIServer(&mockStore{})
	markedReads, clearReads := 0, 0
	marked := &stateOrderTestStore{marker: func() (bool, error) { markedReads++; return true, nil }}
	clear := &stateOrderTestStore{marker: func() (bool, error) { clearReads++; return false, nil }}
	for range 2 {
		if err := api.checkStateOrderMarker(context.Background(), marked); !errors.Is(err, engine.ErrStateOrderUnavailableUnderEncryption) {
			t.Fatal(err)
		}
		if err := api.checkStateOrderMarker(context.Background(), clear); err != nil {
			t.Fatal(err)
		}
	}
	if markedReads != 1 || clearReads != 2 {
		t.Fatalf("marked reads=%d, clear reads=%d", markedReads, clearReads)
	}
}

func TestStateOrderMixedWorkerMarker(t *testing.T) {
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "stateordermixed")
	reader, marker := engine.NewPostgresStore(db), engine.NewPostgresStore(db)
	const def = "mixed-marker-list"
	if err := reader.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: def, Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reader.StartNewRun(ctx, "", def, 1, []byte("{}"), "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	api := newTestAPIServer(&mockStore{})
	api.store = reader
	base := "/api/workflows?order_by=state.rank&def_name=" + def + "&limit=1"
	request := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		api.handleWorkflowsList(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	missing := request(strings.Replace(base, "state.rank", "state.unknown", 1))
	if missing.Code != 400 || !strings.Contains(missing.Body.String(), "unknown") ||
		!strings.Contains(missing.Body.String(), "--sortable-state-key") || missing.Header().Get(hdrNextCursor) != "" {
		t.Fatalf("undeclared key: %d %s", missing.Code, missing.Body)
	}

	first := request(base)
	cursor := first.Header().Get(hdrNextCursor)
	if first.Code != 200 || cursor == "" {
		t.Fatalf("first page: %d %s", first.Code, first.Body)
	}
	if err := marker.MarkPayloadEncryptionEnabled(ctx); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "&cursor=" + cursor, "&cursor=malformed", "&offset=1"} {
		rec := request(base + query)
		if rec.Code != 422 || rec.Header().Get(hdrNextCursor) != "" || rec.Header().Get("X-Total-Count") != "" || !strings.Contains(rec.Body.String(), "--encrypt-sensitive-payloads") {
			t.Fatalf("after mark: %d %v %s", rec.Code, rec.Header(), rec.Body)
		}
	}
}

func TestStateOrderShardedMarkerReadsEveryShard(t *testing.T) {
	api := newTestAPIServer(&mockStore{})
	marked := &stateOrderTestStore{marker: func() (bool, error) { return true, nil }}
	failure := errors.New("unreadable marker")
	unreadable := &stateOrderTestStore{marker: func() (bool, error) { return false, failure }}
	for _, second := range []engine.WorkflowStore{unreadable, &mockStore{}} {
		sh, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "a"}, {Name: "b"}}, []engine.WorkflowStore{marked, second}, []func() error{func() error { return nil }, func() error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		marked, err := api.stateOrderMarker(context.Background(), sh, false)
		if marked || err == nil || !strings.Contains(err.Error(), `shard "b"`) {
			t.Fatalf("marked=%t, err=%v", marked, err)
		}
	}
}

type stateOrderStoreWithoutMarker struct {
	*mockStore
}

func (*stateOrderStoreWithoutMarker) ResolveStateOrder(context.Context, engine.WorkflowFilter, string) error {
	return nil
}

func TestStateOrderMarkerAfterList(t *testing.T) {
	failure := errors.New("after-read marker unavailable")
	for _, test := range []struct {
		name              string
		marked, hasMarker bool
		failure           error
		want              int
	}{
		{name: "without interface", want: 200},
		{name: "marked after hydration", marked: true, hasMarker: true, want: 422},
		{name: "read fails after hydration", hasMarker: true, failure: failure, want: 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			reads := 0
			ms := &mockStore{}
			ms.countWorkflowsFn = func(context.Context, engine.WorkflowFilter) (int, error) { return 1, nil }
			ms.listWorkflowsFn = func(ctx context.Context, f engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
				page := []engine.WorkflowInstance{{ID: "id", ListSortValue: &engine.StateSortValue{}}}
				if err := f.AfterStateOrderRead(ctx); err != nil {
					return nil, err
				}
				return page, nil
			}
			api := newTestAPIServer(ms)
			api.store = &stateOrderStoreWithoutMarker{mockStore: ms}
			if test.hasMarker {
				api.store = &stateOrderTestStore{mockStore: ms, resolve: func() error { return nil }, catalog: func() ([]string, error) { return nil, nil }, marker: func() (bool, error) {
					reads++
					if reads == 1 {
						return false, nil
					}
					return test.marked, test.failure
				}}
			}
			rec := httptest.NewRecorder()
			api.handleWorkflowsList(rec, httptest.NewRequest(http.MethodGet, "/api/workflows?order_by=state.rank.v1&limit=1", nil))
			if rec.Code != test.want || (rec.Header().Get(hdrNextCursor) != "") != (test.want == 200) {
				t.Fatalf("status=%d header=%v body=%s", rec.Code, rec.Header(), rec.Body)
			}
		})
	}
}
