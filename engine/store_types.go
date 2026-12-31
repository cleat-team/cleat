package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

// ExposureClass is one of a closed set of three, carried per workflow-definition
// version (cleat#1986).
//
// The set is closed by the DATABASE as well: each dialect's workflow_defs.exposure
// carries a CHECK over exactly these three values, added with the column in #2888.
// So a value outside the set is refused at the column as well as here, and the two
// lists have to agree -- the migration is the other half of this declaration.
type ExposureClass string

const (
	// ExposureAuth is the DEFAULT and today's behaviour: reachable from the HTTP
	// API with authentication required. Every row deployed before the column
	// existed reads back as this, matching NOT NULL DEFAULT 'auth'.
	ExposureAuth ExposureClass = "auth"

	// ExposurePublic is reachable WITHOUT authentication, and only for a tenant an
	// operator has opted in (cleatctl allow-public-exposure). A deploy whose
	// resolved class is public and whose tenant carries no such grant is
	// refused rather than silently downgraded -- see ResolveDeployableExposure
	// and engine.TenantExposurePolicyReader, which is the opt-in read side.
	ExposurePublic ExposureClass = "public"

	// ExposureInternal is not reachable from the external HTTP surface at all, for
	// any route that addresses the workflow. It remains reachable as a child
	// workflow or by an in-engine signal, which never traverse ingress.
	ExposureInternal ExposureClass = "internal"
)

// ParseExposure maps a string to an ExposureClass, reporting whether it is one of
// the closed set. It exists so a caller can REFUSE an unknown class with a message
// naming the accepted values, rather than storing something the database's CHECK
// would reject later with a message naming a constraint.
func ParseExposure(s string) (ExposureClass, bool) {
	switch c := ExposureClass(s); c {
	case ExposureAuth, ExposurePublic, ExposureInternal:
		return c, true
	}
	return "", false
}

// OrDefault returns the class a store should WRITE when a caller set none: the
// empty string becomes ExposureAuth, which is the column's own NOT NULL
// DEFAULT 'auth'.
//
// It exists because the stores now always NAME the exposure column in their
// INSERT, and a named column no longer receives the database's default -- it
// receives whatever the caller supplied, and "" is not in the closed set the
// CHECK enforces. Every deploy path that predates this column (and every caller
// with no opinion) therefore has to be handed the default rather than the zero
// value. Measured rather than reasoned: without this,
// TestWorkflowDefDefaultsToTheAuthExposureClass fails on postgres with
// `pq: new row for relation "workflow_defs" violates check constraint
// "ck_workflow_defs_exposure" (23514)`.
func (c ExposureClass) OrDefault() ExposureClass {
	if c == "" {
		return ExposureAuth
	}
	return c
}

// exposureRank orders the closed set from loosest to strictest: public (0),
// auth (1), internal (2). That order IS cleat#1986's rule -- a higher rank is a
// stricter class, so "tighten" is a move upward and "loosen" is a move down.
//
// A value outside the set returns -1, and every caller has to treat that as a
// refusal rather than as the loosest class. Returning 0 for an unrecognised
// value would make a typo compare as `public` and pass a looseness test.
func exposureRank(c ExposureClass) int {
	switch c {
	case ExposurePublic:
		return 0
	case ExposureAuth:
		return 1
	case ExposureInternal:
		return 2
	}
	return -1
}

// ErrExposureLoosened reports a deploy that asked for a class less restrictive
// than the one the artifact's source declares.
type ErrExposureLoosened struct {
	Declared  ExposureClass
	Requested ExposureClass
}

func (e *ErrExposureLoosened) Error() string {
	return fmt.Sprintf("the artifact declares exposure %q and this deploy requests %q, "+
		"which is less restrictive: a deploy may tighten a source-declared class "+
		"(%s -> %s -> %s) but never loosen it",
		e.Declared, e.Requested, ExposurePublic, ExposureAuth, ExposureInternal)
}

// ResolveExposure returns the class a deploy should STORE, given the class the
// artifact's SOURCE declared -- from its build metadata, "" for no declaration
// -- and the class the deploy caller REQUESTED, "" for no opinion (cleat#1986
// slice 2c-ii).
//
// # The rule
//
// A deploy may TIGHTEN a source-declared class (public -> auth -> internal) but
// never LOOSEN it, so the result is the stricter of the two. Asking to loosen is
// an error rather than a silent clamp: clamping would leave the caller believing
// -- reasonably, from its own command line -- that the deployment is less
// restrictive than it is, and the next thing they would do is debug why.
// Refusing names both classes.
//
// # Why "" and no opinion are the same value
//
// Both arguments use "" for "not stated", which is NOT `auth`. The distinction
// is the whole reason this function exists: a caller that cannot express "no
// opinion" cannot be told apart from one that asked for `auth`, and those want
// opposite results when the source declared `internal`. That is why the deploy
// flag's default had to become empty in this slice -- it defaulted to `auth`,
// so an omitted flag read as a request to loosen.
//
// # An unrecognised DECLARED class is an error, not an absence
//
// This is the fail-open case, and it is the reason the two checks below are
// separate. The declared value comes out of the artifact's metadata, which is
// UNTRUSTED input at deploy time -- anyone who can hand this path a file
// chooses it. Treating `"internal "` (a stray space), `"Internal"` (a case
// slip), or `"secrets"` as "no declaration" would deploy the workflow as `auth`,
// which is exactly the loosening this function refuses when a caller asks for it
// out loud. The build path validates the stamp, so a well-formed artifact
// cannot carry one of these; a hand-edited one can.
func ResolveExposure(declared, requested ExposureClass) (ExposureClass, error) {
	if declared != "" && exposureRank(declared) < 0 {
		return "", fmt.Errorf("the artifact's metadata declares exposure %q, which is not one of %q, %q or %q",
			declared, ExposureAuth, ExposurePublic, ExposureInternal)
	}
	if requested != "" && exposureRank(requested) < 0 {
		return "", fmt.Errorf("requested exposure %q is not one of %q, %q or %q",
			requested, ExposureAuth, ExposurePublic, ExposureInternal)
	}

	// No declaration: the caller's class stands, and `auth` when they had no
	// opinion either. This is the pre-existing behaviour, unchanged.
	if declared == "" {
		return requested.OrDefault(), nil
	}
	// Declared, with no manifest opinion: the declaration is the answer.
	if requested == "" {
		return declared, nil
	}
	if exposureRank(requested) < exposureRank(declared) {
		return "", &ErrExposureLoosened{Declared: declared, Requested: requested}
	}
	// Equal or stricter. Stricter is a tighten, which is allowed.
	return requested, nil
}

// ErrExposurePublicNotOptedIn reports a deploy whose resolved class is
// `public`, for a tenant the operator has not opted in.
//
// Named and typed separately from ErrExposureLoosened for the same reason
// TestResolveDeployableExposureKeepsTheTwoRefusalsApart gives: the two sends
// a caller to different places. A loosening means the deploy request
// contradicts the artifact's own declaration; this means the artifact and
// the request agree, and the OPERATOR has not granted this tenant the class
// either of them is asking for.
//
// Called ErrExposurePublicUnavailable until cleat#1986's enforcement slice.
// That name was accurate while the per-tenant opt-in did not exist at all --
// every deploy was refused regardless of any tenant's state -- and became
// wrong the moment this file started consulting one: "unavailable" reads as
// a property of the feature, and it is now a property of the TENANT.
type ErrExposurePublicNotOptedIn struct {
	// TenantID is empty when the caller could not resolve one -- see
	// ResolveDeployableExposure's doc comment on why that still refuses
	// rather than defaulting to permissive.
	TenantID string
}

func (e *ErrExposurePublicNotOptedIn) Error() string {
	who := "this tenant"
	if e.TenantID != "" {
		who = "tenant " + e.TenantID
	}
	return "exposure class public is refused: " + who + " has no operator opt-in for it " +
		"(grant one with `cleatctl allow-public-exposure <tenant-id>`); a deploy may not store public until then (cleat#1986)"
}

// ResolveDeployableExposure is ResolveExposure plus the `public` gate, and it is
// what every DEPLOY path should call.
//
// The gate is here rather than at each call site because it is policy, not
// plumbing: three paths store a definition -- `cleatctl deploy workflow`, the
// worker's upload route, and `cmd/deploy-workflow` -- and all three must agree
// about which classes may be stored.
//
// tenantAllowsPublic is the per-tenant operator opt-in
// (engine.TenantExposurePolicyReader.AllowsPublicExposure), resolved by the
// CALLER for the tenant this deploy is for -- this function takes a bool
// rather than a reader and a tenant id so it stays a pure function, testable
// without a database. A caller that cannot determine the tenant, or whose
// store does not implement the reader at all (MySQL, which is single-tenant
// by construction and has no cross-tenant operator policy to consult), MUST
// pass false: an unresolved policy is not a granted one, and the fail-closed
// direction is the one cleat#1986's owner decision requires ("refused at
// deploy otherwise"). See TenantExposurePolicyReader's own doc comment,
// which states this same contract from the read side.
//
// `public` is refused rather than stored when tenantAllowsPublic is false.
// Storing it anyway would create a definition that becomes world-readable
// the moment enforcement ships elsewhere, which is a time bomb rather than a
// permissive default, and it is refused as the RESOLVED class so that an
// artifact whose SOURCE declares it is caught too. That is wider than slice
// 2a, which checked only the `--exposure` flag: `//cleat:exposure public` is
// legal to BUILD, because the build knows no tenant.
//
// tenantID is carried into the refusal message only -- every current caller
// has one in hand (two hardcode the default tenant, the worker's upload
// route reads it from the request) -- so a reader of the error sees which
// tenant needs the grant without the caller formatting it in.
func ResolveDeployableExposure(declared, requested ExposureClass, tenantAllowsPublic bool, tenantID string) (ExposureClass, error) {
	resolved, err := ResolveExposure(declared, requested)
	if err != nil {
		return "", err
	}
	if resolved == ExposurePublic && !tenantAllowsPublic {
		return "", &ErrExposurePublicNotOptedIn{TenantID: tenantID}
	}
	return resolved, nil
}

// ValidateWorkflowMaxMemoryMB checks a definition's guest memory request against
// the deploy target's cap and the measured startup minimum for its artifact.
func ValidateWorkflowMaxMemoryMB(requestMB, capMB int, artifact []byte) error {
	if requestMB < 0 || requestMB > math.MaxInt32 {
		return fmt.Errorf("max_memory_mb must be between 0 (operator default) and %d, got %d", math.MaxInt32, requestMB)
	}
	if requestMB == 0 {
		return nil
	}
	if requestMB > capMB {
		return fmt.Errorf("requested guest memory limit %d MiB exceeds the deploy cap of %d MiB", requestMB, capMB)
	}
	// C# is the only language with a measured startup minimum (cleat#4077).
	if minimum, measured := workflowMemoryStartupMinimumMB[wasm.DetectLanguage(artifact)]; measured && requestMB < minimum.mb {
		return fmt.Errorf("requested guest memory limit %d MiB is below %d MiB, the measured %s startup minimum", requestMB, minimum.mb, minimum.runtime)
	}
	return nil
}

var workflowMemoryStartupMinimumMB = map[string]struct {
	mb      int
	runtime string
}{
	"csharp": {52, "C# .NET runtime"},
}

type WorkflowDef struct {
	SortableStateKeys []string          `json:"sortable_state_keys,omitempty"`
	Name              string            `json:"name"`
	Version           int               `json:"version"`
	WASMBytes         []byte            `json:"wasm_bytes,omitempty"`
	ABIVersion        int               `json:"abi_version"`
	MinVersion        int               `json:"min_version"`
	PluginDeps        map[string]string `json:"plugin_deps,omitempty"`
	CreatedAt         time.Time         `json:"created_at"`

	// EntryPointSchemas carries the JSON Schema internal/jsonschema computed
	// at build time for this version's entry points, keyed by entry point
	// name (cleat#1980). Nil for a version built before this existed, or
	// whose source language has no emitter -- a Rust or Java build has none.
	//
	// Unlike PluginDeps, the column backing this is nullable with no
	// default: "no schema was computed" is a real state distinct from
	// "computed, and it happens to be empty" (which cannot occur in
	// practice -- a real Go entry point always has at least one field in its
	// pair of schemas, even if that field is the unconstrained {}). The
	// decode helper still normalizes a NULL or unreadable column to an empty,
	// non-nil map on READ, matching decodePluginDeps -- the nil-vs-empty
	// distinction matters at the point this is computed and stored, not to
	// every caller that reads it back.
	EntryPointSchemas map[string]EntryPointSchema `json:"entry_point_schemas,omitempty"`

	// InputValidationDisabled opts this version OUT of cleat#1981's
	// validate-input-against-schema behaviour, which is otherwise on by
	// default for any entry point EntryPointSchemas carries a (non-empty)
	// Params schema for. Set only at deploy (`cleatctl deploy
	// --no-validate-input`) -- there is deliberately no per-request way to
	// disable validation, so a caller cannot switch it off for its own
	// requests. False (validation enabled) for every version deployed
	// before this column existed, matching the NOT NULL DEFAULT false on
	// all three dialects (migrations/*/007 or 006_input_validation_disabled).
	InputValidationDisabled bool `json:"input_validation_disabled,omitempty"`

	// Exposure is this version's exposure class (cleat#1986) -- one of the closed
	// set declared above.
	//
	// NOT NULL DEFAULT 'auth' on all three dialects, so a version deployed before
	// the column existed reads back as ExposureAuth, which is today's behaviour.
	// That default is what makes this field safe to add ahead of its enforcement:
	// every row carries a real class, and every existing row carries the one whose
	// meaning is "what the server already does".
	//
	// Nothing reads it yet -- the enforcement slice is next (cleat#1986). Set only
	// at deploy (cleatctl deploy --exposure); a source-level declaration, and the
	// tightening-only rule that goes with it, are later slices.
	Exposure ExposureClass `json:"exposure"`

	// DisabledAt carries ADMISSION CONTROL, and only that. A disabled version
	// cannot be started, cannot be routed to, cannot be pointed at by a tag,
	// and is not chosen for a child workflow. NULL means live.
	//
	// It does NOT make the version collectable. That is GCEligible, and the
	// separation is the point of cleat#1702: a generic entity helper reaching
	// for the contract's `disabled_at` must not arm a permanent deletion.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`

	// GCEligible carries COLLECTION ELIGIBILITY, and only that.
	// engine/version_gc.go keys on this to decide what PurgeWorkflowDef may
	// delete permanently once it is older than --version-gc-max-age.
	//
	// THE EQUALITY OF THESE TWO FIELDS IS INCIDENTAL, NOT INVARIANT. Today
	// `cleatctl versions deprecate` writes both and is the only shipped path
	// that writes either, so every row in every deployment has them agreeing.
	// That is not a reason to merge them -- it is the state cleat#1702 calls
	// "bound but never executed", and the difference is pinned by
	// engine/gc_eligibility_is_not_retirement_test.go rather than by any
	// production row.
	GCEligible bool `json:"gc_eligible"`

	// MaxHistoryLength caps this definition's event history before compaction,
	// overriding the global threshold. 0 means "use the global", which is the
	// column default, so a deploy that does not set it changes nothing.
	//
	// It lives on the deploy payload rather than behind an admin endpoint
	// because the column is keyed (tenant_id, name, version): the value is
	// already a per-VERSION property, so setting it out of band would create a
	// value whose lifecycle does not match its key -- roll the code back and an
	// endpoint-set cap would stay, silently mis-tuning the version it was not
	// chosen for. See cleat#889.
	MaxHistoryLength int `json:"max_history_length,omitempty"`
	// MaxMemoryMB is the requested guest memory limit in MiB. Zero selects the operator default.
	MaxMemoryMB int `json:"max_memory_mb,omitempty"`
	// ReplaceUnderOpenRuns lets DeployWorkflowDef replace the WASM of a
	// (tenant, name, version) whose bytes differ while runs of that version are
	// still open. Off by default, and deliberately: a run replays its history under
	// the bytes the definition holds, so this is a hot-fix a person chose, never
	// something a default can reach. cleat#3497. Not part of the wire form.
	ReplaceUnderOpenRuns bool `json:"-"`
	// TaskQueue is the queue this version's runs are routed to (cleat#4878 S1).
	// Empty means "the caller did not say": a first deploy writes "default", the
	// column default on all three dialects, and a redeploy of an existing
	// (tenant, name, version) keeps the queue already stored, so a caller that
	// predates this field cannot reset a custom queue. A non-empty value is
	// written on insert and on redeploy alike, "default" included, and is stored
	// verbatim (no trimming).
	//
	// Tagged json:"-" in S1: it was added before the wire carried it, and
	// cmd/cleat-worker's WorkflowDefWire mirror (and the versions listing that
	// serialises this type whole) belong to the wire slice, S2, which gives it
	// its task_queue tag.
	TaskQueue string `json:"-"`
	// CarryForwardOnConflict, when set, makes DeployWorkflowDef's conflict arm keep the matched
	// row's exposure, disabled_at, gc_eligible and input_validation_disabled as they are at write
	// time; on insert the payload values are written as usual. The zero value keeps the store
	// policy every existing writer relies on (the conflict arm assigns the payload). Set by
	// `cleat deploy`'s direct store targets (cleat#4878 S5), whose payload carries no opinion
	// about those four columns. Evaluated inside the upsert statement, never as a read followed by
	// a write-back. Not part of the wire form.
	CarryForwardOnConflict bool `json:"-"`
}

// EntryPointSchema is one entry point's build-time-computed JSON Schema
// pair (cleat#1980). Engine stores and returns these as opaque JSON
// documents -- it does not parse, validate, or reason about their shape;
// internal/jsonschema is what computes them, and the eventual OpenAPI-serving
// endpoint is what interprets them.
type EntryPointSchema struct {
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`

	// Exposure is this entry point's SOURCE-declared exposure class (cleat#1986),
	// for a language with no wasm.Metadata write path of its own -- Python's
	// `@cleat_entry(expose=...)` has nowhere else to put it, since
	// wasm.Metadata is deliberately barred from carrying per-entry-point data
	// (see wasm/metadata_carries_no_entry_point_parameters_test.go). Go never
	// sets this: its declaration already rides wasm.Metadata.Exposure, read
	// directly, and does not need this field at all.
	//
	// Empty string means no declaration, same meaning as an absent
	// wasm.Metadata.Exposure -- omitempty so the two stay indistinguishable
	// on the wire, never written as a literal "auth". See
	// DeclaredExposureFromSchemas, which is what reads this across every
	// entry point a sidecar carries.
	Exposure ExposureClass `json:"exposure,omitempty"`
}

// DeclaredExposureFromSchemas returns the single declared exposure class
// across every entry point in schemas, for a deploy path whose artifact has
// no wasm.Metadata.Exposure of its own to read (cleat#1986) -- today, any
// non-Go language.
//
// Mirrors the rule 2c-i already enforces for Go's package-level
// `//cleat:exposure` directive: a build declares one class for the
// definition, not one per function, so more than one DISTINCT non-empty
// class across the entries is a conflicting declaration and is refused
// rather than merged -- the same posture as Go's "two different classes in
// one package are refused, not merged". A class that fails ParseExposure is
// refused the same way a malformed wasm.Metadata stamp is: it came from the
// file, and reading it as an absence would deploy as `auth` exactly what the
// source meant to protect.
//
// In practice this is a 0-or-1 question for Python today: `cleat build
// --target python` computes exactly one entry point per sidecar
// (jsonschema_emitter.main itself asserts len(schemas) == 1), so the
// conflict branch has no live caller yet. It is included anyway because the
// rule is a property of the declaration model, not of today's one caller.
func DeclaredExposureFromSchemas(schemas map[string]EntryPointSchema) (ExposureClass, error) {
	var declared ExposureClass
	var declaredBy string
	for name, schema := range schemas {
		if schema.Exposure == "" {
			continue
		}
		class, ok := ParseExposure(string(schema.Exposure))
		if !ok {
			return "", fmt.Errorf("entry point %q declares exposure class %q, which is none of %q, %q or %q",
				name, schema.Exposure, ExposureAuth, ExposurePublic, ExposureInternal)
		}
		if declaredBy != "" && class != declared {
			return "", fmt.Errorf("entry points disagree on exposure class: %q declares %q, %q declares %q -- "+
				"a build declares one class for the whole definition, not one per entry point",
				declaredBy, declared, name, class)
		}
		declared, declaredBy = class, name
	}
	return declared, nil
}

// RetiredAt returns a pointer for DisabledAt. Paired with GCEligible: true it
// is the state `cleatctl versions deprecate` produces, and it exists because a
// struct literal cannot take the address of a time.Time.
func RetiredAt(t time.Time) *time.Time { return &t }

// Disabled reports whether admission control refuses this version.
//
// A predicate rather than exported pointer comparison at every call site: the
// question callers ask is "may this version be used", and DisabledAt != nil is
// easy to write as DisabledAt == nil by accident in a negated condition.
func (d WorkflowDef) Disabled() bool { return d.DisabledAt != nil }

// WorkflowInstance is a row from workflow_instances.
type WorkflowInstance struct {
	ID         string          `json:"id"`
	DefName    string          `json:"def_name"`
	DefVersion int             `json:"def_version"`
	MinVersion int             `json:"min_version"`
	Status     string          `json:"status"`
	Input      json.RawMessage `json:"input"`
	Result     string          `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	ErrorCode  string          `json:"error_code,omitempty"`
	ErrorOp    string          `json:"error_op,omitempty"`
	AssignedTo string          `json:"assigned_to"`

	// ListSortValue and ListShard carry the cursor position for state-ordered pages.
	ListSortValue *StateSortValue `json:"-"`
	ListShard     string          `json:"-"`

	// CompletedBy is the worker that took this run to a terminal status, or
	// empty if none did. cleat#1118.
	//
	// A PLAIN STRING, UNLIKE CompletedAt BELOW, and the difference is which
	// absence is ambiguous. CompletedAt is a pointer because a zero time.Time
	// serialises as a parsable timestamp -- every running workflow would claim
	// to have finished in the year 1. An empty string has no such second
	// reading, and `status` already distinguishes "not finished" from
	// "finished"; what this adds is WHICH worker, with empty meaning none is
	// recorded -- a run terminated before it was ever claimed, or one finished
	// before this column existed.
	//
	// It is NOT assigned_to. That field is a LEASE and every terminal write
	// clears it while fencing on it, so it is blank on every completed run by
	// construction -- measured 185 of 185 on a ports database. The two answer
	// different questions and conflating them is what produced cleat#1118.
	//
	// POPULATED ON BOTH READ PATHS: GetWorkflowByID and ListWorkflows, the same
	// rule ReclaimCount states below and for a related reason. Several
	// neighbouring columns are deliberately NOT in the listing -- completed_at
	// and started_at among them -- so carrying this one is a decision rather
	// than the default, and the argument is that the high-value question is
	// AGGREGATE. "Which worker is producing these failures" is a list scan, and
	// a listing without the column turns it into one detail read per row. The
	// size objection that keeps `result` and `cancellation_reason` out does not
	// reach a short identifier.
	//
	// engine/list_workflows_returns_every_field_test.go is what forced the
	// question, and it will force it again for the next column.
	CompletedBy string `json:"completed_by,omitempty"`

	// State is what the run had published when its last segment ended (cleat#4541), and it is set ONLY by a
	// listing that asked for it (WorkflowFilter.IncludeState). Nothing else fills it, so every existing
	// response is byte-identical. `omitempty` drops an empty map as well as a nil one, which is the right
	// reading of "published nothing"; a caller that asked and sees no `state` key learns the run published none.
	State map[string]string `json:"state,omitempty"`
	// StateUnreadable is true when a listing asked for State and this run's stored state could not be read
	// (a sealed value whose key is gone, or a damaged one). It is what keeps "unreadable" apart from "published
	// nothing", which State alone cannot say.
	StateUnreadable bool `json:"state_unreadable,omitempty"`
	// StateVersion is the run's query_state_version (cleat#4552): how many writes have changed the state it published, so a reader that has seen
	// version n can ask for "state at least this new". A POINTER, because 0 is a value ("never published") and absent is another ("this read did not ask"):
	// GetWorkflowByID always sets it and a listing sets it only with IncludeState, which keeps every other response byte-identical.
	StateVersion *int64    `json:"state_version,omitempty"`
	NextWakeAt   time.Time `json:"next_wake_at"`
	TenantID     string    `json:"tenant_id,omitempty"`
	CreatedAt    time.Time `json:"created_at,omitempty"`

	// CompletedAt is when the run reached a terminal status, or nil while it
	// has not. A POINTER because its absence is the meaningful case: a plain
	// time.Time is not omitted by `omitempty`, so a running workflow would
	// serialise completed_at as "0001-01-01T00:00:00Z" -- a timestamp a client
	// can parse and compare, reporting every in-flight run as having finished
	// in the year 1. Nil is the only spelling of "not finished" that a JSON
	// consumer cannot mistake for a value.
	//
	// The column has existed since the first schema and every dialect's
	// GetWorkflowByID has always SELECTed it; all three scanned it into a local
	// and never assigned it, so no client could read when a run finished
	// (cleat#1091). CreatedAt above keeps its non-pointer shape: a row cannot
	// exist without one.
	CompletedAt *time.Time `json:"completed_at,omitempty"`

	// CancellationRequested reports that someone asked this run to stop, and
	// CancellationReason says why, when a reason was given.
	//
	// COOPERATIVE CANCELLATION IS WHY THESE HAVE TO BE READABLE. The workflow
	// polls PollCancellation() and may legitimately ignore the request -- the
	// ports suite asserts exactly that -- so "cancelled but still running" is a
	// normal, expected and possibly permanent state. It was also the one state
	// no read path could show: both columns have existed since the first schema
	// on all three dialects, POST /cancel wrote them, the guest read them, and
	// no API route returned either, so a cancelled run reported status "ready"
	// and an operator could not tell a request that had not landed from one the
	// workflow was deliberately ignoring (cleat#1351).
	//
	// The reason is omitempty and the flag is not: a false flag is the answer to
	// "has this been cancelled", and omitting it would make "no" and "the field
	// is missing" the same response. An absent reason means none was given.
	CancellationRequested bool   `json:"cancellation_requested"`
	CancellationReason    string `json:"cancellation_reason,omitempty"`

	// StartedAt is when a worker FIRST began executing this run, or nil for a
	// run that has never been claimed -- and for every run claimed before
	// migration 055, which is not backfilled because such a run has no knowable
	// start (cleat#1090).
	//
	// First claim, not latest: the claim stamps it with COALESCE, so a reclaim
	// does not move it. That makes started_at - created_at the queue latency and
	// completed_at - started_at the elapsed execution, which are the two
	// quantities completed_at - created_at could not be separated into.
	//
	// A pointer for the same reason as CompletedAt above.
	StartedAt *time.Time `json:"started_at,omitempty"`

	// ParentWorkflowID is the run that spawned this one, or nil for a run
	// nobody spawned. cleat#1103.
	//
	// The column has been written since children existed and was selected by
	// nothing: unlike completed_at (cleat#1091), which reached Go and was
	// dropped, this never left the row. "Is a field returned" and "is a field
	// read" are separate questions, and a column can fail either one alone.
	//
	// A pointer because absence is the answer for every top-level run, which is
	// the common case -- same reasoning as CompletedAt and StartedAt.
	//
	// NOT ContinuedFrom, which is already exposed and names the opposite
	// relation: a continuation is not a child, and GetChildCount and
	// enforceParentClosePolicy key off THIS column rather than that one.
	ParentWorkflowID *string `json:"parent_workflow_id,omitempty"`
	Generation       int64   `json:"generation"`
	Priority         int     `json:"priority"`
	TraceID          string  `json:"trace_id,omitempty"`

	// PendingTerminalStatus is the outcome a two-phase terminal transition
	// has already decided and has not yet applied: "" for the overwhelming
	// majority of rows, and the status to finalize with once this claim's
	// defer phase completes. See engine/defer_phase.go.
	//
	// It is what tells the dispatch loop that the claim it just took is a
	// defer segment rather than ordinary work, which is why it is carried on
	// the claim rather than read back afterwards. Status cannot carry it:
	// every claim sets status = 'running' and returns the new value.
	PendingTerminalStatus string `json:"pending_terminal_status,omitempty"`

	// The signal counters live on the ROW and are never read into Go, which
	// is why there is no field for them here.
	//
	// signal_seq (bumped by DeliverSignal), signal_seq_at_claim (stamped by
	// every claim), signal_consumed_seq (bumped by ConsumeSignal) and
	// signal_consumed_at_claim are compared by finalize_workflow_status inside
	// its own transaction. Nothing carries a value between them, which is the
	// whole point of the shape: the alternative was a parameter through
	// FinalizeWorkflowSegment and its nine implementations (cleat#953).
	//
	// A `SignalSeq int64` field was added here by #981 and removed in the
	// follow-up: nothing ever read or wrote it. It shipped describing a
	// mechanism that does not exist -- "the worker carries this value from
	// claim to finalize" -- which is the design that was proposed and then
	// replaced by the on-row capture before the PR was written. A struct
	// field with a confident comment and no reader is worse than no field:
	// the next person to touch this reads it as the mechanism.

	// ContinuedFrom is the run that continued into this one -- the id of the
	// predecessor in a ContinueAsNew chain, or "" for the overwhelming
	// majority of rows, which are not continuations. cleat#826, cleat#887.
	//
	// POPULATED ON THE READ PATH ONLY: GetWorkflowByID sets it, and nothing
	// else does. A claim does not, because the claim queries share one scanner
	// (Dialect.scanWorkflowInstanceExtra) with one column list, and the
	// dispatch loop has no use for the link -- adding it there would widen the
	// hottest query in the system to carry a field nobody reads.
	//
	// So "" means either "not a continuation" OR "you did not get this from
	// GetWorkflowByID". Stated rather than left to be discovered, because a
	// field that is populated on one path and empty on another is exactly the
	// shape that reads as data.
	ContinuedFrom string `json:"continued_from,omitempty"`

	// ReclaimCount is how many times ReapStaleInstances has taken this
	// workflow back from a worker that stopped heartbeating. cleat#1008.
	//
	// It is NOT a bound and nothing compares it to a limit. Every cause of
	// repeated reclaim that survives the worker's own default limits is
	// infrastructure rather than workload -- a runaway guest is interrupted by
	// --wasm-instance-timeout, --wasm-wall-clock-ceiling or --wasm-memory-max-mb
	// and becomes a terminal workflow failure, not a worker death -- so what
	// reaches this counter is host OOM, node failure, deploy and SIGKILL.
	// Dead-lettering past a threshold would turn a node being redeployed into
	// permanent failure of a workflow that did nothing wrong. The count is
	// recorded so an operator can SEE a reclaim loop; whether anything should
	// act on it is a separate decision that now has something to read.
	//
	// Generation cannot answer this question, which is why the column exists:
	// it counts claims, and the ordinary suspend/resume path drives it. A
	// workflow that completed successfully without ever being reclaimed has
	// been measured at generation 12. See
	// engine/generation_is_not_a_reclaim_count_test.go.
	//
	// POPULATED ON BOTH READ PATHS: GetWorkflowByID and ListWorkflows. Not on
	// the claim path, and the distinction is the whole of the argument.
	//
	// This comment said "GetWorkflowByID sets it and nothing else does" until
	// cleat#1123, and cited "the hottest query in the system" for not widening
	// the others. That objection is about the CLAIM query -- the dispatch loop
	// runs it continuously and has no use for the value -- and the claim path
	// has its own column list and its own scanner
	// (Dialect.scanWorkflowInstanceExtra), so it is untouched. ListWorkflows is
	// a user-facing endpoint reached once per page view, and it reads
	// Dialect.workflowInstanceColumns(), which now selects the column.
	//
	// Carrying it there is not a nicety. The field has no omitempty, and
	// deliberately so -- see engine/reclaim_count_records_reclaims_only_test.go,
	// where dropping a zero is argued against because 0 is the answer for most
	// workflows. That decision is only safe if every path that serialises the
	// field has actually read it: a 0 from a path that never SELECTed the
	// column is indistinguishable from "never reclaimed", so the list reported
	// a confident 0 for every run, including one in the reclaim loop the
	// column exists to surface.
	//
	// So 0 now means "never reclaimed" on either read path.
	// engine/list_workflows_returns_every_field_test.go enforces it.
	ReclaimCount int64 `json:"reclaim_count"`

	// WriteFailureSuspends is how many consecutive segments of this run ended in a failed event write (cleat#4167). It is populated by
	// the claims: ClaimWorkflows, ClaimStickyWorkflows, and ClaimWorkflow, which delegates to ClaimWorkflows on every store. It is nil
	// on every read path (GetWorkflowByID, ListWorkflows, ...), and nil means "not read", never "zero". The worker clears the counter
	// when this is nil, so a path that does not read it can cause an extra clear and never a missed one. json:"-": it is not an API
	// field.
	WriteFailureSuspends *int64 `json:"-"`

	// PluginCheckReleases is how many consecutive times a worker released this run because it lacks a plugin the run's binary names
	// (cleat#4857). It is populated by the same claims as WriteFailureSuspends, and nil means "not read" on every other path, never
	// "zero": the worker never fails a run on a nil count, and clears a possibly-stale one. json:"-": it is not an API field.
	PluginCheckReleases *int64 `json:"-"`

	// CapabilityCheckReleases is how many consecutive times a worker released this run because it does not serve a capability the run's
	// binary requires (cleat#4946). It is its own column, never the shared plugin_check counter: the two bounds are independent, and a
	// claim that passes one must not reset the other. Populated by the same claims as WriteFailureSuspends, and nil means "not read" on
	// every other path, never "zero": the worker never fails a run on a nil count, and clears a possibly-stale one. json:"-": it is not
	// an API field.
	CapabilityCheckReleases *int64 `json:"-"`
}

// GenerationKey identifies one execution's claim on a run: the run it is
// executing and the generation it was claimed at. cleat#2008.
//
// A worker's in-flight executions are not interchangeable with the run IDs
// alone -- a run can be reclaimed and re-claimed by the SAME worker (the
// probe in cleat#2008 is exactly that), and the two executions share a
// WorkflowID but not a Generation. HeartbeatBatchFenced is keyed on the
// pair for that reason: it must tell the two apart.
type GenerationKey struct {
	WorkflowID string
	Generation int64
}

// Disabled reports whether this schedule has been retired.
//
// Exists for the same reason WorkflowDef.Disabled() does: the question callers
// ask is "should this schedule fire", and DisabledAt != nil is easy to write as
// DisabledAt == nil by accident in a negated condition. That risk is higher
// here than anywhere else in the entity class, because this is the one member
// whose previous spelling ran the other way -- code and habits written against
// `enabled` read true for the live case.
func (s Schedule) Disabled() bool { return s.DisabledAt != nil }

// Schedule is a row from workflow_schedules.
type Schedule struct {
	Name           string          `json:"name"`
	DefName        string          `json:"def_name"`
	EntryPoint     string          `json:"entry_point"`
	CronExpression string          `json:"cron_expression"`
	Input          json.RawMessage `json:"input"`

	// DisabledAt is when this schedule was retired. nil means live, and a live
	// schedule is the only kind GetDueSchedules and admin.get_due_schedules()
	// return.
	//
	// cleat#1702 replaced an `enabled BOOLEAN` column with this one (migration
	// 089/077/081), and that conversion INVERTED POLARITY: enabled=true meant
	// live. It is the reason the contract picked a timestamp -- `enabled` and
	// `deprecated` were the same idea at opposite polarity, so a generic
	// "is this live?" helper over the entity class was silently backwards for
	// exactly one member. Prefer Disabled() to reading this field in a negated
	// condition, for the same reason WorkflowDef.Disabled() exists.
	//
	// Values backfilled by the conversion are an UPPER BOUND: the boolean
	// recorded that a schedule was disabled and never when.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`

	NextRunAt time.Time  `json:"next_run_at"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`

	// Timezone is the IANA zone the cron expression's wall-clock fields are
	// evaluated in (see engine.NextCronTimeIn). Empty means
	// DefaultScheduleTimezone; the stores write 'UTC' rather than '' so the
	// column is never ambiguous about whether a zone was chosen.
	Timezone string `json:"timezone"`

	// MisfirePolicy decides what a firing missed during an outage means:
	// "catch_up" (default) delivers the backlog one instant per tick up to
	// CatchUpLimit, "skip" resumes at the next future instant. Empty means
	// the default.
	MisfirePolicy string `json:"misfire_policy"`

	// CatchUpLimit bounds how many owed firings catch_up will work through
	// before giving up and resuming in the future. Zero means the default;
	// see engine.DefaultCatchUpLimit.
	CatchUpLimit int `json:"catch_up_limit"`

	// OverlapPolicy decides what happens when an instant arrives and the run
	// this schedule started last has not finished: "allow" (default, and what
	// the scheduler has always done) or "skip". Empty means the default.
	OverlapPolicy string `json:"overlap_policy"`

	// LastRunID is the run this schedule started most recently. It is what
	// makes OverlapPolicy "skip" answerable at all -- without it there is no
	// way to tell a run this schedule started from any other run of the same
	// definition.
	LastRunID string `json:"last_run_id,omitempty"`

	// TenantID owns this schedule, and is the tenant the runs it starts belong
	// to.
	//
	// Populated on read. It is NOT read from the caller on CreateSchedule --
	// the stores write their own s.tenantID there, so a caller cannot create a
	// schedule for a tenant it is not scoped to.
	TenantID string `json:"tenant_id"`

	// IdempotencyKey is the caller-supplied Idempotency-Key that created this
	// schedule, and is what lets POST /api/schedules tell a retry from a name
	// collision. Empty means the schedule was created without one, which is a
	// fact about it rather than a gap -- see migrations/postgres/072.
	//
	// WRITE-ONLY, and `json:"-"` is the point rather than tidiness. A key is a
	// secret in the weak sense that knowing one lets a caller join or displace
	// another caller's retry, and ListSchedules is readable by anything holding
	// the tenant's credentials. It goes in and is never handed back.
	//
	// There is deliberately no InputDigest field beside it. The digest is
	// computed by the store, over the same value the store writes to `input`,
	// so a caller cannot present a digest that disagrees with the input it is
	// sending -- which is the one way a mismatch check can be made to pass
	// against input it has not seen.
	IdempotencyKey string `json:"-"`
}

// PromiseInfo holds the state of a cleat promise.
type PromiseInfo struct {
	PromiseID   string     `json:"promise_id"`
	PromiseName string     `json:"promise_name"`
	Status      string     `json:"status"`
	Result      string     `json:"result,omitempty"`
	ErrorMsg    string     `json:"error_msg,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
}

// ConcurrencyKeyInfo holds the state of an acquired concurrency key.
type ConcurrencyKeyInfo struct {
	KeyHash    []byte    `json:"key_hash"`
	KeyText    string    `json:"key_text"`
	WorkflowID string    `json:"workflow_id"`
	AcquiredAt time.Time `json:"acquired_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// UpdateRequestInfo holds the state of an incoming update request.
type UpdateRequestInfo struct {
	WorkflowID string `json:"workflow_id"`
	// RequestID identifies this request. UpdateName does NOT: cleat#1416 made a
	// name reusable, so a workflow can hold several requests that share one.
	RequestID  string `json:"request_id"`
	UpdateName string `json:"update_name"`

	// Payload is the CALLER'S BYTES, handed to the update handler as sent. A
	// value that is not JSON arrives as it was passed (cleat#3903), which is why
	// the readers run it through decodeJSONPayload: that unwraps a JSON string
	// and returns its content verbatim, rather than re-serializing it.
	Payload string `json:"payload"`

	PromiseID string `json:"promise_id,omitempty"`
	// Caller is the caller document's text, as CreateUpdateRequestWithCaller stored it, and "" when the row has none. Nothing in engine decodes it (design row 8: a later field inside
	// the same document must verify without a second read-side release). `json:"-"` keeps it out of every marshalled form; showing it to a guest is a later task's job.
	Caller string `json:"-"`
	Status string `json:"status"`

	// Result is JSON TEXT handed onward, NOT the caller's bytes: it is
	// compacted (canonical spacing) and a string result KEEPS its quotes, so a
	// caller can always unmarshal it. The readers therefore compact
	// (compactJSONString) rather than unwrap -- the same convention GetPromise
	// uses (cleat#3807, cleat#3929).
	//
	// DO NOT "make Payload and Result consistent". They sit side by side and
	// their contracts differ: unwrapping a result would turn `"yes"` into
	// `yes`, which is not JSON. See Payload's comment for the other half.
	Result string `json:"result,omitempty"`

	ErrorMsg  string    `json:"error_msg,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// WorkflowMemoryStats holds distribution statistics for per-definition memory usage.
type WorkflowMemoryStats struct {
	DefName     string  `json:"def_name"`
	MinBytes    int64   `json:"min_bytes"`
	AvgBytes    float64 `json:"avg_bytes"`
	MaxBytes    int64   `json:"max_bytes"`
	P10         int64   `json:"p10"`
	P25         int64   `json:"p25"`
	P50         int64   `json:"p50"`
	P75         int64   `json:"p75"`
	P90         int64   `json:"p90"`
	P99         int64   `json:"p99"`
	SampleCount int     `json:"sample_count"`
}

// WorkflowFilter contains optional filter parameters for listing workflow instances.
// Empty/zero values mean "no filter" for that parameter.
type WorkflowFilter struct {
	Status        string
	InputContains string
	// ResultContains is the counterpart to InputContains for the result
	// payload. Both are UNINDEXED on every dialect and deliberately so: a
	// trigram index over serialized JSON amplifies every write. They are
	// separate parameters so that the cost is chosen rather than inherited --
	// Search used to include both and made every search pay for them.
	ResultContains string
	ErrorContains  string
	// Search is a substring match over def_name and error_msg -- the two short,
	// indexable columns. It deliberately does NOT cover input or result; ask
	// for those with InputContains and ResultContains.
	Search string
	Offset int
	Limit  int

	// The four below address columns the row already carries. Before them the
	// only way to ask "the runs of workflow X" was Search, a four-way substring
	// LIKE over input, result, error_msg and def_name -- so it also matched
	// unrelated runs whose PAYLOAD contained the string, and gave no signal
	// about which column matched. cleat#1183, and cleat#1122 from a second
	// upstream asking for the same surface.

	// DefName matches def_name exactly. Search is substring and spans four
	// columns; this is the targeted form.
	DefName string
	// ExcludeDefNames removes runs whose def_name is in this set, and it is the
	// INVERSE of DefName: a list of what not to show rather than what to show.
	//
	// It exists so an exclusion can be applied by the QUERY rather than by the
	// caller filtering a page after it has been fetched (cleat#3009). That
	// distinction is not cosmetic: a post-page filter is applied AFTER offset and
	// limit, so pages come back shorter than the limit and any total the caller
	// computes is approximate. Here the count and the page see the same rows,
	// because both go through applyWorkflowFilters.
	//
	// Ordered and exact, matching def_name as DefName does. Empty means no
	// exclusion, which is the pre-cleat#3009 behaviour and the default for every
	// caller that does not set it.
	ExcludeDefNames []string
	// ErrorCode matches error_code exactly. Cancellation is an error code
	// rather than a status, so without this a cancelled run cannot be selected
	// as a class at all.
	ErrorCode string
	// IDPrefix matches the start of the run id. `id` is text on all three
	// dialects (TEXT / VARCHAR(255) / NVARCHAR(255)), so this needs no cast.
	IDPrefix string

	// ConcurrencyKey matches the key a run asked for, exactly.
	//
	// cleat#1172: when a start is refused for a key conflict the two questions
	// are what holds it and for how long. The refusal now names the holder
	// (#1230), but an operator looking at a STUCK key has no run id to start
	// from -- they have the key, which is the thing they typed. This is the
	// route from the key back to the runs.
	//
	// Matches on concurrency_key, the text, not concurrency_key_hash. An
	// operator has the key string; making them hash it first to search for it
	// would be a worse API than not having the filter.
	ConcurrencyKey string
	// StartedAfter and StartedBefore bound created_at, inclusive of after and
	// exclusive of before -- the usual half-open interval, so adjacent windows
	// tile without double-counting a row on the boundary.
	StartedAfter  time.Time
	StartedBefore time.Time

	// QueryState selects runs by what they published (cleat#3775): every key here must be published
	// by the run with exactly this value. An empty map is no filter. At most MaxQueryStateFilterPairs
	// pairs, ANDed; any more is ErrQueryStateFilterTooManyPairs.
	//
	// It is equality on strings and not a search: a run's query state is a map[string]string. On
	// PostgreSQL it compiles to `query_state @> '{"key":"value",...}'`, the containment form, so an
	// index an operator adds with `USING gin (query_state jsonb_path_ops)` is used with no change here.
	// There is none by default, on purpose: the index taxes every write on a table most deployments
	// never search (docs/how-to/find-a-run.md has the numbers). On a worker running
	// --encrypt-sensitive-payloads the column is ciphertext, so ListWorkflows and CountWorkflows refuse
	// the filter with ErrQueryStateFilterUnavailableUnderEncryption rather than answering "no match".
	// GET /api/workflows answers it anyway, in the worker, over a window of recent runs, through
	// QueryStateWindowSearcher (query_state_window.go) -- that is not these two methods' job, because its
	// answer carries what it covered and a []WorkflowInstance cannot.
	QueryState map[string]string

	// The three below are the operators beside QueryState's equality (cleat#4541), and each is ANDed with
	// every other condition. All three count toward the same MaxQueryStateFilterPairs cap, one per key.
	//
	// QueryStateNe selects runs whose published state does NOT hold key = value, and that INCLUDES a run that
	// never published the key. It is the complement of QueryState's equality, so the count for `=` and the
	// count for `!=` add up to every run. A caller who wants "published, and different" asks for
	// IncludeState and drops the runs that carry no such key, or uses QueryStateIn over the values the key
	// can hold.
	QueryStateNe map[string]string
	// QueryStateIn selects runs that published key with one of these values. A run that did not publish the
	// key is not selected. At most MaxQueryStateFilterValues values a key; an empty slice is no condition.
	QueryStateIn map[string][]string
	// QueryStateNotIn is the complement of QueryStateIn: runs whose published value for key is none of
	// these, including a run that never published the key.
	QueryStateNotIn map[string][]string

	// IncludeState asks ListWorkflows to return each run's published state in WorkflowInstance.State
	// (cleat#4541). It adds the column to the statement the listing already runs, so it costs bytes and no
	// second query, and it is the state the filters above see: what the run had published when its last
	// segment ended. Not read by CountWorkflows. StateKeys, when set, keeps only those keys in the result.
	IncludeState bool
	StateKeys    []string
	// MaxStateBytes, when positive, bounds the published state (keys and values summed) a listing that sets
	// IncludeState can return. A page over the budget returns a *ListedStateTooLargeError.
	// State ordering checks the completeness of the selected page before reporting its budget result.
	// A zero limit leaves the budget unbounded.
	MaxStateBytes int

	// OrderBy is "" (the default order) or ListOrderCreatedAt. OrderState
	// selects a published state key on stores that support state ordering.
	// OrderAsc sets the direction for the primary order and tie breaks.
	OrderBy    string
	OrderState string
	OrderAsc   bool
	// AfterStateOrderRead checks the final state-order attempt before any page
	// is returned, including a page selected again after a deletion.
	AfterStateOrderRead func(context.Context) error
	// After, when set, keeps only the runs strictly after that position in the listing's order: a KEYSET, which
	// pages without the shift an offset suffers when a run arrives at the front. It cannot be combined with
	// Offset (ErrListCursorWithOffset). CountWorkflows ignores it, so the total stays the total of the filter.
	After *WorkflowListPosition
}

// WorkflowListPosition marks the last run of a page with its ID, timestamp or
// state sort value, and shard name for state ordering across shards.
type WorkflowListPosition struct {
	StateSortValue *StateSortValue
	Shard          string
	CreatedAt      time.Time
	ID             string
}

// queryStateConditionCount is how many conditions the published-state filter carries: one per key in each
// of the four forms. It is what MaxQueryStateFilterPairs bounds.
func (f WorkflowFilter) queryStateConditionCount() int {
	return len(f.QueryState) + len(f.QueryStateNe) + len(f.QueryStateIn) + len(f.QueryStateNotIn)
}

// HasQueryStateCondition reports whether the listing must match on published state at all. The places that
// ask this (the tenant predicate named in the SQL, the sealing refusal, the window search) used to ask
// len(QueryState) > 0, and would have let an operator through unguarded.
func (f WorkflowFilter) HasQueryStateCondition() bool {
	return f.queryStateConditionCount() > 0
}

// RoutingRule represents a traffic-splitting rule for A/B testing.
type RoutingRule struct {
	ID            string
	WorkflowName  string
	TargetVersion int
	Weight        float64
}

// WorkflowStore is the database interface for the worker.
