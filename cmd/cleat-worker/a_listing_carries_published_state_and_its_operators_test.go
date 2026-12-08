package main

// cleat#4541, part (a). GET /api/workflows takes three operators beside `state.<key>=<value>`
// (state_ne., state_in., state_not_in.) and returns each run's published state when asked
// (include=state, state_keys=a,b). The mock store returns the same rows whatever it is asked, so what these
// show is what the handler hands the store and what it does with what comes back.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

func TestStateOperatorParametersReachTheStoreAsAFilter(t *testing.T) {
	for _, c := range []struct {
		name string
		url  string
		want engine.WorkflowFilter
	}{
		{"state_ne", "/api/workflows?state_ne.status=closed",
			engine.WorkflowFilter{QueryStateNe: map[string]string{"status": "closed"}}},
		{"state_in is a repeated parameter",
			"/api/workflows?state_in.status=open&state_in.status=closed",
			engine.WorkflowFilter{QueryStateIn: map[string][]string{"status": {"open", "closed"}}}},
		{"state_not_in is a repeated parameter",
			"/api/workflows?state_not_in.status=open&state_not_in.status=closed",
			engine.WorkflowFilter{QueryStateNotIn: map[string][]string{"status": {"open", "closed"}}}},
		{"a comma is part of a value, not a separator",
			"/api/workflows?state_in.note=a,b&state_in.note=c",
			engine.WorkflowFilter{QueryStateIn: map[string][]string{"note": {"a,b", "c"}}}},
		{"keys and values are percent-decoded, and a key may hold a dot",
			"/api/workflows?state_ne.a.b=%C3%A9%26&state_in.x%20y=1",
			engine.WorkflowFilter{QueryStateNe: map[string]string{"a.b": "é&"}, QueryStateIn: map[string][]string{"x y": {"1"}}}},
		{"an empty value is a value",
			"/api/workflows?state_ne.status=&state_in.note=",
			engine.WorkflowFilter{QueryStateNe: map[string]string{"status": ""}, QueryStateIn: map[string][]string{"note": {""}}}},
		{"an equality and the operators together",
			"/api/workflows?state.order_id=123&state_ne.status=open&state_in.k=a&state_not_in.j=b",
			engine.WorkflowFilter{
				QueryState:      map[string]string{"order_id": "123"},
				QueryStateNe:    map[string]string{"status": "open"},
				QueryStateIn:    map[string][]string{"k": {"a"}},
				QueryStateNotIn: map[string][]string{"j": {"b"}},
			}},
		{"include=state", "/api/workflows?include=state", engine.WorkflowFilter{IncludeState: true}},
		{"state_keys implies include", "/api/workflows?state_keys=status,reviewer_id",
			engine.WorkflowFilter{IncludeState: true, StateKeys: []string{"status", "reviewer_id"}}},
		{"state_keys may be repeated and mixed with commas", "/api/workflows?state_keys=a&state_keys=b,c",
			engine.WorkflowFilter{IncludeState: true, StateKeys: []string{"a", "b", "c"}}},
		{"include=state alongside state_keys", "/api/workflows?include=state&state_keys=a",
			engine.WorkflowFilter{IncludeState: true, StateKeys: []string{"a"}}},
		{"no state parameter at all is the filter it always was", "/api/workflows?def_name=x", engine.WorkflowFilter{}},
		{"a parameter that merely begins with state is not one", "/api/workflows?statement=1&states=2&stateful_in.x=1", engine.WorkflowFilter{}},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			sp := newListSpy(nil, 0)
			resp := get(t, sp, c.url)
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d (%s), want 200", resp.StatusCode, body)
			}
			g := *sp.got
			if !reflect.DeepEqual(g.QueryState, c.want.QueryState) ||
				!reflect.DeepEqual(g.QueryStateNe, c.want.QueryStateNe) ||
				!reflect.DeepEqual(g.QueryStateIn, c.want.QueryStateIn) ||
				!reflect.DeepEqual(g.QueryStateNotIn, c.want.QueryStateNotIn) ||
				g.IncludeState != c.want.IncludeState || !reflect.DeepEqual(g.StateKeys, c.want.StateKeys) {
				t.Errorf("the store was handed\n  QueryState=%#v Ne=%#v In=%#v NotIn=%#v IncludeState=%v StateKeys=%#v\nwant\n  QueryState=%#v Ne=%#v In=%#v NotIn=%#v IncludeState=%v StateKeys=%#v",
					g.QueryState, g.QueryStateNe, g.QueryStateIn, g.QueryStateNotIn, g.IncludeState, g.StateKeys,
					c.want.QueryState, c.want.QueryStateNe, c.want.QueryStateIn, c.want.QueryStateNotIn, c.want.IncludeState, c.want.StateKeys)
			}
		})
	}
}

// What the handler cannot honour it refuses, and the store is never asked: every one of these, ignored, is a
// wider answer the caller reads as a narrow one.
func TestAStateParameterTheHandlerCannotHonourIsRefusedBeforeTheStoreIsAsked(t *testing.T) {
	many := func(prefix string, n int) string {
		var b []string
		for i := 0; i < n; i++ {
			b = append(b, prefix+"="+string(rune('a'+i%26))+string(rune('a'+i/26)))
		}
		return strings.Join(b, "&")
	}
	for _, c := range []struct {
		name, url, mention string
	}{
		{"a bare state_ne", "/api/workflows?state_ne=x", "state_ne needs a key"},
		{"a bare state_in", "/api/workflows?state_in=x", "state_in needs a key"},
		{"a bare state_not_in", "/api/workflows?state_not_in=x", "state_not_in needs a key"},
		{"state_ne twice says to use state_not_in", "/api/workflows?state_ne.s=a&state_ne.s=b", "state_not_in.s"},
		{"a typo in the operator", "/api/workflows?state_nee.s=a", "state_nee.s is not a state parameter"},
		{"an operator that does not exist", "/api/workflows?state_gt.n=1", "state_gt.n is not a state parameter"},
		{"five conditions across the four forms", "/api/workflows?state.a=1&state_ne.b=1&state_in.c=1&state_not_in.d=1&state_in.e=1", "at most 4 conditions"},
		{"a set over its cap", "/api/workflows?" + many("state_in.k", 21), "at most 20 values"},
		{"a not_in set over its cap", "/api/workflows?" + many("state_not_in.k", 21), "at most 20 values"},
		{"include of anything but state", "/api/workflows?include=result", `include takes "state"`},
		{"include mixing state with something else", "/api/workflows?include=state,input", `include takes "state"`},
		{"an empty key in state_keys", "/api/workflows?state_keys=a,,b", "empty key"},
		{"an empty state_keys", "/api/workflows?state_keys=", "empty key"},
		{"too many state_keys", "/api/workflows?state_keys=" + strings.Join(strings.Split(strings.Repeat("k,", 51), ",")[:51], ","), "at most 50 keys"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			sp := newListSpy([]engine.WorkflowInstance{{ID: "must-not-be-returned"}}, 1)
			asked := false
			sp.store.listWorkflowsFn = func(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
				asked = true
				return nil, nil
			}
			sp.store.countWorkflowsFn = func(context.Context, engine.WorkflowFilter) (int, error) {
				asked = true
				return 0, nil
			}
			resp := get(t, sp, c.url)
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status = %d, want 400 (%s)", resp.StatusCode, body)
			}
			var e struct{ Error string }
			if err := json.Unmarshal(body, &e); err != nil || !strings.Contains(e.Error, c.mention) {
				t.Errorf("error %q (%v) does not say %q, so the caller is not told what to change", e.Error, err, c.mention)
			}
			if asked {
				t.Errorf("the store was asked for a listing the handler had already refused")
			}
		})
	}
}

// The parser directly: two rules broken at once report the same error every time (map iteration is random).
func TestStateListParamsReportTheSameErrorEveryTime(t *testing.T) {
	q := url.Values{}
	q.Add("state_ne.z", "1")
	q.Add("state_ne.z", "2")
	q.Add("state_ne.a", "1")
	q.Add("state_ne.a", "2")
	for i := 0; i < 20; i++ {
		if _, err := stateListParamsFromQuery(q); err == nil || !strings.Contains(err.Error(), "state_ne.a was given 2 times") {
			t.Fatalf("run %d: err = %v, want the sorted-first duplicate (state_ne.a)", i, err)
		}
	}
}

// A listing's state is redacted exactly as GET /api/workflows/{id}/query redacts it: each VALUE through
// engine.Redact, the key left alone. Compared against that route's own answer rather than against a copy of the
// rule, so a change to either side shows.
func TestAListingRedactsItsStateAsTheQueryRouteDoes(t *testing.T) {
	requireRedactable(t, egressSecret)
	state := map[string]string{"creds": egressSecret, "plain": "hello", "api_key": "sk-live-SECRET123"}
	ms := &mockStore{}
	ms.listWorkflowsFn = func(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
		cp := map[string]string{}
		for k, v := range state {
			cp[k] = v
		}
		return []engine.WorkflowInstance{{ID: "wf-1", State: cp}}, nil
	}
	ms.countWorkflowsFn = func(context.Context, engine.WorkflowFilter) (int, error) { return 1, nil }
	ms.listQueryStateFn = func(context.Context, string) (map[string]string, error) { return state, nil }
	ms.getWorkflowByIDFn = func(context.Context, string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: "wf-1", Status: "ready"}, nil
	}
	api := newTestAPIServer(ms)

	listed := func(extra string) map[string]string {
		rec := httptest.NewRecorder()
		api.handleWorkflowsList(rec, httptest.NewRequest(http.MethodGet, "/api/workflows?include=state"+extra, nil))
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var out []struct {
			State map[string]string `json:"state"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out) != 1 {
			t.Fatalf("listing = %s (%v)", rec.Body.String(), err)
		}
		return out[0].State
	}
	queried := func(extra string) map[string]string {
		rec := httptest.NewRecorder()
		api.handleWorkflows(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/query?"+strings.TrimPrefix(extra, "&"), nil))
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			State map[string]string `json:"state"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.State == nil {
			t.Fatalf("query = %s (%v)", rec.Body.String(), err)
		}
		return out.State
	}

	if got, want := listed(""), queried(""); !reflect.DeepEqual(got, want) || got["creds"] != egressSecret {
		t.Errorf("unredacted: listing state = %v, /query = %v: the data plane gives the data as stored", got, want)
	}
	got, want := listed("&redact=true"), queried("redact=true")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("redact=true: listing state = %v, /query = %v: they must redact alike", got, want)
	}
	if strings.Contains(got["creds"], "sk-live-SECRET123") {
		t.Errorf("redact=true leaked the secret in a listing's state: %v", got)
	}
	if got["plain"] != "hello" {
		t.Errorf("redact=true damaged a value with nothing to redact: %q", got["plain"])
	}
	for _, v := range []string{"false", "", "1", "TRUE"} {
		if g := listed("&redact=" + v); g["creds"] != egressSecret {
			t.Errorf("redact=%q redacted: only the exact word true asks", v)
		}
	}
}

// A page of state is bounded in bytes, because nothing bounds one run's state to less than a value of
// MaxWasmStringLen bytes. Over the cap it is refused with the way to narrow it, never cut short.
func TestAPageOfPublishedStateOverTheByteCapIsRefusedNotCutShort(t *testing.T) {
	big := strings.Repeat("x", 1<<20) // 1 MiB a run
	rows := make([]engine.WorkflowInstance, 0, 17)
	for i := 0; i < 17; i++ { // 17 MiB, one MiB over the 16 MiB cap
		rows = append(rows, engine.WorkflowInstance{ID: "wf-" + string(rune('a'+i)), State: map[string]string{"blob": big}})
	}
	sp := newListSpy(rows, len(rows))

	resp := get(t, sp, "/api/workflows?include=state")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 for a page of %d bytes of state (%.80s)", resp.StatusCode, 17<<20, body)
	}
	for _, want := range []string{"limit", "state_keys"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the refusal does not say how to narrow it (no %q): %.200s", want, body)
		}
	}

	// Sixteen runs are 16 MiB of values plus their keys, which is over the 16 MiB cap by the keys; fifteen are under it.
	if resp := get(t, newListSpy(rows[:16], 16), "/api/workflows?include=state"); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("16 MiB of values and their keys: status = %d, want 422: the cap counts keys as well as values", resp.StatusCode)
	}
	if resp := get(t, newListSpy(rows[:15], 15), "/api/workflows?include=state"); resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Errorf("15 MiB of state: status = %d (%.80s), want 200 under the cap", resp.StatusCode, b)
	}

	// Without include the same rows carry State only because the mock put it there; the real store never does,
	// and the cap reads what is in the page, so this pins that the cap is not applied to a page with no state.
	plain := newListSpy([]engine.WorkflowInstance{{ID: "wf-1"}}, 1)
	if resp := get(t, plain, "/api/workflows"); resp.StatusCode != http.StatusOK {
		t.Errorf("a listing with no state: status = %d, want 200", resp.StatusCode)
	}
}

// The handler asks the STORE to enforce the byte budget (so the page is not read whole before being refused),
// asks for it only when state is wanted, and answers the store's refusal as the same 422 the response-level
// check gives.
func TestTheHandlerHandsTheStoreTheStateByteBudgetOnlyWhenStateIsWanted(t *testing.T) {
	sp := newListSpy(nil, 0)
	get(t, sp, "/api/workflows?include=state")
	if sp.got.MaxStateBytes != maxListedStateBytes {
		t.Errorf("include=state handed the store MaxStateBytes = %d, want %d", sp.got.MaxStateBytes, maxListedStateBytes)
	}
	sp = newListSpy(nil, 0)
	get(t, sp, "/api/workflows?state_keys=a")
	if sp.got.MaxStateBytes != maxListedStateBytes {
		t.Errorf("state_keys handed the store MaxStateBytes = %d, want %d", sp.got.MaxStateBytes, maxListedStateBytes)
	}
	sp = newListSpy(nil, 0)
	get(t, sp, "/api/workflows?state.a=1")
	if sp.got.MaxStateBytes != 0 {
		t.Errorf("a listing that did not ask for state handed the store MaxStateBytes = %d, want 0", sp.got.MaxStateBytes)
	}

	refusing := newListSpy(nil, 0)
	refusing.store.listWorkflowsFn = func(context.Context, engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
		return nil, &engine.ListedStateTooLargeError{Limit: maxListedStateBytes, Runs: 9}
	}
	resp := get(t, refusing, "/api/workflows?include=state&limit=1000")
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d (%s), want 422", resp.StatusCode, body)
	}
	for _, want := range []string{"first 9 runs", "limit", "state_keys"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the refusal %q does not say %q", body, want)
		}
	}
}

// The store's own refusals of a state filter are the caller's, so they are 400s and not 500s. The HTTP layer
// cannot build an empty or an oversized set itself (it refuses those first), so this is the mapping, held for a
// store that returns them.
func TestAStoreRefusalOfAStateSetIsA400(t *testing.T) {
	for name, storeErr := range map[string]error{
		"too many values": engine.ErrQueryStateFilterTooManyValues,
		"an empty set":    engine.ErrQueryStateFilterEmptySet,
	} {
		storeErr := storeErr
		t.Run(name, func(t *testing.T) {
			sp := newListSpy(nil, 0)
			sp.store.countWorkflowsFn = func(context.Context, engine.WorkflowFilter) (int, error) { return 0, storeErr }
			if resp := get(t, sp, "/api/workflows?state_in.k=a"); resp.StatusCode != http.StatusBadRequest {
				t.Errorf("status = %d, want 400: a refusal of the caller's filter is not a fault", resp.StatusCode)
			}
		})
	}
}
