//go:build cgo

package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bytecodealliance/wasmtime-go/v51"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// GuestOutcome is one step's normalised result as the script guest writes it (design section 3.4). `guard.StepResult` is only the results-file
// record of it and has no value; `guard.Outcome` is the want side. `$from` and the value comparison use this type.
type GuestOutcome struct {
	Path       string            `json:"path"`
	Op         string            `json:"op"`
	Kind       guard.OutcomeKind `json:"kind"`
	Value      json.RawMessage   `json:"value,omitempty"`
	Empty      bool              `json:"empty,omitempty"`
	Code       *int              `json:"code,omitempty"`
	Retryable  *bool             `json:"retryable,omitempty"`
	Text       *string           `json:"text,omitempty"`
	DeadlineMs *int64            `json:"deadline_ms,omitempty"`
	Attempt    *int              `json:"attempt,omitempty"`
}

// Env is one leg: the tree, the SDK, the built guest and the self-test switches. A real leg sets none of the switches.
type Env struct {
	Tree guard.Tree
	SDK  string
	Wasm []byte
	// Imports is the set of `cleat_*` imports the guest module declares from `env`; see ImportsOf.
	Imports map[string]bool
	// Sources and ReturnsWord describe the component identities to the trace and to the d0 comparison (section 3.6). A core leg leaves both nil:
	// the engine supplies core identities' flags, and hasSource treats a core identity as able to produce any flag. A component leg must set them
	// (ComponentSources); nil there makes every flag sourceless and every d0 tuple UNMEASURED.
	Sources     map[string]engine.HostCallFlagSources
	ReturnsWord map[string]bool
	// SkipInstantCheck and DropCompletedAt are the self-test switches of the completion-instant control (section 6.2); a real leg never sets them.
	SkipInstantCheck bool
	DropCompletedAt  bool
}

// ImportsOf lists the `env` imports a core module declares, which is the static half of "unsupported" (section 5.4): a module that does not import
// an identity cannot dispatch it.
func ImportsOf(wasm []byte) (map[string]bool, error) {
	engine := wasmtime.NewEngine()
	module, err := wasmtime.NewModule(engine, wasm)
	if err != nil {
		return nil, fmt.Errorf("reading the guest's imports: %w", err)
	}
	out := make(map[string]bool)
	for _, imp := range module.Imports() {
		if imp.Module() == "env" {
			if n := imp.Name(); n != nil {
				out[*n] = true
			}
		}
	}
	return out, nil
}

// Nonce is the run's bracket nonce, derived from the tuple so two runs of one tuple write the same bytes and no two tuples share one.
func Nonce(t guard.Tuple) string {
	sum := sha256.Sum256([]byte(t.String()))
	return "n" + hex.EncodeToString(sum[:6])
}

func (e *Env) abi() guard.ABI { return e.Tree.Inventory.SDKs[e.SDK].ABI }

func (e *Env) caseOf(t guard.Tuple) (guard.Case, guard.CallRow, bool) {
	file, ok := e.Tree.Cases["tests/hostcalls/cases/"+t.Call+".json"]
	if !ok {
		return guard.Case{}, guard.CallRow{}, false
	}
	var row guard.CallRow
	for _, r := range e.Tree.Calls.Calls {
		if r.Call == t.Call {
			row = r
		}
	}
	for _, c := range file.Cases {
		if c.ID == t.Case {
			return c, row, true
		}
	}
	return guard.Case{}, row, false
}

// opIndex maps an op to its call-table row.
func (e *Env) opIndex() map[string]guard.CallRow {
	out := make(map[string]guard.CallRow)
	for _, row := range e.Tree.Calls.Calls {
		for _, op := range row.Ops {
			out[op] = row
		}
	}
	return out
}

func (e *Env) target(op string) string {
	row, ok := e.opIndex()[op]
	if !ok {
		return ""
	}
	switch e.abi() {
	case guard.Core:
		if row.Identities.Core != "" {
			return "core:" + row.Identities.Core
		}
	case guard.Component:
		if row.Identities.WIT != "" {
			return "wit:" + row.Identities.WIT
		}
	}
	return ""
}

func serviceStep(operation string) guard.Step {
	return guard.Step{Op: "service", Args: map[string]json.RawMessage{"svc": json.RawMessage(`"svc"`), "operation": mustJSON(operation)}}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// SeedID is the id the runner gives a seeded object: derived from the case id and the seed's name, so two cases never share one.
func SeedID(caseID, name string) string {
	return strings.NewReplacer("/", "_", " ", "_").Replace(caseID) + "-" + name
}

// seedID is the id a seed is created under. A child's and a promise's are SeedID's; a LOCK's is the engine's own key (`vo:<type>:<instance>`,
// engine/scope.go's scopeKeyOf) and must be left exactly as the case wrote it, because the engine looks the key up verbatim: a case-derived prefix
// would seed a row nothing reads and the contended scope would acquire.
func seedID(caseID string, s SeedSpec) string {
	if s.Kind == "lock" {
		return s.ID
	}
	return SeedID(caseID, s.ID)
}

// referenceKinds are the three keys an argument may carry to name something the runner or the guest resolves (section 3.3). A reference is an
// object with exactly one of them and nothing else, whose value is a nonempty string; the guard's walkReferences (guard/handles.go) enforces that
// shape on the case, and this walk enforces it again on the argument the guest is about to receive.
var referenceKinds = []string{"$handle", "$unknown", "$from"}

// substituteHandles replaces each {"$handle": "c1"} in args with the seeded id literal and each {"$unknown": "x"} with an id no seed owns, so the
// guest sees only literals (section 3.3). A reference may sit anywhere a JSON value may: a whole argument, an element of an array argument
// (await-all-children and await-any-child take a JSON array of ids), or a field of an object argument. Branches with no reference are copied byte
// for byte, and only a branch that holds one is re-encoded — the arguments carry guest numbers (a timeout of 2^63-1, a u64 above it), and a
// decode-to-any re-marshal would send them through float64 and change the argument the case stated.
//
// It also returns, per flattened step path, the ordered `$handle` names it substituted, which checkHandleIn compares with the handle each dispatch
// received.
func substituteHandles(steps []guard.Step, caseID string, seeds map[string]bool) ([]guard.Step, map[string][]string, error) {
	out := make([]guard.Step, len(steps))
	handles := make(map[string][]string)
	for i, s := range steps {
		out[i] = guard.Step{Op: s.Op}
		if s.Args != nil {
			out[i].Args = make(map[string]json.RawMessage, len(s.Args))
			var names []string
			var carriers []string
			for _, k := range slices.Sorted(maps.Keys(s.Args)) {
				before := len(names)
				next, _, err := substituteNode(s.Args[k], caseID, seeds, &names)
				if err != nil {
					return nil, nil, fmt.Errorf("step %d argument %s: %w", i, k, err)
				}
				if len(names) != before {
					carriers = append(carriers, k)
				}
				out[i].Args[k] = next
			}
			// One handle (or one list) per dispatch is what the engine reads (engine/wasmtime_hostbudget.go), so a step naming handles in two
			// argument values has no defined order for handle_in to compare against. Refuse it by name rather than compare against a guess.
			if len(carriers) > 1 {
				return nil, nil, fmt.Errorf("step %d names $handle arguments in %v: a dispatch takes one handle or one list, so there is no defined order to compare", i, carriers)
			}
			if len(names) != 0 {
				handles[fmt.Sprintf("%d", i)] = names
			}
		}
		if s.Body != nil {
			body, bodyHandles, err := substituteHandles(s.Body, caseID, seeds)
			if err != nil {
				return nil, nil, err
			}
			for path, names := range bodyHandles {
				handles[fmt.Sprintf("%d.%s", i, path)] = names
			}
			out[i].Body = body
		}
	}
	return out, handles, nil
}

// substituteNode walks one JSON value. It returns the value unchanged and false when the branch holds no reference, so the caller keeps the
// original bytes.
func substituteNode(raw json.RawMessage, caseID string, seeds map[string]bool, names *[]string) (json.RawMessage, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return raw, false, nil
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return raw, false, nil
		}
		changed := false
		for i := range items {
			next, c, err := substituteNode(items[i], caseID, seeds, names)
			if err != nil {
				return raw, false, err
			}
			if c {
				items[i], changed = next, true
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(items)
		return out, true, err
	case '{':
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &fields); err != nil {
			return raw, false, nil
		}
		kind, value, isRef, err := reference(fields)
		if err != nil {
			return raw, false, err
		}
		if isRef {
			switch kind {
			case "$handle":
				if !seeds[value] {
					return nil, false, fmt.Errorf("$handle %s names no seed", value)
				}
				*names = append(*names, value)
				return mustJSON(SeedID(caseID, value)), true, nil
			case "$unknown":
				id := SeedID(caseID, "unknown-"+value)
				if seeds["unknown-"+value] {
					return nil, false, fmt.Errorf("$unknown %s collides with the seed of that name", value)
				}
				return mustJSON(id), true, nil
			default: // $from is the guest's, resolved at call time from its own outcome list
				return raw, false, nil
			}
		}
		changed := false
		for _, k := range slices.Sorted(maps.Keys(fields)) {
			next, c, err := substituteNode(fields[k], caseID, seeds, names)
			if err != nil {
				return raw, false, err
			}
			if c {
				fields[k], changed = next, true
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(fields)
		return out, true, err
	}
	return raw, false, nil
}

// reference reads the reference an object carries: its kind and the name it names. An object naming a reference key beside anything else, or with a
// value that is not a nonempty string, is a case error by name rather than a silently ignored argument.
func reference(fields map[string]json.RawMessage) (kind, value string, isRef bool, err error) {
	for _, k := range referenceKinds {
		raw, ok := fields[k]
		if !ok {
			continue
		}
		if len(fields) != 1 {
			return "", "", false, fmt.Errorf("%s must be the object's only key, and it sits beside %d other(s)", k, len(fields)-1)
		}
		if json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) == "" {
			return "", "", false, fmt.Errorf("%s must be a single nonempty string", k)
		}
		return k, value, true, nil
	}
	return "", "", false, nil
}

// flatten lists every step of a script, body steps included, at its path.
func flatten(steps []guard.Step) []guard.ScriptStep {
	var out []guard.ScriptStep
	var walk func(steps []guard.Step, prefix string)
	walk = func(steps []guard.Step, prefix string) {
		for i, s := range steps {
			path := fmt.Sprintf("%s%d", prefix, i)
			out = append(out, guard.ScriptStep{Path: path, Op: s.Op})
			walk(s.Body, path+".")
		}
	}
	walk(steps, "")
	return out
}

type hostBlock struct {
	Signals struct {
		Deliveries []struct {
			Name    string `json:"name"`
			Payload string `json:"payload"`
		} `json:"deliveries"`
		Cancel string `json:"cancel"`
	}
	Script struct {
		Updates []struct {
			RequestID string `json:"request_id"`
			Name      string `json:"name"`
			Payload   string `json:"payload"`
		} `json:"updates"`
	}
	Service map[string]serviceAnswer
	// Plugin answers are keyed "conformance/<fn>" and sized by the case (L.response.over on plugin_call / plugin_call_streaming); each is registered as
	// a function of the plugin fakes. FetchAnswers are keyed "<METHOD> <url>", as Fetcher.Fetch receives them.
	PluginAnswers map[string]serviceAnswer
	FetchAnswers  map[string]fetchAnswer
	// Schedules are preloaded into the schedule store, by schedule id.
	Schedules map[string]scheduleSeed
	Stores    []string
	// Signal and Update say which stores the case selects, so a case that names a signal delivery gets the signal store.
	Signal, Update bool
	// SignalFailing selects the signal store with every delivery failing (cleat#4102's shape).
	SignalFailing bool
	// WorkflowStore, Fetcher, Plugin and Lock are the K1 stores, selected by host.stores alone (the engine needs no host data to be built with one).
	// Lock is also selected by any `lock:` seed: a lock seed implies the store, mirroring host.signals → Signals.
	WorkflowStore, Fetcher, Plugin, Lock bool
	// ClaimLate makes conformance/claim answer `{"found":false}` once before it claims, so a case reaches the engine's claim/register/re-claim
	// loop and the resumable wait's code-9 re-entry. It implies Plugin: the knob is a property of that fake, and a case that sets it without the
	// store would silently measure the engine's no-store refusal instead of the loop it named.
	ClaimLate bool
	// ClaimLateTwice is `claim-late-2`: two not-found claims before the found one. The wake run counts on from the fresh run's claims (the stores are
	// the fresh run's), so a case whose wake must meet a second miss (an update pending at a slice's expiry, cleat#5183) needs it.
	ClaimLateTwice bool
	// NoPromiseStore selects a run with no promise store, for `N.no-store` on the promise calls.
	NoPromiseStore bool
	// NoCaller leaves the service caller unset, so the engine starts no goroutine for a send or a schedule invoke.
	NoCaller bool
}

// serviceAnswer is one host.service or host.plugin entry: a response string, or {"error": "..."} for a failed call. The guard's Host fields are
// json.RawMessage, so the two-stage decode happens here.
type serviceAnswer struct {
	Response string
	Err      error
}

func (a *serviceAnswer) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("a service answer must be a string or {\"error\": \"...\"}, not null")
	}
	var response string
	if json.Unmarshal(raw, &response) == nil {
		a.Response = response
		return nil
	}
	var failure struct {
		Error string `json:"error"`
	}
	if err := strictJSON(raw, &failure); err != nil {
		return fmt.Errorf("a service answer must be a string or {\"error\": \"...\"}: %w", err)
	}
	a.Err = errors.New(failure.Error)
	return nil
}

// fetchAnswer is one host.fetch entry: {"error": "..."} for a failed fetch, or the reply document the worker's Fetcher returns, {"status": N,
// "headers": {...}, "body": "..."}. A bare string is refused, because every fetch binding decodes a typed result that requires `status`: a string
// answer would be `raised` by the decode whether or not it was truncated, and the case could not tell the two apart. All three members are
// required for the same reason, and Response is the document re-marshalled in FetchAnswer's field order.
type fetchAnswer struct {
	Response string
	Err      error
}

func (a *fetchAnswer) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("a fetch answer must be a reply document or {\"error\": \"...\"}, not null")
	}
	var failure struct {
		Error string `json:"error"`
	}
	if strictJSON(raw, &failure) == nil && failure.Error != "" {
		a.Err = errors.New(failure.Error)
		return nil
	}
	var reply struct {
		Status  *int              `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    *string           `json:"body"`
	}
	if err := strictJSON(raw, &reply); err != nil {
		return fmt.Errorf("a fetch answer must be a reply document {\"status\", \"headers\", \"body\"} or {\"error\": \"...\"}: %w", err)
	}
	if reply.Status == nil || reply.Headers == nil || reply.Body == nil {
		return fmt.Errorf("a fetch reply document needs all of status, headers and body: a bare or partial answer is refused by every binding's typed decode, so it could not say whether the answer was truncated")
	}
	out, err := json.Marshal(struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    string            `json:"body"`
	}{*reply.Status, reply.Headers, *reply.Body})
	if err != nil {
		return err
	}
	a.Response = string(out)
	return nil
}

// scheduleSeed is one host.schedules entry, named for the fields the guest's cron_list view shows (engine/schedules.go cronScheduleView). Input is
// the stored input text, verbatim: the view carries it unparsed, which is why a sized input sizes the whole list.
type scheduleSeed struct {
	WorkflowName string `json:"workflow_name"`
	CronExpr     string `json:"cron_expr"`
	Input        string `json:"input"`
}

func parseHost(h guard.Host) (hostBlock, error) {
	var out hostBlock
	if len(h.Signals) != 0 {
		if err := strictJSON(h.Signals, &out.Signals); err != nil {
			return out, fmt.Errorf("host.signals: %w", err)
		}
		out.Signal = true
	}
	if len(h.Script) != 0 {
		if err := strictJSON(h.Script, &out.Script); err != nil {
			return out, fmt.Errorf("host.script: %w", err)
		}
		out.Update = len(out.Script.Updates) != 0
	}
	if len(h.Service) != 0 {
		if err := strictJSON(h.Service, &out.Service); err != nil {
			return out, fmt.Errorf("host.service: %w", err)
		}
	}
	if len(h.Plugin) != 0 {
		if err := strictJSON(h.Plugin, &out.PluginAnswers); err != nil {
			return out, fmt.Errorf("host.plugin: %w", err)
		}
		for key := range out.PluginAnswers {
			plug, fn, ok := strings.Cut(key, "/")
			switch {
			case !ok || fn == "":
				return out, fmt.Errorf("host.plugin: key %q is not \"<plugin>/<function>\"", key)
			case plug != PluginName:
				return out, fmt.Errorf("host.plugin: key %q names plugin %q, but the runner registers functions only under %q", key, plug, PluginName)
			case slices.Contains([]string{PluginEcho, PluginFail, PluginChunks, PluginClaim}, fn):
				return out, fmt.Errorf("host.plugin: key %q is one of the runner's canned functions; give the answer a function of its own", key)
			}
		}
		out.Plugin = true
	}
	if len(h.Fetch) != 0 {
		if err := strictJSON(h.Fetch, &out.FetchAnswers); err != nil {
			return out, fmt.Errorf("host.fetch: %w", err)
		}
		for key := range out.FetchAnswers {
			if method, url, ok := strings.Cut(key, " "); !ok || method == "" || url == "" {
				return out, fmt.Errorf("host.fetch: key %q is not \"<METHOD> <url>\"", key)
			}
		}
		out.Fetcher = true
	}
	if len(h.Schedules) != 0 {
		if err := strictJSON(h.Schedules, &out.Schedules); err != nil {
			return out, fmt.Errorf("host.schedules: %w", err)
		}
		for id, seed := range out.Schedules {
			if id == "" || seed.WorkflowName == "" || seed.CronExpr == "" {
				return out, fmt.Errorf("host.schedules: schedule %q needs a non-empty id, workflow_name and cron_expr", id)
			}
		}
		out.WorkflowStore = true
	}
	for _, s := range h.Stores {
		switch s {
		case "update":
			out.Update = true
		case "signal":
			out.Signal = true
		case "signal-failing":
			out.Signal, out.SignalFailing = true, true
		case "no-caller":
			out.NoCaller = true
		case "workflow-store":
			out.WorkflowStore = true
		case "fetcher":
			out.Fetcher = true
		case "plugin":
			out.Plugin = true
		case "claim-late":
			out.Plugin, out.ClaimLate = true, true
		case "claim-late-2":
			out.Plugin, out.ClaimLate, out.ClaimLateTwice = true, true, true
		case "lock":
			out.Lock = true
		case "no-promise-store":
			out.NoPromiseStore = true
		default:
			return out, fmt.Errorf("host.stores: %q is not a store the runner has (update, signal, signal-failing, no-caller, workflow-store, fetcher, plugin, claim-late, claim-late-2, lock, no-promise-store)", s)
		}
	}
	if out.NoCaller && len(out.Service) != 0 {
		// A case with no caller cannot answer a service call; silently dropping host.service would measure neither the response nor its absence.
		return out, fmt.Errorf("host.stores: no-caller and host.service are contradictory: the case configures a caller it also says it has none of")
	}
	return out, nil
}

func strictJSON(raw []byte, dst any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(dst)
}

// callFamilyStep names the first step (of any depth) whose op reaches the engine's service caller, or "" if none does. Those are the ops
// `no-caller` cannot run: the engine dereferences the caller it left nil.
func callFamilyStep(steps []guard.Step) string {
	for _, s := range steps {
		switch s.Op {
		case "call", "service", "call_retry", "call_heartbeat":
			return s.Op
		}
		if op := callFamilyStep(s.Body); op != "" {
			return op
		}
	}
	return ""
}

// stores is the set of boundary fakes one run is built over. A non-wake tuple builds a set per half (a replay against a used fake measures the
// fake, replay.go's RunReplay comment); a wake tuple builds ONE set, runs the fresh half on it, applies the wake to it, and replays against it,
// which is the whole point of the mode: a promise settled between the two runs has to be visible to the replay.
type stores struct {
	Promises      *PromiseStore
	Children      *ChildStore
	Signals       *SignalStore
	Updates       *UpdateStore
	WorkflowStore *WorkflowStore
	Fetcher       *Fetcher
	Plugins       *Plugins
	Locks         *LockStore
	Log           *AccessLog
}

// newStores builds the fakes the case selects, over one access log. It seeds nothing: fixture does that, and a wake pair seeds once.
func (e *Env) newStores(block hostBlock, seeds []SeedSpec) *stores {
	st := &stores{Log: &AccessLog{}, Children: NewChildStore()}
	st.Children.DropCompletedAt = e.DropCompletedAt
	if !block.NoPromiseStore {
		st.Promises = NewPromiseStore("w")
	}
	if block.Signal {
		st.Signals = NewSignalStore()
		st.Signals.FailAll = block.SignalFailing
		for _, d := range block.Signals.Deliveries {
			st.Signals.Deliver(d.Name, d.Payload)
		}
		if block.Signals.Cancel != "" {
			st.Signals.SeedCancel(block.Signals.Cancel)
		}
	}
	if block.Update {
		st.Updates = NewUpdateStore()
		for _, u := range block.Script.Updates {
			st.Updates.Enqueue(u.RequestID, u.Name, u.Payload)
		}
	}
	if block.WorkflowStore {
		st.WorkflowStore = NewWorkflowStore()
		for id, seed := range block.Schedules {
			st.WorkflowStore.seedSchedule(engine.Schedule{Name: id, DefName: seed.WorkflowName, CronExpression: seed.CronExpr, Input: json.RawMessage(seed.Input), Timezone: "UTC"})
		}
	}
	if block.Fetcher {
		st.Fetcher = NewFetcher()
		for key, a := range block.FetchAnswers {
			if a.Err != nil {
				if st.Fetcher.Fail == nil {
					st.Fetcher.Fail = make(map[string]error)
				}
				st.Fetcher.Fail[key] = a.Err
				continue
			}
			if st.Fetcher.Responses == nil {
				st.Fetcher.Responses = make(map[string]string)
			}
			st.Fetcher.Responses[key] = a.Response
		}
	}
	if block.Plugin {
		st.Plugins = NewPlugins()
		// One not-found claim first, so the engine's claim/register/re-claim loop runs and the resumable wait can answer code 9: with a
		// found-on-the-first-claim fake the loop returns the event before it ever registers, and a case crediting the loop's re-entry would be
		// crediting something that never happened.
		if block.ClaimLate {
			st.Plugins.ClaimFoundAfter = 1
		}
		if block.ClaimLateTwice {
			st.Plugins.ClaimFoundAfter = 2
		}
		for key, a := range block.PluginAnswers {
			_, fn, _ := strings.Cut(key, "/")
			st.Plugins.answer(fn, a)
		}
	}
	// A lock store is selected by host.stores or implied by any lock: seed: a case that seeds a held key means to run against it.
	if block.Lock || slices.ContainsFunc(seeds, func(s SeedSpec) bool { return s.Kind == "lock" }) {
		st.Locks = NewLockStore()
	}
	return st
}

// fixture builds the Input of one run of a case: the seeds written and read back, the stores the case selects. A seed that cannot be read back is
// UNMEASURED and the run never starts.
func (e *Env) fixture(ctx context.Context, caseID string, h guard.Host, args json.RawMessage, nonce string, extra []engine.EngineOption) (Input, *Unmeasured, error) {
	block, err := parseHost(h)
	if err != nil {
		return Input{}, nil, err
	}
	seeds, err := ParseSeeds(h.SeedValues)
	if err != nil {
		return Input{}, nil, err
	}
	for i := range seeds {
		seeds[i].ID = seedID(caseID, seeds[i])
	}
	return e.fixtureOver(ctx, block, caseID, seeds, args, nonce, extra, e.newStores(block, seeds), true)
}

// fixtureOver is fixture over a store set the caller owns: the wake pair's shared set, which is seeded once, or a set newStores just built. The
// caller passing its own set is what lets the wake half see the fresh half's stores; seed says whether this run writes the seeds, and the wake
// pair's replay half passes false because re-applying a seed would put a `running` child back over the `completed` row the wake wrote.
func (e *Env) fixtureOver(ctx context.Context, block hostBlock, caseID string, seeds []SeedSpec, args json.RawMessage, nonce string, extra []engine.EngineOption, st *stores, seed bool) (Input, *Unmeasured, error) {
	if block.NoCaller {
		// no-caller is a free-form host.stores entry, so the refusal belongs beside the caller it removes. A case that selects it and then runs a
		// call-family step reaches engine/idempotency.go's `s.engine.caller.Call` with a nil interface and PANICS inside the host call, which is not
		// the UNMEASURED-by-name a bad case deserves. The script is read from the fixture's own args rather than the case's steps because the d0
		// scaffold prepends and appends `service` steps of its own (RunTuple), and those reach the same nil caller.
		var script struct {
			Steps []guard.Step `json:"steps"`
		}
		if err := json.Unmarshal(args, &script); err == nil {
			if op := callFamilyStep(script.Steps); op != "" {
				return Input{}, nil, fmt.Errorf("host.stores: no-caller cannot run a %q step: the engine would call a nil service caller (engine/idempotency.go)", op)
			}
		}
	}
	in := Input{Nonce: nonce, Args: args, Extra: extra, Promises: st.Promises, Children: st.Children, Signals: st.Signals,
		Updates: st.Updates, WorkflowStore: st.WorkflowStore, Fetcher: st.Fetcher, Plugins: st.Plugins, Locks: st.Locks, Log: st.Log,
		NoPromiseStore: block.NoPromiseStore, ReturnsWord: e.ReturnsWord, FlagSources: e.Sources}
	if !block.NoCaller {
		caller := &RecordingCaller{Fail: map[string]error{}}
		for key, answer := range block.Service {
			if answer.Err != nil {
				caller.Fail[key] = answer.Err
			} else {
				if caller.Responses == nil {
					caller.Responses = map[string]string{}
				}
				caller.Responses[key] = answer.Response
			}
		}
		in.Caller = caller
	} else {
		in.NoCaller = true
	}
	// The read-back is the last thing before the run, and it belongs with the seeding: the wake pair's first fixture writes the seeds and reads
	// them back; its second runs against the same stores AFTER the wake has settled them, where reading the declared state back would report a
	// promise the wake resolved as "read back resolved, declared pending". The declared state was verified before the wake ran.
	if seed {
		if err := Apply(seeds, st.Promises, st.Children, st.Locks); err != nil {
			return in, &Unmeasured{err.Error()}, nil
		}
		if u := Verify(ctx, seeds, st.Promises, st.Children, st.Locks, ReadBackOptions{SkipInstantCheck: e.SkipInstantCheck}); u != nil {
			return in, u, nil
		}
	}
	return in, nil, nil
}

// scriptInput is the guest's whole input: the nonce and the step list. No `want` crosses.
func scriptInput(nonce string, noBrackets bool, steps []guard.Step) json.RawMessage {
	return mustJSON(map[string]any{"nonce": nonce, "noBrackets": noBrackets, "steps": steps})
}

func seedNames(h guard.Host) map[string]bool {
	out := make(map[string]bool)
	for key := range h.SeedValues {
		_, name, _ := strings.Cut(key, ":")
		out[name] = true
	}
	return out
}

// ParseOutcomes reads the guest's result. A run that stopped has no result and so no outcomes: that is not an error, it is a stop.
func ParseOutcomes(result string) ([]GuestOutcome, error) {
	if strings.TrimSpace(result) == "" {
		return nil, nil
	}
	var wire struct {
		Outcomes []GuestOutcome `json:"outcomes"`
	}
	if err := json.Unmarshal([]byte(result), &wire); err != nil {
		return nil, fmt.Errorf("the guest's result is not an outcome list: %w", err)
	}
	return wire.Outcomes, nil
}

// observation is one run seen through the guard's vocabulary.
type observation struct {
	obs      Observed
	steps    []guard.ScriptStep
	outcomes []GuestOutcome
	tokens   guard.TokenResult
}

func (e *Env) observe(obs Observed, steps []guard.Step) (observation, error) {
	o := observation{obs: obs, steps: flatten(steps)}
	var err error
	if o.outcomes, err = ParseOutcomes(obs.Result); err != nil {
		return o, err
	}
	o.tokens = guard.BuildTokens(e.Tree, e.SDK, o.steps, obs.Raw)
	return o, nil
}

func (o observation) stepResults() []guard.StepResult {
	byPath := make(map[string]GuestOutcome, len(o.outcomes))
	for _, g := range o.outcomes {
		byPath[g.Path] = g
	}
	out := make([]guard.StepResult, 0, len(o.steps))
	for _, s := range o.steps {
		r := guard.StepResult{Path: s.Path, Op: s.Op}
		if g, ok := byPath[s.Path]; ok {
			r.Outcome, r.Code, r.Retryable, r.Text = g.Kind, g.Code, g.Retryable, g.Text
		}
		out = append(out, r)
	}
	return out
}

// RunTuple runs one tuple of E and returns its result with the evidence the aggregate re-derives from. It never panics on a bad case: a case it cannot
// run is UNMEASURED, by name. Credits are applied afterwards by ApplyCredits, because an SDK-side refusal needs the whole leg.
func (e *Env) RunTuple(ctx context.Context, t guard.Tuple) guard.TupleResult {
	tr := guard.TupleResult{Tuple: t}
	unmeasured := func(reason string) guard.TupleResult {
		tr.Status, tr.Reason = guard.StatusUnmeasured, reason
		return tr
	}
	c, row, ok := e.caseOf(t)
	if !ok {
		return unmeasured(fmt.Sprintf("tuple %s names no case of tests/hostcalls/cases/%s.json", t, t.Call))
	}
	// A case that names a limit sizes its run: the `$fill` directives become literals, and the engine ceiling is set for the whole tuple (the fresh run,
	// its replay and a scaffold's runs alike) and restored when RunTuple returns by ANY path.
	c, err := expandCase(c)
	if err != nil {
		return unmeasured(err.Error())
	}
	restore, err := setLimit(c.Limit)
	if err != nil {
		return unmeasured(err.Error())
	}
	defer restore()
	nonce := Nonce(t)
	// freshSteps is the case's own script; steps is the script this tuple runs, which the replay variant replaces when the case states one
	// (section 3.5). The two are kept apart because the fresh half of a replay tuple always runs freshSteps: a run observed against a script it
	// did not run is mislabelled exactly where the two lists differ.
	freshSteps := c.Steps
	steps := freshSteps
	switch t.Mode {
	case "d0":
		if row.DSlot == nil || len(c.Steps) != 1 {
			return unmeasured("a d0 case is one call under test (step x) and its call's d_slot")
		}
		steps = []guard.Step{
			{Op: "defer", Body: []guard.Step{serviceStep("cleanup")}},
			c.Steps[0],
			serviceStep("after"),
		}
		freshSteps = steps
	case "g1", "g2", "h", "d0reg":
		// The scaffold modes build their script from the case's single X step (section 3.6). A case states the call; the scaffold states
		// only where it sits.
		if len(c.Steps) != 1 {
			return unmeasured(fmt.Sprintf("a %s case is one call under test (step x): the scaffold builds the script around it", t.Mode))
		}
		script, err := ScaffoldScript(t.Mode, c.Steps[0])
		if err != nil {
			return unmeasured(err.Error())
		}
		steps = script
		freshSteps = steps
	case "replay":
		if c.Replay != nil && c.Replay.Steps != nil {
			steps = c.Replay.Steps
		}
	case "fresh", "wake":
		// A wake tuple runs the case's own script twice: fresh, and again over the history the fresh run wrote once the wake block has settled the
		// objects it suspended on. There is no replay variant to run, so `replay.steps` does not apply.
	default:
		return unmeasured(fmt.Sprintf("mode %s is not one the runner has (fresh, replay, wake, d0, g1, g2, h, d0reg)", t.Mode))
	}
	freshSteps, _, err = substituteHandles(freshSteps, c.ID, seedNames(c.Host))
	if err != nil {
		return unmeasured(err.Error())
	}
	steps, handles, err := substituteHandles(steps, c.ID, seedNames(c.Host))
	if err != nil {
		return unmeasured(err.Error())
	}
	mk := func(script []guard.Step, extra ...engine.EngineOption) (func() Input, *Unmeasured, error) {
		// The first fixture answers whether the case can run at all (a seed that cannot be read back is UNMEASURED); each run then builds its own.
		if _, u, err := e.fixture(ctx, c.ID, c.Host, scriptInput(nonce, false, script), nonce, extra); err != nil || u != nil {
			return nil, u, err
		}
		return func() Input {
			in, _, _ := e.fixture(ctx, c.ID, c.Host, scriptInput(nonce, false, script), nonce, extra)
			return in
		}, nil, nil
	}
	var (
		primary observation
		fresh   observation
		run     ReplayRun
		expect  ReplayMode
		// The scaffold modes' expectations, built from the signaled template generators and never from the case's want.trace.
		scXPath    string
		scXOp      string
		scTemplate []string
		scEffects  guard.Effects
	)
	switch t.Mode {
	case "d0":
		build, u, err := mk(steps, engine.WithDeferPhase())
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		obs, err := Run(ctx, e.Wasm, build())
		if err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(obs, steps); err != nil {
			return unmeasured(err.Error())
		}
		fresh = primary
	case "g1", "h":
		var extra []engine.EngineOption
		if t.Mode == "h" {
			// Arm H: a defer segment with an empty history (engine/defer_suspension_rule_test.go:102-106).
			extra = append(extra, engine.WithDeferPhase())
		}
		build, u, err := mk(steps, extra...)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		obs, err := Run(ctx, e.Wasm, build())
		if err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(obs, steps); err != nil {
			return unmeasured(err.Error())
		}
		fresh = primary
	case "g2":
		// Arm G2: the wake of a g1 history with the clock an hour on (engine/defer_suspension_rule_test.go:113-118). The g2 rules clear the
		// wake replay mode's replay-block requirements, which a g2 case does not meet; they do not relax the wake mode itself.
		run, u, err := e.runWakeRules(ctx, c, steps, nonce, g2ModeRules, g2ClockMs)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		if fresh, err = e.observe(run.Fresh, steps); err != nil {
			return unmeasured(err.Error())
		}
		if fresh.obs.Suspension == nil {
			// A step the guest has no binding for never reaches the host, so the run completes. That is the `unsupported` verdict below, not a
			// replay that "never waited": only a completed run with every step supported is the unmeasured case.
			if len(e.unsupportedSteps(t, c, fresh)) == 0 {
				return unmeasured("arm G2: the fresh half completed instead of suspending, so the replay resumed a run that never waited")
			}
			primary = fresh
		} else if primary, err = e.observe(run.Replay, steps); err != nil {
			return unmeasured(err.Error())
		}
	case "d0reg":
		run, u, err := e.runD0Reg(ctx, c, steps, nonce)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		if fresh, err = e.observe(run.Fresh, steps); err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(run.Replay, steps); err != nil {
			return unmeasured(err.Error())
		}
	case "fresh":
		build, u, err := mk(steps)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		obs, err := Run(ctx, e.Wasm, build())
		if err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(obs, steps); err != nil {
			return unmeasured(err.Error())
		}
		fresh = primary
	case "replay":
		expect, err = replayMode(c.Replay)
		if err != nil {
			return unmeasured(err.Error())
		}
		if expect == Diverge && (c.Replay == nil || c.Replay.Steps == nil) {
			return unmeasured("a diverge replay needs replay.steps: the variant that swaps the recorded call")
		}
		freshBuild, u, err := mk(freshSteps)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		replayBuild, u, err := mk(steps)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		var alter func([]engine.EventRecord) []engine.EventRecord
		if expect == Diverge {
			// The variant is the replay script, so the recorded history is replayed unchanged and the engine reports the mismatch between the call
			// recorded there and the one the variant asks for. An identity alteration keeps RunReplay's "diverge needs one" rule honest.
			alter = func(h []engine.EventRecord) []engine.EventRecord { return h }
		}
		if run, err = RunReplay(ctx, e.Wasm, freshBuild, replayBuild, expect, alter); err != nil {
			return unmeasured(err.Error())
		}
		if fresh, err = e.observe(run.Fresh, freshSteps); err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(run.Replay, steps); err != nil {
			return unmeasured(err.Error())
		}
	case "wake":
		run, u, err := e.runWake(ctx, c, steps, nonce)
		if err != nil {
			return unmeasured(err.Error())
		}
		if u != nil {
			return unmeasured(u.Reason)
		}
		if fresh, err = e.observe(run.Fresh, steps); err != nil {
			return unmeasured(err.Error())
		}
		if primary, err = e.observe(run.Replay, steps); err != nil {
			return unmeasured(err.Error())
		}
	}
	tr.Steps, tr.Raw, tr.Tokens = primary.stepResults(), primary.obs.Raw, primary.tokens.Tokens
	for _, msg := range primary.tokens.Errors {
		tr.Reason += msg + "; "
	}

	// A `$from` that named a step that did not end ok measured nothing about the step that took it.
	for _, g := range primary.outcomes {
		if g.Kind == guard.Raised && g.Text != nil {
			if path, ok := strings.CutPrefix(*g.Text, "cleat-hostcalls: $from "); ok {
				path, _, _ = strings.Cut(path, " ")
				u := ResolveFrom(primary.stepResults(), path)
				if u == nil {
					u = &Unmeasured{fmt.Sprintf("`$from %s` is not ok", path)}
				}
				return unmeasured(u.Reason)
			}
		}
	}

	// unsupported is a step's status first. Once it is established, no want-side assertion is evaluated: ApplyUnsupported alone decides unsupported
	// against fail, so a deliberately wrong `want` still reports unsupported (section 3.4).
	unsupported := e.unsupportedSteps(t, c, primary)
	if len(unsupported) == 0 && t.Mode == "replay" {
		// The recorded half decides too: a step the guest has no binding for recorded nothing, so a replay that asks for another call (a diverge
		// variant) has nothing to diverge from, and its tuple measures nothing about the step.
		unsupported = e.unsupportedSteps(t, c, fresh)
	}
	if len(unsupported) != 0 {
		tr.Status = guard.StatusUnsupported
		tr.Reason = "unsupported: " + strings.Join(unsupported, "; ")
		return tr
	}
	for _, msg := range primary.tokens.Errors {
		tr.Failed = append(tr.Failed, departure("trace", msg))
	}
	// A divergence is the observation a diverge replay is about, so it is asserted rather than surfacing as an unexpected engine error. Any other
	// engine error is still a departure, a diverge case included.
	if primary.obs.Err != "" && !(expect == Diverge && strings.Contains(primary.obs.Err, divergenceMarker)) {
		tr.Failed = append(tr.Failed, departure("end", primary.obs.Err))
	}
	// The engine reports a divergence in one of two channels, and which one is a property of the call: a call whose adapter carries the message
	// writes it into the guest's buffer (durable-call, call_retry, call_heartbeat, create_promise), and one whose adapter carries only a code answers
	// error 1 with no text (send, schedule_invoke, signal, child_workflow*, resolve/reject_promise, run/start_detached). divergedWithoutText is the
	// second channel, measured from the outcomes: the step that succeeded on the recorded run did not succeed on the variant.
	if expect == Diverge && divergenceText(primary) == "" && !divergedWithoutText(fresh, primary) {
		tr.Failed = append(tr.Failed, departure("result", "the replay asked for a different call and the engine reported no divergence"))
	}
	if t.Mode == "d0" {
		tr.Failed = append(tr.Failed, e.checkD0(row, c, primary, handles)...)
	} else if scaffoldMode(t.Mode) {
		// The scaffold modes take their expected sequence from the template, never from want.trace: a case states the call and the scaffold
		// states the sequence, so a case-stated trace could not disagree with the run.
		var err error
		if scXPath, err = ScaffoldX(t.Mode); err != nil {
			return unmeasured(err.Error())
		}
		xStep, err := scaffoldX(t.Mode, steps)
		if err != nil {
			return unmeasured(err.Error())
		}
		scXOp = xStep.Op
		reason := ""
		switch t.Mode {
		case "g1", "h":
			pending, err := childPending(c)
			if err != nil {
				return unmeasured(err.Error())
			}
			if reason, err = ReasonOf(e.SDK, scXOp, xStep, pending); err != nil {
				return unmeasured(err.Error())
			}
		}
		switch t.Mode {
		case "g1":
			scTemplate, _, err = G1Template(scXOp, reason)
		case "g2":
			scTemplate, _, err = G2Template(scXOp)
		case "h":
			scTemplate, _, err = HTemplate(scXOp, reason)
		case "d0reg":
			scTemplate, _, err = D0RegTemplate(scXOp, d0RegReason)
		}
		if err != nil {
			return unmeasured(err.Error())
		}
		if scEffects, err = ScaffoldEffects(t.Mode); err != nil {
			return unmeasured(err.Error())
		}
		failed, u := e.checkScaffold(t, c, primary, handles, scXPath, scXOp, scTemplate, scEffects)
		if u != nil {
			return unmeasured(u.Reason)
		}
		tr.Failed = append(tr.Failed, failed...)
	} else {
		effects := effectsOf(c, t.Mode)
		// Section 3.5's counterpart to the effects check: an effect asserted on a boundary the runner does not record would compare against nothing, so the
		// tuple is UNMEASURED and never a pass on zero evidence.
		if u := Unrecorded(effects); len(u) != 0 {
			return unmeasured(strings.Join(u, "; "))
		}
		tr.Failed = append(tr.Failed, e.checkWant(t, c, steps, fresh, primary, effects, handles)...)
	}
	if surface := e.failureSurface(primary); len(surface) != 0 {
		tr.Failed = append(tr.Failed, surface...)
	}
	return e.settle(tr)
}

// replayMode maps a case's `replay.expect` onto the mode the runner runs (section 3.5). An absent block or an empty value is `recorded`; `wake` is
// the replay of a fresh run that suspended, which applyWake's settlement makes answer; anything else is named rather than silently run as a recorded
// replay.
func replayMode(r *guard.Replay) (ReplayMode, error) {
	if r == nil || r.Expect == "" || r.Expect == string(Recorded) {
		return Recorded, nil
	}
	switch r.Expect {
	case string(Reenter):
		return Reenter, nil
	case string(Diverge):
		return Diverge, nil
	case string(Wake):
		return Wake, nil
	}
	return "", fmt.Errorf("replay.expect %q is not recorded, reenter, diverge or wake", r.Expect)
}

// divergenceMarker is the engine's own wording for a replay that asked for something other than what was recorded (engine/durablecalls.go,
// engine/children.go). A diverge replay asserts this text rather than an error code, because the guest sees it as the failed call's message.
const divergenceMarker = "replay divergence"

// divergenceText is the engine's replay-divergence message from either half of a run's evidence: the guest sees it as the failed call's text, and a run
// that stopped on it carries it as the engine's own error.
func divergenceText(o observation) string {
	if strings.Contains(o.obs.Err, divergenceMarker) {
		return o.obs.Err
	}
	for _, g := range o.outcomes {
		if g.Text != nil && strings.Contains(*g.Text, divergenceMarker) {
			return *g.Text
		}
	}
	return ""
}

// divergedWithoutText is the divergence assertion for a call whose adapter carries no message. The evidence is the outcome pair at one step: the
// recorded run answered it `ok`, and the variant's replay raised it. A dispatch that records a code must record the divergence's own code 1
// (engine/replay_divergence.go's reportReplayDivergence packs a literal 1), so a variant that fails for another reason -- a typo'd argument refused
// as code 4 -- is not read as a divergence. A dispatch with no code is accepted because several of these adapters return a bare error word and record
// no code in the trace (run_detached, start_detached). Code 0 is accepted only for a component dispatch (`wit:` identity): a component call that
// returns result<..., call-failure> over a simple word records the call-failure's code, which is 0 (unclassified) where the core ABI records the
// word's 1, and durable-delete-cron is the first such call with no message to assert instead (cleat#5176). On the core ABI code 0 is the SUCCESS
// word (engine/wasmtime_hostbudget.go:240-241), so a core dispatch answering 0 is not evidence of a divergence (cleat#5176 review). The negative
// control is the whole reason the check is written this way: a diverge case whose variant is the recorded script replays `ok` at every step, so it
// still fails naming no divergence (TestDivergeReplayIsAsserted).
func divergedWithoutText(fresh, replay observation) bool {
	freshOut := make(map[string]GuestOutcome, len(fresh.outcomes))
	for _, g := range fresh.outcomes {
		freshOut[g.Path] = g
	}
	for _, g := range replay.outcomes {
		f, ok := freshOut[g.Path]
		if !ok || f.Kind != guard.OK || g.Kind != guard.Raised {
			continue
		}
		raised := true
		for _, d := range replay.tokens.Inside[g.Path] {
			if d.Kind != "dispatch" || d.ABICode == nil {
				continue
			}
			if *d.ABICode == 1 || (*d.ABICode == 0 && strings.HasPrefix(d.Identity, "wit:")) {
				continue
			}
			raised = false
		}
		if raised {
			return true
		}
	}
	return false
}

// effectsOf is the effects block a tuple asserts: the replay block's on a replay or wake tuple, the want block's otherwise (section 3.5). A nil
// block is not "no rule" — it is a case that named no boundary, so every access is unnamed and the tuple has still to be checked against nothing.
//
// A wake tuple reads its second half's accesses from replay.effects, because want.effects is the fresh half's block: the two halves make different
// accesses (the fresh one suspends, the wake answers), and one block cannot describe both. The wake arm refuses a wake case with no replay block
// (runWake), so the replay branch is always taken there and this never falls back to want.effects on a wake tuple.
func effectsOf(c guard.Case, mode guard.Mode) guard.Effects {
	if (mode == "replay" || mode == "wake") && c.Replay != nil {
		return c.Replay.Effects
	}
	return c.Want.Effects
}

// settle applies the ledger to a tuple's failed set and sets its status (section 7.5).
func (e *Env) settle(tr guard.TupleResult) guard.TupleResult {
	var entry *guard.LedgerEntry
	for i := range e.Tree.Ledger.Entries {
		if e.Tree.Ledger.Entries[i].Tuple() == tr.Tuple {
			entry = &e.Tree.Ledger.Entries[i]
		}
	}
	verdict := guard.MatchLedger(entry, tr.Failed)
	switch verdict.Status {
	case "pass":
		tr.Status = guard.StatusPass
	case "known":
		tr.Status, tr.Reason = guard.StatusKnown, verdict.Message
	default:
		tr.Status, tr.Reason = guard.StatusFail, verdict.Message
	}
	return tr
}

func departure(name string, observed any) guard.Departure {
	return guard.Departure{Assertion: name, Observed: mustJSON(observed)}
}

// unsupportedSteps names the steps whose binding the guest does not have: the guest's own `unsupported` outcome, or, for a run that stopped before it
// could write one, an X whose identity the module does not import (a module that does not import an identity cannot dispatch it, section 5.4).
func (e *Env) unsupportedSteps(t guard.Tuple, c guard.Case, o observation) []string {
	var out []string
	for _, g := range o.outcomes {
		if g.Kind == guard.Unsupported {
			out = append(out, fmt.Sprintf("op %s step %s (%s)", g.Op, g.Path, e.target(g.Op)))
		}
	}
	if len(out) == 0 {
		for _, s := range o.steps {
			// A step with no outcome of its own: every step of a run that stopped, and a step in a defer body, whose outcome the guest never writes
			// (only top-level steps have one) -- so a TypeScript g2 tuple, whose run completes, reads the same way as a stopped one.
			if slices.ContainsFunc(o.outcomes, func(g GuestOutcome) bool { return g.Path == s.Path }) {
				continue
			}
			target := e.target(s.Op)
			// A core module that does not import the identity cannot dispatch it (section 5.4). A component imports the whole world, so it has no
			// such signal (Imports is nil): its guest's own NoArm list says the op has no arm, so a defer-body step, which writes no outcome of
			// its own, opens and closes its bracket without a host call (cleat#5206 introduced it for C# defer_phase, which has an arm since).
			// NoArm is read on a core leg too (cleat#5424): a module can import an identity its guest has no arm for, because another arm reaches the
			// same import (Go's resumable arm calls HostCalls.WaitForEvent, so Go imports cleat_wait_for_event with no plain arm), and ArmImports
			// narrows only TypeScript. A NoArm op has no arm by definition, so a defer-body step of it that opened and dispatched nothing is the
			// no-arm case on either kind of leg.
			name, isCore := strings.CutPrefix(target, "core:")
			noImport := isCore && e.Imports != nil && !e.Imports[name]
			noArm := slices.Contains(NoArm[e.SDK], s.Op)
			if (noImport || noArm) && o.tokens.Inside[s.Path] != nil {
				out = append(out, fmt.Sprintf("op %s step %s (%s)", s.Op, s.Path, target))
			}
		}
	}
	return out
}

func (e *Env) failureSurface(o observation) []guard.Departure {
	surface := e.Tree.Inventory.SDKs[e.SDK].FailureSurface
	var out []guard.Departure
	for _, g := range o.outcomes {
		for field, present := range map[string]bool{"code": g.Code != nil, "retryable": g.Retryable != nil, "text": g.Text != nil} {
			if present && !slices.Contains(surface, field) {
				out = append(out, departure("outcome@"+g.Path+"."+field, fmt.Sprintf("field %s outside %s's failure surface", field, e.SDK)))
			}
		}
	}
	slices.SortFunc(out, func(a, b guard.Departure) int { return strings.Compare(a.Assertion, b.Assertion) })
	return out
}

// checkD0 compares a d0 run with the runner's template for the call's declared slot, and X's answer where the case states one.
// checkD0 compares a d0 run with the runner's template for the call's declared slot, and X's answer where the case states one. handles is what
// substituteHandles substituted per step path, for the handle_in comparison.
func (e *Env) checkD0(row guard.CallRow, c guard.Case, o observation, handles map[string][]string) []guard.Departure {
	var out []guard.Departure
	x := c.Steps[0].Op
	// A D0.suspends call ends the run with its own reason, so the terminal token is derived the way the g1 template's is (ReasonOf), from the step.
	reason := ""
	if row.DSlot.ID == "D0.suspends" {
		var err error
		if reason, err = ReasonOf(e.SDK, x, c.Steps[0], nil); err != nil {
			return []guard.Departure{departure("trace", "UNMEASURED: "+err.Error())}
		}
	}
	template, _, err := D0TemplateFor(*row.DSlot, x, reason)
	if err != nil {
		return []guard.Departure{departure("trace", err.Error())}
	}
	identity := map[string]string{"0": e.target("defer"), "1": e.target(x), "2": e.target("service"), "0.0": e.target("service")}
	observed, _ := e.dropPolls(o.tokens.Tokens, []guard.ScriptStep{{Path: d0XPath, Op: x}})
	verdict := CompareD0(template, observed, identity, e.Sources)
	switch verdict.Status {
	case "fail":
		out = append(out, departure("trace", verdict.Difference))
	case "unmeasured":
		out = append(out, departure("trace", "UNMEASURED: "+strings.Join(verdict.Reasons, "; ")))
	}
	for _, msg := range CheckStopSources(o.obs.Raw, e.Sources) {
		out = append(out, departure("trace", msg))
	}
	if services := keysOf(o.obs.Accesses, "service"); !slices.Equal(services, []string{"svc/cleanup"}) {
		out = append(out, departure("effects.service", services))
	}
	for path, want := range c.Want.Answer {
		got := e.answerOf(o, path)
		if got == nil {
			out = append(out, departure("answer@"+path, "no answer recorded for the dispatch"))
			continue
		}
		if !jsonEqual(*got, string(want)) {
			out = append(out, departure("answer@"+path, *got))
		}
	}
	// The d0 scaffold's X is at path 1, and checkD0 runs on the tuple whose case file states the `$handle` list, so the same comparison applies
	// here as on a fresh tuple. The seed ids a d0 case names are the case's own; the scaffold wraps it, it does not renumber it.
	out = append(out, checkHandleIn(c.ID, o, handles)...)
	return out
}

// checkHandleIn compares the handle each dispatch received with the `$handle` names the step's argument carried, in order and with its length
// (design section 5.4's handle_in). The names are mapped through SeedID, which is what the guest was given, so the comparison is against the ids
// the case's seeds own and not against the raw argument. A step that named no handle is not compared, and a dispatch that recorded no HandleIn is
// not compared either: a call whose parameter is not a handle has none, and the trace records one only for the identities hostCallHandle lists.
//
// A step that names handles in two different argument values has no defined order (the engine reads one handle or one list per dispatch), and the
// runner refuses it by name rather than comparing against a guess.
func checkHandleIn(caseID string, o observation, handles map[string][]string) []guard.Departure {
	var out []guard.Departure
	for _, path := range slices.Sorted(maps.Keys(handles)) {
		names := handles[path]
		want := make([]string, len(names))
		for i, name := range names {
			want[i] = SeedID(caseID, name)
		}
		var got []string
		seen := false
		for _, d := range o.tokens.Inside[path] {
			if d.Kind != "dispatch" || len(d.HandleIn) == 0 {
				continue
			}
			if seen && !slices.Equal(got, d.HandleIn) {
				return append(out, departure("handle_in@"+path, map[string]any{
					"reason": "the step's dispatches received different handle lists", "want": want, "got": d.HandleIn}))
			}
			got, seen = d.HandleIn, true
		}
		if !seen {
			continue
		}
		if !slices.Equal(got, want) {
			// `want` beside `got`, and the index they first diverge at: the contract's wrong-member control asks the failure to name index 1, and a
			// departure carrying only the observed list makes the reader re-derive the expected one from the case file and diff by eye. The index is
			// the first position where they differ, or the shorter list's length when one is a prefix of the other (a length-only mismatch).
			out = append(out, departure("handle_in@"+path, map[string]any{
				"reason": "the dispatch received a different handle list", "want": want, "got": got, "index": firstDifferingIndex(want, got)}))
		}
	}
	return out
}

// firstDifferingIndex is the first position at which two handle lists differ, or the shorter list's length when one is a prefix of the other. It is
// what a `handle_in` departure names so a reader can go straight to the slot the case got wrong.
func firstDifferingIndex(want, got []string) int {
	for i := 0; i < len(want) && i < len(got); i++ {
		if want[i] != got[i] {
			return i
		}
	}
	return min(len(want), len(got))
}

// answerOf is answerAt for the step's own dispatch. A K2 binding that polls for updates first (pollingOps) puts a `cleat_poll_update` dispatch inside
// the step's bracket ahead of its target, and that poll's answer is `""`; answerAt returns the first answer in the bracket, so on such a binding it
// read the poll's. The step's target identity (the declared op's, on this ABI) is the dispatch whose answer is X's. An op with no target on this ABI,
// or a bracket holding no dispatch of it, falls back to answerAt, which is what every step read before.
func (e *Env) answerOf(o observation, path string) *string {
	for _, s := range o.steps {
		if s.Path != path {
			continue
		}
		if target := e.target(s.Op); target != "" {
			for _, d := range o.tokens.Inside[path] {
				if d.Kind == "dispatch" && d.Identity == target && d.Answer != nil {
					return d.Answer
				}
			}
		}
		break
	}
	return answerAt(o, path)
}

// answerAt is the answer the host handed the guest for the dispatch inside step `path`, read from the trace because a stopped run writes no outcomes.
func answerAt(o observation, path string) *string {
	for _, d := range o.tokens.Inside[path] {
		if d.Kind == "dispatch" && d.Answer != nil {
			return d.Answer
		}
	}
	return nil
}

// dropEmptyHostDrain removes a `drain host` that is followed directly by `end suspended continue_as_new`: a host drain that ran no body. Whether the host drains at all
// after a continue-as-new depends on the ABI, not on the call. A component guest always exports its defer runner, and the host calls it when the
// suspension is a continue-as-new (engine/component_cgo.go:2120), so the trace carries `drain host` even when no defer was registered; a core guest runs
// its own drain and reports it with cleat_defer_phase, which is an ambient dispatch and not a token. Measured 2026-12-22 (cleat#4193 S4d), the same case
// on both legs: Go `1 service stop`, `end suspended continue_as_new`; Python `1 service stop`, `drain host`, `end suspended continue_as_new`. One literal
// cannot state both, and a drain that ran nothing says nothing about the call. It is applied to want.trace only: the scaffold templates state their
// drains, and a drain with a body (`drain host`, `open 0.0`, ...) is never dropped. It is limited to the continue-as-new end because the engine drains
// after any other suspension only in a defer segment (engine/component_cgo.go:2118); an empty drain before `end suspended sleep` would be draining after an
// ordinary suspension, the early cleanup of cleat#4194, and must stay visible.
func dropEmptyHostDrain(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	for i, tok := range tokens {
		if tok == "drain host" && i+1 < len(tokens) && tokens[i+1] == "end suspended continue_as_new" {
			continue
		}
		out = append(out, tok)
	}
	return out
}

// traceTokenMatches compares one expected trace token with the observed one. The one tolerated asymmetry is the ABI code, and it is DIRECTIONAL: an
// expected token that states no `code=` accepts whatever code the observed token carries, because the two ABIs do not agree on where -- or whether --
// a code is recorded. Measured 2026-12-19: durable-call-retry/retry/max-attempts-refused has core `0 call_retry` and component `0 call_retry code=4`
// (both outcomes code 4); the divergence and signal-delivery-failure tuples have code 1/3 on the Go ABI and no code at all on the component ABI, which
// is why those case files state none and assert the outcome instead. An expected token that states `code=N` requires exactly that code, so a case
// that writes the word-encoding -- the poll answer bit, the update-found status word, the not-recorded answer -- still asserts it. Every other field
// (`refused`, `stop`, `suspends`) is compared exactly, stated or not.
//
// The old rule stripped `code=` from BOTH sides, which made the code assertion inert everywhere: durable-poll-cancellation/cancelled (code=1),
// durable-poll-update/delivers-a-pending-request (code=256) and side-effect-recorded/lookup-then-write (code=2) carry their only code assertion in
// the trace, so stripping it left cleat#5145's recordWordCode fix unchecked. A stated code is an assertion; write it only when both ABIs record it.
func traceTokenMatches(want, got string) bool {
	if hasCodeFlag(want) {
		return want == got
	}
	return want == stripCodeFlag(got)
}

// hasCodeFlag reports whether a trace token states an ABI code.
func hasCodeFlag(tok string) bool {
	for _, f := range strings.Fields(tok) {
		if strings.HasPrefix(f, "code=") {
			return true
		}
	}
	return false
}

// firstTraceDifference is guard.FirstDifference with the directional token comparison above, and the same wording so a departure reads as it always has.
func firstTraceDifference(want, got []string) string {
	for i := 0; i < max(len(want), len(got)); i++ {
		switch {
		case i >= len(got):
			return fmt.Sprintf("the trace ended where the sequence has `%s`", want[i])
		case i >= len(want):
			return fmt.Sprintf("`%s` where the sequence ends", got[i])
		case !traceTokenMatches(want[i], got[i]):
			return fmt.Sprintf("`%s` where the sequence has `%s`", got[i], want[i])
		}
	}
	return ""
}

// stripCodeFlag removes a `code=N` field from one token, leaving the brackets and the other flags.
func stripCodeFlag(tok string) string {
	fields := strings.Fields(tok)
	kept := fields[:0:0]
	for _, f := range fields {
		if strings.HasPrefix(f, "code=") {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

// checkWant evaluates want.* of a fresh, replay or wake tuple. steps is the script the tuple ran (the replay variant's when the case states one). primary is the run the tuple is about; fresh is the fresh run of the same tuple (the
// same observation for a fresh tuple); effects is the block effectsOf chose for the tuple's mode, never nil; handles is what substituteHandles
// substituted per step path.
func (e *Env) checkWant(t guard.Tuple, c guard.Case, steps []guard.Step, fresh, primary observation, effects guard.Effects, handles map[string][]string) []guard.Departure {
	var out []guard.Departure
	mode := t.Mode
	if trace, ok := c.Want.Trace[mode]; ok {
		if trace.AliasFresh {
			trace.Sequence = c.Want.Trace["fresh"].Sequence
		}
		want, errs := guard.ResolveSequence(e.Tree, e.abi(), trace.Sequence)
		for _, msg := range errs {
			out = append(out, departure("trace", msg))
		}
		// The update poll a K2 binding dispatches inside its own step is per SDK and per op, and this sequence is one literal for both legs, so the
		// comparison drops it (pollingOps). It is silent on a pass: checkWant has no note channel (results.go), and no want.trace names the poll.
		observed, _ := e.dropPolls(primary.tokens.Tokens, flatten(steps))
		observed = dropEmptyHostDrain(observed)
		if d := firstTraceDifference(want, observed); d != "" {
			out = append(out, departure("trace", d))
		}
	}
	// A wake case's fresh half is the stopped run: it ends suspended with no outcomes. The outcomes a wake case states are the wake's (the resumed
	// wait's answer, section 3.5), so the fresh tuple does not compare them; want.trace.fresh asserts that half's suspension.
	if len(c.Want.Outcomes) != 0 && !(mode == "fresh" && c.Replay != nil && c.Replay.Expect == string(Wake) && primary.obs.Suspension != nil) {
		out = append(out, e.checkOutcomes(c, fresh, primary, mode)...)
	}
	out = append(out, checkHandleIn(c.ID, primary, handles)...)
	out = append(out, e.checkPairs(primary)...)
	out = append(out, checkEffectsWith(effects, unorderedOf(c, mode), primary.obs.Accesses)...)
	for _, msg := range Unnamed(primary.obs.Accesses, effects) {
		out = append(out, departure("effects."+strings.Fields(strings.TrimPrefix(msg, "boundary "))[0], msg))
	}
	if s := c.Want.Suspended; s != nil {
		suspended := primary.obs.Suspension != nil
		reason := ""
		if suspended {
			reason = primary.obs.Suspension.Reason
		}
		if s.ReasonContains == "" && suspended || s.ReasonContains != "" && !strings.Contains(reason, s.ReasonContains) {
			out = append(out, departure("suspended", map[string]any{"suspended": suspended, "reason": reason}))
		}
	}
	for i, want := range c.Want.History {
		out = append(out, checkHistory(i, want, primary.obs.History)...)
	}
	return out
}

// checkPairs asserts the resumable wait's forwarded pair (design section 5.4, credit I.deadline-unchanged): every target dispatch after a re-entry
// (one that answered code 9) carries a pair_in equal to the re-entry's pair_out, deadline and attempt. The op is resolved through the op table, so
// the target is the one the call table gives the ABI, and the comparison is guard.ForwardedPairs' rather than a second spelling of it.
//
// A step whose op has no target on this ABI, or that dispatched no target, has nothing to compare and is skipped: the trace's token comparison
// already names a dispatch of an identity the case did not expect.
func (e *Env) checkPairs(o observation) []guard.Departure {
	var out []guard.Departure
	seen := make(map[string]bool)
	for _, s := range o.steps {
		if seen[s.Path] {
			continue
		}
		seen[s.Path] = true
		if s.Op != "wait_for_event_resumable" {
			continue
		}
		target := e.target(s.Op)
		if target == "" {
			continue
		}
		for _, msg := range guard.ForwardedPairs(o.tokens.Inside[s.Path], target) {
			out = append(out, departure("pair_in@"+s.Path, msg))
		}
	}
	return out
}

func checkHistory(i int, want map[string]json.RawMessage, history []engine.EventRecord) []guard.Departure {
	var n int
	if raw, ok := want["n"]; ok {
		_ = json.Unmarshal(raw, &n)
	} else {
		n = i
	}
	if n < 0 || n >= len(history) {
		return []guard.Departure{departure(fmt.Sprintf("history.%d.n", n), fmt.Sprintf("history has %d rows", len(history)))}
	}
	row := map[string]json.RawMessage{}
	b, _ := json.Marshal(history[n])
	_ = json.Unmarshal(b, &row)
	var out []guard.Departure
	for field, raw := range want {
		if field == "n" {
			continue
		}
		got, ok := row[field]
		if !ok || !jsonEqual(string(got), string(raw)) {
			out = append(out, departure(fmt.Sprintf("history.%d.%s", n, field), got))
		}
	}
	return out
}

func keysOf(all []Access, boundary string) []string {
	out := []string{}
	for _, a := range all {
		if a.Boundary == boundary {
			out = append(out, a.Key)
		}
	}
	return out
}

// checkEffects compares each named effect with the accesses made. A key is a boundary (`service`, `log`) or `<boundary>.<op>`; its list is the keys
// of that boundary's accesses with that op, in order. A bare non-service, non-log boundary lists `<op> <key>`.
func checkEffects(named guard.Effects, accesses []Access) []guard.Departure {
	return checkEffectsWith(named, nil, accesses)
}

// unorderedOf is the effects_unordered list a tuple asserts, chosen the way effectsOf chooses the block it belongs to.
func unorderedOf(c guard.Case, mode guard.Mode) []string {
	if (mode == "replay" || mode == "wake") && c.Replay != nil {
		return c.Replay.EffectsUnordered
	}
	return c.Want.EffectsUnordered
}

// checkEffectsWith is checkEffects with the keys in `unordered` compared as MULTISETS: the same accesses in any order, duplicates counting, so
// [a,a] is not [a,b]. The guard allows a key there only for a call whose engine reads are concurrent (guard/unordered.go, cleat#5187); every
// other key keeps the ordered comparison and the "*" rule below.
func checkEffectsWith(named guard.Effects, unordered []string, accesses []Access) []guard.Departure {
	var out []guard.Departure
	keys := make([]string, 0, len(named))
	for k := range named {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, key := range keys {
		boundary, op, hasOp := strings.Cut(key, ".")
		got := []string{}
		for _, a := range accesses {
			if a.Boundary != boundary || hasOp && a.Op != op {
				continue
			}
			switch {
			case hasOp || boundary == "service" || boundary == "log":
				got = append(got, a.Key)
			default:
				got = append(got, strings.TrimSpace(a.Op+" "+a.Key))
			}
		}
		want := named[key]
		if want == nil {
			want = []string{}
		}
		// A single "*" is the wildcard for an access key the engine mints (durable-create-promise's promise.create <uuid>): exactly one access
		// of this boundary/op, whose key the case cannot name. Every other list is literal and ordered.
		if len(want) == 1 && want[0] == "*" {
			if len(got) != 1 {
				out = append(out, departure("effects."+strings.ReplaceAll(strings.ReplaceAll(key, ".", "_"), "-", "_"), got))
			}
			continue
		}
		if guard.IsUnordered(unordered, key) {
			got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
		}
		if !slices.Equal(got, want) {
			out = append(out, departure("effects."+strings.ReplaceAll(strings.ReplaceAll(key, ".", "_"), "-", "_"), got))
		}
	}
	return out
}

func jsonEqual(a, b string) bool {
	canon := func(s string) string {
		var v any
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		if d.Decode(&v) != nil {
			return s
		}
		out, _ := json.Marshal(v)
		return string(out)
	}
	return canon(a) == canon(b)
}

var uuidShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// checkOutcomes compares each top-level step's outcome with want.outcomes, field by field (section 3.4), and the relations: a shape predicate,
// equality across fresh and replay, and equality across two steps (the non-deterministic reads cannot state a value).
func (e *Env) checkOutcomes(c guard.Case, fresh, primary observation, mode guard.Mode) []guard.Departure {
	var out []guard.Departure
	if len(primary.outcomes) != len(c.Want.Outcomes) {
		return []guard.Departure{departure("result", fmt.Sprintf("%d outcomes, the case states %d", len(primary.outcomes), len(c.Want.Outcomes)))}
	}
	for i, want := range c.Want.Outcomes {
		got := primary.outcomes[i]
		at := func(field string) string { return fmt.Sprintf("outcome@%s.%s", got.Path, field) }
		if got.Kind != want.Kind {
			out = append(out, departure(at("kind"), got.Kind))
			continue
		}
		if want.Value != nil && !jsonEqual(string(got.Value), string(want.Value)) {
			out = append(out, departure(at("value"), orNull(got.Value)))
		}
		if want.Empty != nil && *want.Empty != got.Empty {
			out = append(out, departure(at("empty"), got.Empty))
		}
		if want.Code != nil && (got.Code == nil || *got.Code != *want.Code) {
			out = append(out, departure(at("code"), got.Code))
		}
		if want.Retryable != nil && (got.Retryable == nil || *got.Retryable != *want.Retryable) {
			out = append(out, departure(at("retryable"), got.Retryable))
		}
		if want.Text != nil && (got.Text == nil || *got.Text != *want.Text) {
			out = append(out, departure(at("text"), got.Text))
		}
		if want.TextContains != "" && (got.Text == nil || !strings.Contains(*got.Text, want.TextContains)) {
			out = append(out, departure(at("text"), got.Text))
		}
		if want.Reason != "" && (got.Text == nil || !strings.Contains(*got.Text, want.Reason)) {
			out = append(out, departure(at("reason"), got.Text))
		}
		if want.Shape != "" && !shapeHolds(want.Shape, got) {
			out = append(out, departure("result", fmt.Sprintf("step %s value %s is not of shape %s", got.Path, orNull(got.Value), want.Shape)))
		}
		if len(want.EqualAcross) != 0 && mode == "replay" && slices.Contains(want.EqualAcross, "fresh") {
			if i < len(fresh.outcomes) && !jsonEqual(string(fresh.outcomes[i].Value), string(got.Value)) {
				out = append(out, departure("result", fmt.Sprintf("step %s replayed %s, the fresh run read %s", got.Path, orNull(got.Value), orNull(fresh.outcomes[i].Value))))
			}
		}
		for _, other := range want.EqualAcrossSteps {
			if other >= 0 && other < len(primary.outcomes) && !jsonEqual(string(primary.outcomes[other].Value), string(got.Value)) {
				out = append(out, departure("result", fmt.Sprintf("step %s read %s and step %d read %s, which the case says are equal", got.Path, orNull(got.Value), other, orNull(primary.outcomes[other].Value))))
			}
		}
	}
	return out
}

func orNull(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("null")
	}
	return raw
}

// shapeHolds reports whether a guest outcome's value has the shape a case asks for.
//
// `u64` and `epoch-ms` are one grammar: the raw bytes are an unquoted JSON integer in [0, 2^64-1]. `epoch-ms` is unsigned (milliseconds
// since 1970, for a run after 1970), so `-1` holds for neither. A quoted number (`"123"`) is refused, and that is the point: cleat#5255 found
// that decoding into json.Number and calling Int64() accepted `"123"` and `-1` and refused `18446744073709551615`, so a binding that answers
// the i64 as a decimal string (TypeScript's random(), cleat#5219) passed the check meant to catch it. No json.Number decode happens here, so a
// quoted token never reaches a number parser; ParseUint already refuses it, and json.Valid refuses `01`, which ParseUint accepts.
//
// One caveat, read from the code on 2026-12-24 and not a rule: core `cleat_random` is `(result i64)` and the component's durable-random is `u64`,
// the same 64 bits, and the engine derives it from a hash of the workflow id, step and sequence. A value with the top bit set therefore reads
// negative on a core SDK (refused here) and >= 2^63 on a component SDK. Observed on 2026-12-24: `random/value` answered 4876692497598294835 on the Go leg
// and 3111073492220272980 on the TypeScript leg, both below 2^63. The two differ because the engine's seed ends in the random sequence number, and Go's guest
// reaches the arm at sequence 4 (WASI `random_get` advances it) where TypeScript's reaches it at 0. Rust's and Java's `random/value` values were NOT observed:
// both return an i64 and both legs are required, so a seed with the top bit set would read negative here and refuse. That would be this per-ABI gap, not an SDK defect.
// The `answered-in-a-defer-segment` tuple asserts no shape (`want: {}`) and `checkD0` compares tokens and effects, never outcomes: its d0 run does write an
// outcome, but its value was not measured.
func shapeHolds(shape string, g GuestOutcome) bool {
	switch shape {
	case "u64", "epoch-ms":
		if !json.Valid(g.Value) {
			return false
		}
		_, err := strconv.ParseUint(string(g.Value), 10, 64)
		return err == nil
	case "uuid":
		var s string
		return json.Unmarshal(g.Value, &s) == nil && uuidShape.MatchString(s)
	}
	return false
}

// creditedPaths is the set of step paths the case's credits name, where `x` is the call under test.
func creditedPaths(c guard.Case, mode guard.Mode) map[string]bool {
	out := make(map[string]bool)
	for _, credit := range c.Credits {
		path := credit.Step
		if path == "x" {
			path = "1"
			if mode == "g1" || mode == "g2" || mode == "h" {
				path = "1.1"
			}
		}
		out[path] = true
	}
	return out
}

// ApplyUnsupported is the leg's rule set for the `unsupported` status (section 3.4), applied to the tuples after the run:
//
//   - a tuple takes `unsupported` only from credited steps; an unsupported step no credit names fails the tuple whatever the SDK declares;
//   - an unsupported credited step for an identity the SDK does not declare in `expected_unsupported` fails the tuple;
//   - a declared identity with any tuple of its call that is not `unsupported` is stale.
//
// The fourth rule, that a declared identity is `listed` with the same issue, or is a `permanent:` record under its SDK's allowlist, is the
// guard's and is not copied: the leg calls guard.CheckTree.
// It returns the tuples with their final status (a tuple it fails says why in its Reason) and the leg-level violations, which are the stale
// declarations.
func ApplyUnsupported(tree guard.Tree, sdk string, results []guard.TupleResult) ([]guard.TupleResult, []string) {
	entry := tree.Inventory.SDKs[sdk]
	targets := make(map[string]guard.CallRow)
	ops := make(map[string]guard.CallRow)
	for _, row := range tree.Calls.Calls {
		for _, op := range row.Ops {
			ops[op] = row
		}
		id := ""
		switch entry.ABI {
		case guard.Core:
			if row.Identities.Core != "" {
				id = "core:" + row.Identities.Core
			}
		default:
			if row.Identities.WIT != "" {
				id = "wit:" + row.Identities.WIT
			}
		}
		if id != "" {
			targets[id] = row
		}
	}
	identityOf := func(op string) string {
		row := ops[op]
		if entry.ABI == guard.Core {
			return "core:" + row.Identities.Core
		}
		return "wit:" + row.Identities.WIT
	}
	out := slices.Clone(results)
	var violations []string
	for i, tr := range out {
		if tr.Status != guard.StatusUnsupported {
			continue
		}
		file := tree.Cases["tests/hostcalls/cases/"+tr.Tuple.Call+".json"]
		var c guard.Case
		for _, cc := range file.Cases {
			if cc.ID == tr.Tuple.Case {
				c = cc
			}
		}
		credited := creditedPaths(c, tr.Tuple.Mode)
		var credits []string
		for _, credit := range c.Credits {
			credits = append(credits, credit.Outcome)
		}
		for _, s := range tr.Steps {
			if s.Outcome != guard.Unsupported && !(len(tr.Steps) != 0 && stoppedUnsupported(tr, s)) {
				continue
			}
			identity := identityOf(s.Op)
			_, declared := entry.ExpectedUnsupported[identity]
			switch {
			case !credited[s.Path]:
				kind := "declared unsupported"
				if !declared {
					kind = "unsupported (and not declared)"
				}
				out[i].Status = guard.StatusFail
				out[i].Reason = fmt.Sprintf("helper op %s is %s on %s (%s) and is used by case %s step %s, which no credit names; the case's credits (%s of %s) cannot be earned on %s",
					s.Op, kind, sdk, identity, tr.Tuple.Case, s.Path, strings.Join(credits, ", "), tr.Tuple.Call, sdk)
			case !declared:
				out[i].Status = guard.StatusFail
				out[i].Reason = fmt.Sprintf("unexpected unsupported: %s has no binding for %s (op %s, step %s, case %s)", sdk, identity, s.Op, s.Path, tr.Tuple.Case)
			}
		}
	}
	ids := make([]string, 0, len(entry.ExpectedUnsupported))
	for id := range entry.ExpectedUnsupported {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		row, ok := targets[id]
		if !ok {
			continue
		}
		for _, tr := range out {
			if tr.Tuple.Call == row.Call && tr.Status != guard.StatusUnsupported {
				violations = append(violations, fmt.Sprintf("stale: %s binds %s: tuple %s is %s; delete the expected_unsupported entry", sdk, id, tr.Tuple, tr.Status))
				break
			}
		}
	}
	return out, violations
}

// stoppedUnsupported says whether an unsupported tuple's reason names this step: a run that stopped has no outcome list, so the step carries no
// outcome and the reason (set by RunTuple from the import list) is what names it.
func stoppedUnsupported(tr guard.TupleResult, s guard.StepResult) bool {
	return s.Outcome == "" && strings.Contains(tr.Reason, " step "+s.Path+" (")
}

// ApplyCredits evaluates the credit rule for every credit of every passing tuple (section 5.4) and records one CreditResult per credit, with the layer
// that earned it. A credit that is not earned fails the tuple, naming why. It needs the whole leg because an SDK-side refusal needs a sibling.
func ApplyCredits(tree guard.Tree, results []guard.TupleResult) []guard.TupleResult {
	out := slices.Clone(results)
	for i, tr := range results {
		if tr.Status != guard.StatusPass {
			continue
		}
		file := tree.Cases["tests/hostcalls/cases/"+tr.Tuple.Call+".json"]
		var c guard.Case
		for _, cc := range file.Cases {
			if cc.ID == tr.Tuple.Case {
				c = cc
			}
		}
		for _, credit := range c.Credits {
			applies := false
			for _, rule := range guard.ModesForOutcome(credit.Outcome) {
				applies = applies || rule.Mode == tr.Tuple.Mode
			}
			if !applies {
				continue
			}
			earned, errs := guard.EarnCredit(tree, results, tr, guard.Credit{Outcome: credit.Outcome, Step: credit.Step, Layers: credit.Layers})
			if len(errs) != 0 {
				out[i].Status = guard.StatusFail
				out[i].Reason = strings.Join(append([]string{"credit " + credit.Outcome + " of step " + credit.Step + " was not earned"}, errs...), ": ")
				continue
			}
			out[i].Credits = append(out[i].Credits, earned)
		}
	}
	return out
}
