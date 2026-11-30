package main

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// stateFilterPrefix is the query-parameter prefix of the published-state filter on GET /api/workflows:
// `?state.order_id=123` selects the runs that published order_id=123. cleat#3775.
const stateFilterPrefix = "state."

// queryStateFilterFromParams reads the `state.<key>=<value>` parameters. It refuses what it cannot honour
// rather than ignoring it, because an ignored filter is a wider answer the caller reads as a narrow one
// (cleat#1172 measured exactly that for concurrency_key):
//
//   - `state=...` with no key names no filter, and would be dropped as an unknown parameter;
//   - the same key twice is two equalities that can never both hold, so the answer would be empty for a
//     reason the caller did not intend;
//   - more than engine.MaxQueryStateFilterPairs pairs.
//
// An empty value is a value (`state.status=` selects runs that published an empty status), and an empty
// key (`state.=v`) is a key, because a workflow can publish under "".
func queryStateFilterFromParams(q url.Values) (map[string]string, error) {
	if _, bare := q["state"]; bare {
		return nil, fmt.Errorf("state needs a key: use state.<key>=<value>, for example state.order_id=123")
	}
	var pairs map[string]string
	names := make([]string, 0, len(q))
	for name := range q {
		if strings.HasPrefix(name, stateFilterPrefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names) // a stable error for a request that breaks two rules
	for _, name := range names {
		vals := q[name]
		if len(vals) > 1 {
			return nil, fmt.Errorf("%s was given %d times; a key takes one value", name, len(vals))
		}
		if pairs == nil {
			pairs = make(map[string]string, len(names))
		}
		pairs[strings.TrimPrefix(name, stateFilterPrefix)] = vals[0]
	}
	if len(pairs) > engine.MaxQueryStateFilterPairs {
		return nil, fmt.Errorf("%w (got %d)", engine.ErrQueryStateFilterTooManyPairs, len(pairs))
	}
	return pairs, nil
}

// The operator and projection parameters on GET /api/workflows (cleat#4541), beside `state.<key>=<value>`:
//
//	state_ne.<key>=v                          the run did not publish key = v (a run that never published key qualifies)
//	state_in.<key>=a&state_in.<key>=b         the run published key with one of these values
//	state_not_in.<key>=a&state_not_in.<key>=b the run did not (a run that never published key qualifies)
//	include=state                             each item carries the state it published
//	state_keys=a,b                            keep only these keys of it (implies include=state)
//
// WHY PREFIXES, AND WHY A SET IS A REPEATED PARAMETER. An operator written into the parameter (`state.k!=v`,
// `state.k=a,b`) would have to be parsed back out of a key or a value. The two differ, and the difference is
// the reason:
//
//   - A published KEY is restricted. A guest sets one with set_query_state, and both the core-module and the
//     component paths refuse a key that is not a service name, [a-zA-Z0-9._-]+ (validServiceName, applied by
//     wasmtimeReadServiceName and by readNameArg), so `,` and `!` can never appear in a key a guest published.
//     That is what makes state_keys a safe comma list, and it is the stronger half of the reason for prefixes:
//     the operator cannot be confused with a key character, because a key has none of them.
//   - A published VALUE is not. It may hold any character, up to MaxWasmStringLen bytes, so a comma-separated
//     set (`state_in.k=a,b`) cannot say whether "a,b" is one value or two. A set is therefore a repeated
//     parameter, and a comma inside a value is part of the value.
//
// (A key set by Go code that calls the store directly is not held to the rule, which is why the filter's own
// keys are not validated against it: refusing a key the guest could not have published would answer "no such
// run" for a key somebody did.)
const (
	stateNePrefix    = "state_ne."
	stateInPrefix    = "state_in."
	stateNotInPrefix = "state_not_in."

	// maxStateKeys bounds state_keys. A request for more keys than a run is likely to publish is a request
	// for all of them, and include=state says that.
	maxStateKeys = 50

	// maxListedStateBytes is the most published state one listing response will carry (keys and values,
	// summed over the page). Nothing bounds one run's state to less than a value of MaxWasmStringLen bytes
	// (2 MiB by default), so a page of 1,000 runs could otherwise be gigabytes; the answer is a 422 that
	// says how to narrow it, never a quietly short page.
	maxListedStateBytes = 16 << 20
)

// stateListParams is everything on the listing that concerns published state.
type stateListParams struct {
	Equal        map[string]string
	Ne           map[string]string
	In           map[string][]string
	NotIn        map[string][]string
	IncludeState bool
	StateKeys    []string
}

// stateListParamsFromQuery reads the published-state parameters and refuses what it cannot honour, as
// queryStateFilterFromParams does, because each of these ignored would be a WIDER answer read as a narrow one:
//
//   - a `state_`-prefixed parameter that is not one of the above (`state_nee.k=v`, `state_gt.k=1`) is a typo
//     or an operator this does not have, and would be dropped as an unknown parameter;
//   - a bare `state_ne`, `state_in` or `state_not_in` names no key;
//   - `state_ne.<key>` given twice is two inequalities, which is `state_not_in.<key>`, so it says so;
//   - the conditions across all four forms are capped together, and a set at MaxQueryStateFilterValues;
//   - `include` takes only `state`.
func stateListParamsFromQuery(q url.Values) (stateListParams, error) {
	var p stateListParams
	equal, err := queryStateFilterFromParams(q)
	if err != nil {
		return p, err
	}
	p.Equal = equal

	names := make([]string, 0, len(q))
	for name := range q {
		names = append(names, name)
	}
	sort.Strings(names) // a stable error for a request that breaks two rules
	for _, name := range names {
		vals := q[name]
		switch {
		case name == "state_ne" || name == "state_in" || name == "state_not_in":
			return p, fmt.Errorf("%s needs a key: use %s.<key>=<value>, for example %s.status=closed", name, name, name)
		case strings.HasPrefix(name, stateNePrefix):
			if len(vals) > 1 {
				return p, fmt.Errorf("%s was given %d times; use state_not_in.%s=a&state_not_in.%s=b to exclude several values",
					name, len(vals), strings.TrimPrefix(name, stateNePrefix), strings.TrimPrefix(name, stateNePrefix))
			}
			if p.Ne == nil {
				p.Ne = map[string]string{}
			}
			p.Ne[strings.TrimPrefix(name, stateNePrefix)] = vals[0]
		case strings.HasPrefix(name, stateInPrefix):
			if p.In == nil {
				p.In = map[string][]string{}
			}
			p.In[strings.TrimPrefix(name, stateInPrefix)] = append([]string(nil), vals...)
		case strings.HasPrefix(name, stateNotInPrefix):
			if p.NotIn == nil {
				p.NotIn = map[string][]string{}
			}
			p.NotIn[strings.TrimPrefix(name, stateNotInPrefix)] = append([]string(nil), vals...)
		case strings.HasPrefix(name, "state_") && name != "state_keys":
			return p, fmt.Errorf("%s is not a state parameter; the forms are state.<key>, state_ne.<key>, state_in.<key>, state_not_in.<key> and state_keys", name)
		}
	}
	if n := len(p.Equal) + len(p.Ne) + len(p.In) + len(p.NotIn); n > engine.MaxQueryStateFilterPairs {
		return p, fmt.Errorf("%w (got %d)", engine.ErrQueryStateFilterTooManyPairs, n)
	}
	for _, set := range []map[string][]string{p.In, p.NotIn} {
		for k, vs := range set {
			if len(vs) > engine.MaxQueryStateFilterValues {
				return p, fmt.Errorf("%w (state set for %q has %d)", engine.ErrQueryStateFilterTooManyValues, k, len(vs))
			}
		}
	}

	for _, raw := range q["include"] {
		for _, part := range strings.Split(raw, ",") {
			if strings.TrimSpace(part) != "state" {
				return p, fmt.Errorf("include takes %q, got %q", "state", part)
			}
			p.IncludeState = true
		}
	}
	for _, raw := range q["state_keys"] {
		for _, k := range strings.Split(raw, ",") {
			if k == "" {
				return p, fmt.Errorf("state_keys has an empty key; it is a comma-separated list of the keys to return, for example state_keys=status,reviewer_id")
			}
			p.StateKeys = append(p.StateKeys, k)
		}
	}
	if len(p.StateKeys) > maxStateKeys {
		return p, fmt.Errorf("state_keys takes at most %d keys (got %d); include=state returns every key", maxStateKeys, len(p.StateKeys))
	}
	if len(p.StateKeys) > 0 {
		p.IncludeState = true
	}
	return p, nil
}

// listedStateBytes is the published state a page carries, keys and values, for the response cap.
func listedStateBytes(workflows []engine.WorkflowInstance) int {
	n := 0
	for i := range workflows {
		for k, v := range workflows[i].State {
			n += len(k) + len(v)
		}
	}
	return n
}

// listedStateTooLargeMessage is the 422 body for a store that stopped at the state budget. It names the two ways
// to narrow the request, the same as the response-level check does.
func listedStateTooLargeMessage(err error) string {
	var tl *engine.ListedStateTooLargeError
	if !errors.As(err, &tl) {
		return err.Error()
	}
	return fmt.Sprintf("the published state of the first %d runs of this page is over the %d-byte limit on one response; ask for fewer runs with limit, or fewer keys with state_keys",
		tl.Runs, tl.Limit)
}
