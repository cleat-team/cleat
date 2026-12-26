// Package contract holds the developer-contract capability registry and the loader
// that reads the two advertisement forms (cleat#4946 slice 1).
//
// A capability is a stable string id naming one developer-contract commitment. The
// registry has two kinds: `call.*` (one per export of engine/imports.go, one to one)
// and `guarantee.*` (only where contract text in API terms exists). The registry is
// developer-contract data and is embedded in tools at build time.
//
// The tier advertisement is operator-contract data and has two forms: a YAML file
// shipped with an implementation, and the JSON `GET /api/admin/capabilities` serves.
// One loader reads all three modes:
//
//	conformance (Load + Conformance)  the tier guard in CI
//	serve       (Load + Serve)        a worker at startup, for its own file form
//	validate    (Load + Validate)     on any advertisement a caller holds
//
// An unknown id fails closed in every mode: a silently ignored id would be a claim
// of a capability the developer contract does not define.
//
// This package imports the standard library and gopkg.in/yaml.v3 only. It must not
// import engine: engine links wasmtime under the cgo build tag, and the Lint job's
// chained `go test ./contract/` runs before that job prepares the wasmtime library.
// The ABI version is data in the YAML; cmd/cleat-worker pins it to wasm's copy.
package contract

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// SupportedSchemaVersion is the only schema_version this loader reads. A different
// one is refused in every mode rather than guessed at.
const SupportedSchemaVersion = 1

// SupportedABIVersion is the ABI version this registry describes. It is a copy of
// wasm.CurrentABIVersion; cmd/cleat-worker's pin test keeps the two equal, because
// this package must not import engine or wasm (see the package doc).
const SupportedABIVersion = 1

// Call id prefixes and the closed kind/role vocabularies.
const (
	KindCall      = "call"
	KindGuarantee = "guarantee"

	RoleWorkflowFacing = "workflow-facing"
	RolePlumbing       = "plumbing"
	RoleLegacyNoop     = "legacy-noop"

	// state sources in the served form's `by` field.
	ByFlag            = "flag"
	ByDatabaseSetting = "database-setting"
	ByDialect         = "dialect"
	BySharding        = "sharding"

	// The two ids whose state this slice knows how to compute. Pinned as constants
	// so BuildServed and its tests cannot disagree about the spelling.
	IDWorkflowFetch = "call.cleat_fetch"
	IDChangeFeed    = "guarantee.change-feed.cursor-expiry"

	FlagWorkflowFetch       = "--enable-workflow-fetch"
	NameChangeFeedSwitch    = "the change-feed switch (admin.change_feed_enable)"
	NameShardedWorker       = "sharded worker"
	nameUnshardedWorkerName = "unsharded worker"
)

// Finding codes, from the closed set in tier-capabilities.md §9.6.
const (
	TierLacksCapability  = "tier-lacks-capability"
	NoTierImplements     = "no-tier-implements"
	DisabledByDeployment = "disabled-by-deployment"
	NotInRegistry        = "not-in-registry"
	InvalidTierSet       = "invalid-tier-set"
)

// Dialects is the closed set `only.dialect` accepts. It is exported so
// cmd/cleat-worker can pin it against engine.Dialect (this package cannot import
// engine), and scripts/check-capabilities.py reads the same declaration by its
// anchor. Keep the three in step: the values are engine.Dialect's, and tiers.yaml's
// `dialects:` list.
var Dialects = []string{"postgres", "mysql", "mssql"}

func isDialect(s string) bool {
	for _, d := range Dialects {
		if d == s {
			return true
		}
	}
	return false
}

func isRole(s string) bool {
	return s == RoleWorkflowFacing || s == RolePlumbing || s == RoleLegacyNoop
}

func isKind(s string) bool {
	return s == KindCall || s == KindGuarantee
}

// Registry is the developer contract, one row per commitment.
type Registry struct {
	SchemaVersion   int          `yaml:"schema_version"`
	RegistryVersion int          `yaml:"registry_version"`
	ABIVersion      int          `yaml:"abi_version"`
	Capabilities    []Capability `yaml:"capabilities"`

	index map[string]Capability
}

// Capability is one registry row. `removed_registry` is optional; absent means the
// id is still live.
type Capability struct {
	ID              string   `yaml:"id"`
	Kind            string   `yaml:"kind"`
	Role            string   `yaml:"role"`
	Spec            string   `yaml:"spec"`
	SinceRegistry   int      `yaml:"since_registry"`
	Wit             []string `yaml:"wit"`
	RemovedRegistry *int     `yaml:"removed_registry"`
}

// Capability returns the row for id, if the registry has one.
func (r *Registry) Capability(id string) (Capability, bool) {
	c, ok := r.index[id]
	return c, ok
}

// liveIDs is the set of rows live at registry_version v: introduced at or before v,
// and not removed at or before v. R1 and R2 both judge against this.
func (r *Registry) liveIDs(v int) map[string]Capability {
	out := make(map[string]Capability, len(r.index))
	for id, c := range r.index {
		if c.SinceRegistry <= v && (c.RemovedRegistry == nil || *c.RemovedRegistry > v) {
			out[id] = c
		}
	}
	return out
}

// FileAdvertisement is the file form of a tier advertisement
// (tier-capabilities.md §6.2). It has no json tags: it is never served.
type FileAdvertisement struct {
	SchemaVersion   int              `yaml:"schema_version"`
	DeploymentTier  string           `yaml:"deployment_tier"`
	Implementation  string           `yaml:"implementation"`
	RegistryVersion int              `yaml:"registry_version"`
	Capabilities    []FileCapability `yaml:"capabilities"`
	Limits          Limits           `yaml:"limits"`
}

// FileCapability is one entry in the file form: a bare id string, or a mapping with
// id and an optional `only:` qualifier. See UnmarshalYAML.
type FileCapability struct {
	ID   string
	Only *Only
}

// Only narrows a claim to a shape. A nil field is unconstrained on that axis; the
// decoding rules refuse an `only:` that constrains nothing.
type Only struct {
	Dialect []string `yaml:"dialect"`
	Sharded *bool    `yaml:"sharded"`

	// empty records an `only:` that claims the id in no shape, so
	// FileCapability.UnmarshalYAML can fail closed with an error naming the id.
	empty bool
}

// Includes reports whether this process's shape is one the claim covers.
func (o *Only) Includes(shape Shape) bool {
	if o == nil {
		return true
	}
	if o.Dialect != nil {
		found := false
		for _, d := range o.Dialect {
			if d == shape.Dialect {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if o.Sharded != nil && *o.Sharded != shape.Sharded {
		return false
	}
	return true
}

// exclusionBy returns the shape fact that excludes this id, if one does. Dialect
// wins over sharding when both apply, which keeps the served form's `by`
// deterministic (tier-capabilities.md §6.2, "the two are told apart by name").
func exclusionBy(o *Only, shape Shape) (StateSource, bool) {
	if o == nil {
		return StateSource{}, false
	}
	if o.Dialect != nil {
		found := false
		for _, d := range o.Dialect {
			if d == shape.Dialect {
				found = true
				break
			}
		}
		if !found {
			return StateSource{Kind: ByDialect, Name: shape.Dialect}, true
		}
	}
	if o.Sharded != nil && *o.Sharded != shape.Sharded {
		name := NameShardedWorker
		if !shape.Sharded {
			name = nameUnshardedWorkerName
		}
		return StateSource{Kind: BySharding, Name: name}, true
	}
	return StateSource{}, false
}

// UnmarshalYAML enforces the file form's closed vocabulary by hand. yaml.v3's
// KnownFields does not reach a type with a custom unmarshaler (Node.Decode builds a
// decoder with knownFields false), so an unknown key inside a capability entry would
// otherwise be silently dropped before any rule could see it.
func (fc *FileCapability) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		if err := value.Decode(&fc.ID); err != nil {
			return fmt.Errorf("capability entry must be an id string: %w", err)
		}
		if fc.ID == "" {
			return errors.New("capability entry is an empty id")
		}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("capability entry must be an id string or a mapping, not %s", yamlKindName(value.Kind))
	}
	var idNode, onlyNode *yaml.Node
	for i := 0; i+1 < len(value.Content); i += 2 {
		k, v := value.Content[i], value.Content[i+1]
		switch k.Value {
		case "id":
			if idNode != nil {
				return errors.New(`duplicate key "id" in a capability entry`)
			}
			idNode = v
		case "only":
			if onlyNode != nil {
				return errors.New(`duplicate key "only" in a capability entry`)
			}
			onlyNode = v
		default:
			return fmt.Errorf("unknown key %q in capability%s (want id or only)", k.Value, idHint(value))
		}
	}
	if idNode != nil {
		if err := idNode.Decode(&fc.ID); err != nil {
			return fmt.Errorf("capability id: %w", err)
		}
	}
	if fc.ID == "" {
		return errors.New("a capability mapping must carry an id")
	}
	if onlyNode != nil {
		var o Only
		if err := onlyNode.Decode(&o); err != nil {
			return fmt.Errorf("capability %q: %w", fc.ID, err)
		}
		if o.empty {
			return fmt.Errorf("capability %q: only: claims the id in no shape; write the id as a bare string or grant it a shape", fc.ID)
		}
		fc.Only = &o
	}
	return nil
}

func idHint(mapping *yaml.Node) string {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == "id" {
			var s string
			if err := mapping.Content[i+1].Decode(&s); err == nil && s != "" {
				return " " + fmt.Sprintf("%q", s)
			}
		}
	}
	return ""
}

// UnmarshalYAML enforces the `only:` closed vocabulary and refuses a vacuous
// qualifier. It cannot name the capability (it does not know it), so it records
// emptiness and FileCapability.UnmarshalYAML reports it with the id.
func (o *Only) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("only: must be a mapping of dialect and/or sharded, not %s", yamlKindName(value.Kind))
	}
	if len(value.Content) == 0 {
		o.empty = true
		return nil
	}
	sawDialect := false
	for i := 0; i+1 < len(value.Content); i += 2 {
		k, v := value.Content[i], value.Content[i+1]
		switch k.Value {
		case "dialect":
			if sawDialect {
				return errors.New(`duplicate key "dialect" in only:`)
			}
			sawDialect = true
			if v.Kind != yaml.SequenceNode {
				return errors.New("only: dialect must be a list of dialect names")
			}
			for _, item := range v.Content {
				var d string
				if err := item.Decode(&d); err != nil {
					return fmt.Errorf("only: dialect entry: %w", err)
				}
				if !isDialect(d) {
					return fmt.Errorf("unknown dialect %q in only: (want one of %s)", d, strings.Join(Dialects, ", "))
				}
				o.Dialect = append(o.Dialect, d)
			}
			if len(o.Dialect) == 0 {
				o.empty = true
			}
		case "sharded":
			if o.Sharded != nil {
				return errors.New(`duplicate key "sharded" in only:`)
			}
			var b bool
			if err := v.Decode(&b); err != nil {
				return fmt.Errorf("only: sharded must be true or false: %w", err)
			}
			o.Sharded = &b
		default:
			return fmt.Errorf("unknown key %q in only: (want dialect or sharded)", k.Value)
		}
	}
	return nil
}

func yamlKindName(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "a document"
	case yaml.SequenceNode:
		return "a list"
	case yaml.MappingNode:
		return "a mapping"
	case yaml.ScalarNode:
		return "a scalar"
	case yaml.AliasNode:
		return "an alias"
	default:
		return "an unknown node"
	}
}

// Limits is the advertisement's closed limits vocabulary (R7). max-body-size is
// int64 because the worker's --max-body-size is; wasm-instance-timeout is a duration
// string ("30s") in both forms.
type Limits struct {
	MaxBodySize          int64  `yaml:"max-body-size" json:"max-body-size"`
	MaxPriorityMagnitude int    `yaml:"max-priority-magnitude" json:"max-priority-magnitude"`
	WasmMemoryMaxMB      int    `yaml:"wasm-memory-max-mb" json:"wasm-memory-max-mb"`
	WasmInstanceTimeout  string `yaml:"wasm-instance-timeout" json:"wasm-instance-timeout"`
	MaxQueued            int    `yaml:"max-queued" json:"max-queued"`
}

// ServedAdvertisement is the served form (tier-capabilities.md §6.2): the
// declared wire type with json tags. Every slice is always allocated so an empty
// state marshals as [] and never null.
type ServedAdvertisement struct {
	SchemaVersion   int          `json:"schema_version"`
	DeploymentTier  string       `json:"deployment_tier"`
	Implementation  string       `json:"implementation"`
	RegistryVersion int          `json:"registry_version"`
	Capabilities    []string     `json:"capabilities"`
	Disabled        []StateEntry `json:"disabled"`
	Unavailable     []StateEntry `json:"unavailable"`
	Limits          Limits       `json:"limits"`
}

// StateEntry is one id in a non-served state, with the source that decides it.
type StateEntry struct {
	ID string      `json:"id"`
	By StateSource `json:"by"`
}

// StateSource names the flag, database setting or shape fact behind a state.
type StateSource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Shape is the process facts the served form is resolved against.
type Shape struct {
	Dialect string
	Sharded bool
	// WorkflowFetchEnabled is --enable-workflow-fetch. It must be set explicitly:
	// left at its zero value, a flag-on worker would misreport call.cleat_fetch as
	// disabled, and the flag-off case cannot tell the two apart.
	WorkflowFetchEnabled bool
}

// Finding is one verdict about an advertisement or a tier
// (tier-capabilities.md §9.6).
type Finding struct {
	Code   string
	ID     string
	Kind   string
	Spec   string
	Detail string
}

func (f Finding) String() string {
	if f.ID != "" {
		return fmt.Sprintf("%s %s: %s", f.Code, f.ID, f.Detail)
	}
	return fmt.Sprintf("%s: %s", f.Code, f.Detail)
}

// SwitchReader reads the change-feed switch. It is invoked lazily: only an id whose
// `only:` does not exclude this shape can reach the switch row, so MySQL, SQL Server
// and a sharded worker never send a PostgreSQL-shaped SELECT over their own pool.
type SwitchReader func() (bool, error)

// Advertisement is a Validate input: a file form or a served form. The interface is
// sealed (unexported methods, both implementors live here), so a caller can pass one
// but cannot invent a third form.
type Advertisement interface {
	isAdvertisement()
	registryVersion() int
	advertisedIDs() []string
	servedForm() bool
}

func (*FileAdvertisement) isAdvertisement() {}

func (a *FileAdvertisement) registryVersion() int { return a.RegistryVersion }

func (a *FileAdvertisement) advertisedIDs() []string {
	out := make([]string, 0, len(a.Capabilities))
	for _, c := range a.Capabilities {
		out = append(out, c.ID)
	}
	return out
}

func (*FileAdvertisement) servedForm() bool { return false }

func (*ServedAdvertisement) isAdvertisement() {}

func (a *ServedAdvertisement) registryVersion() int { return a.RegistryVersion }

// advertisedIDs is the union of the served form's three states: R1 applies over
// every id the form names, whichever state it is in.
func (a *ServedAdvertisement) advertisedIDs() []string {
	out := make([]string, 0, len(a.Capabilities)+len(a.Disabled)+len(a.Unavailable))
	out = append(out, a.Capabilities...)
	for _, e := range a.Disabled {
		out = append(out, e.ID)
	}
	for _, e := range a.Unavailable {
		out = append(out, e.ID)
	}
	return out
}

func (*ServedAdvertisement) servedForm() bool { return true }

//go:embed capabilities.yaml
var embedded []byte

// Load decodes and validates the embedded registry. It is the front door of all
// three read modes.
func Load() (*Registry, error) {
	r, err := parseRegistry(embedded)
	if err != nil {
		return nil, fmt.Errorf("contract: embedded registry: %w", err)
	}
	return r, nil
}

// ParseRegistry decodes a registry from the caller's bytes (the validator's
// --registry override, cleat#4946 slice 2). It is Load's parse path with the
// caller's bytes, so an override and the embedded registry cannot disagree
// about the rules: the same vocabulary and the same abi_version check apply.
func ParseRegistry(b []byte) (*Registry, error) {
	return parseRegistry(b)
}

func parseRegistry(b []byte) (*Registry, error) {
	var r Registry
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	if r.SchemaVersion != SupportedSchemaVersion {
		return nil, fmt.Errorf("schema_version %d is not supported (this loader reads %d)", r.SchemaVersion, SupportedSchemaVersion)
	}
	if r.ABIVersion != SupportedABIVersion {
		return nil, fmt.Errorf("abi_version %d is not supported (this loader describes ABI %d)", r.ABIVersion, SupportedABIVersion)
	}
	if r.RegistryVersion < 1 {
		return nil, fmt.Errorf("registry_version %d is not positive", r.RegistryVersion)
	}
	r.index = make(map[string]Capability, len(r.Capabilities))
	for i, c := range r.Capabilities {
		if err := validateCapability(c, i); err != nil {
			return nil, err
		}
		if _, dup := r.index[c.ID]; dup {
			return nil, fmt.Errorf("capability %q appears more than once", c.ID)
		}
		r.index[c.ID] = c
	}
	return &r, nil
}

func validateCapability(c Capability, i int) error {
	if c.ID == "" {
		return fmt.Errorf("capability %d has no id", i)
	}
	if !isKind(c.Kind) {
		return fmt.Errorf("capability %q: kind %q is not call or guarantee", c.ID, c.Kind)
	}
	if !isRole(c.Role) {
		return fmt.Errorf("capability %q: role %q is not one of %s, %s, %s", c.ID, c.Role, RoleWorkflowFacing, RolePlumbing, RoleLegacyNoop)
	}
	if c.SinceRegistry < 1 {
		return fmt.Errorf("capability %q: since_registry %d is not positive", c.ID, c.SinceRegistry)
	}
	if c.Kind == KindCall && !strings.HasPrefix(c.ID, "call.") {
		return fmt.Errorf("capability %q: a call id must start with \"call.\"", c.ID)
	}
	if c.Kind == KindGuarantee && !strings.HasPrefix(c.ID, "guarantee.") {
		return fmt.Errorf("capability %q: a guarantee id must start with \"guarantee.\"", c.ID)
	}
	return nil
}

// ParseAdvertisement decodes the file form with its closed vocabularies enforced.
// This is the one parse entry point for the file form: every call site that has
// bytes goes through it, including the worker's embedded copy.
func ParseAdvertisement(b []byte) (*FileAdvertisement, error) {
	var a FileAdvertisement
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("contract: parse advertisement: %w", err)
	}
	if a.SchemaVersion != SupportedSchemaVersion {
		return nil, fmt.Errorf("contract: advertisement schema_version %d is not supported (this loader reads %d)", a.SchemaVersion, SupportedSchemaVersion)
	}
	if a.RegistryVersion < 1 {
		return nil, fmt.Errorf("contract: advertisement registry_version %d is not positive", a.RegistryVersion)
	}
	return &a, nil
}

// ParseServed decodes the served form and refuses an unknown field or schema
// version. It is the third parse entry point: a served form that came from bytes
// goes through it, so the served form's fail-closed behaviour is exercised from
// bytes and not only from a struct built by hand.
func ParseServed(b []byte) (*ServedAdvertisement, error) {
	var a ServedAdvertisement
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("contract: parse served advertisement: %w", err)
	}
	if a.SchemaVersion != SupportedSchemaVersion {
		return nil, fmt.Errorf("contract: served advertisement schema_version %d is not supported (this loader reads %d)", a.SchemaVersion, SupportedSchemaVersion)
	}
	return &a, nil
}

// Validate applies R1 (subset), R3 (version), R4(i) — pairwise disjoint, and each
// state names its source — when the input is a served form, and the decode-time
// rules R7/R10 (already enforced by the parsers). It never applies R4(ii): that
// needs the process's own file form beside the served form, and only Serve holds
// both.
func Validate(reg *Registry, ad Advertisement) ([]Finding, error) {
	if reg == nil || ad == nil {
		return nil, errors.New("contract: nil registry or advertisement")
	}
	v := ad.registryVersion()
	if v < 1 {
		return []Finding{{Code: InvalidTierSet, Detail: "the advertisement has no positive registry_version"}}, nil
	}
	var out []Finding
	if v > reg.RegistryVersion {
		out = append(out, Finding{
			Code:   InvalidTierSet,
			Detail: fmt.Sprintf("registry_version %d is newer than this tool's %d; update the tool", v, reg.RegistryVersion),
		})
	}
	live := reg.liveIDs(v)
	for _, id := range ad.advertisedIDs() {
		if _, ok := live[id]; !ok {
			out = append(out, Finding{
				Code:   InvalidTierSet,
				ID:     id,
				Detail: fmt.Sprintf("unknown id %q: the registry has no such id live at registry_version %d", id, v),
			})
		}
	}
	if s, ok := ad.(*ServedAdvertisement); ok && s.servedForm() {
		out = append(out, servedDisjointFindings(s)...)
		out = append(out, servedSourceFindings(s)...)
	}
	return out, nil
}

// servedDisjointFindings is R4(i)'s first clause: the three states are pairwise
// disjoint.
func servedDisjointFindings(s *ServedAdvertisement) []Finding {
	seen := make(map[string]string, len(s.Capabilities)+len(s.Disabled)+len(s.Unavailable))
	var out []Finding
	add := func(state string, ids []string) {
		for _, id := range ids {
			if prev, ok := seen[id]; ok {
				out = append(out, Finding{
					Code:   InvalidTierSet,
					ID:     id,
					Detail: fmt.Sprintf("id %q is in both %q and %q; the three served states must be disjoint", id, prev, state),
				})
				continue
			}
			seen[id] = state
		}
	}
	add("capabilities", s.Capabilities)
	disabled := make([]string, 0, len(s.Disabled))
	for _, e := range s.Disabled {
		disabled = append(disabled, e.ID)
	}
	add("disabled", disabled)
	unavailable := make([]string, 0, len(s.Unavailable))
	for _, e := range s.Unavailable {
		unavailable = append(unavailable, e.ID)
	}
	add("unavailable", unavailable)
	return out
}

// stateSourceProblem is R4(i)'s second clause (tier-capabilities.md §6.2): each
// state names the source that decides it, drawn from that state's own vocabulary.
// `disabled` is what an operator can change — a flag or a database setting.
// `unavailable` is a grant no operator setting changes — a dialect or a sharding
// fact. It returns "" when e is valid, and otherwise a sentence naming the defect.
func stateSourceProblem(state string, e StateEntry) string {
	var kinds []string
	switch state {
	case "disabled":
		kinds = []string{ByFlag, ByDatabaseSetting}
	case "unavailable":
		kinds = []string{ByDialect, BySharding}
	default:
		return fmt.Sprintf("the state %q has no source vocabulary", state)
	}
	known := false
	for _, k := range kinds {
		if e.By.Kind == k {
			known = true
			break
		}
	}
	if !known {
		return fmt.Sprintf("by.kind %q is not one of %s", e.By.Kind, strings.Join(kinds, ", "))
	}
	if strings.TrimSpace(e.By.Name) == "" {
		return fmt.Sprintf("by.kind %q names no source; by.name must be non-empty", e.By.Kind)
	}
	return ""
}

// servedSourceFindings is R4(i)'s second clause over a served form: every disabled
// and unavailable entry names the source that decides it.
func servedSourceFindings(s *ServedAdvertisement) []Finding {
	states := []struct {
		name    string
		entries []StateEntry
	}{
		{"disabled", s.Disabled},
		{"unavailable", s.Unavailable},
	}
	var out []Finding
	for _, state := range states {
		for _, e := range state.entries {
			if why := stateSourceProblem(state.name, e); why != "" {
				out = append(out, Finding{
					Code:   InvalidTierSet,
					ID:     e.ID,
					Detail: fmt.Sprintf("id %q is in the %s state with %s", e.ID, state.name, why),
				})
			}
		}
	}
	return out
}

// Conformance applies R1, R2 and R3 over the shipped advertisement(s). R2 is a
// finding here, not a refusal: a tier that advertises less than the registry is
// telling the truth and is non-conforming. R5/R6/R8/R8b/R9 read the tree and are the
// guard's; R7/R10 are enforced at decode.
//
// It has no production caller in slice 1; slice 4 (#4883) wires it.
func Conformance(reg *Registry, ads []*FileAdvertisement) []Finding {
	if reg == nil {
		return []Finding{{Code: InvalidTierSet, Detail: "nil registry"}}
	}
	var out []Finding
	for _, ad := range ads {
		if ad == nil {
			out = append(out, Finding{Code: InvalidTierSet, Detail: "nil advertisement"})
			continue
		}
		v := ad.RegistryVersion
		if v < 1 {
			out = append(out, Finding{Code: InvalidTierSet, Detail: "the advertisement has no positive registry_version"})
			continue
		}
		if v > reg.RegistryVersion {
			out = append(out, Finding{
				Code:   InvalidTierSet,
				Detail: fmt.Sprintf("registry_version %d is newer than this tool's %d; update the tool", v, reg.RegistryVersion),
			})
			continue
		}
		// R1 (Validate also applies R3, already refused above).
		r1, _ := Validate(reg, ad)
		out = append(out, r1...)
		// R2
		for _, id := range missingWorkflowFacing(reg, ad) {
			c, _ := reg.Capability(id)
			out = append(out, Finding{
				Code:   TierLacksCapability,
				ID:     id,
				Kind:   c.Kind,
				Spec:   c.Spec,
				Detail: fmt.Sprintf("%s %q is workflow-facing and live at registry_version %d, and the advertisement does not list it", c.Kind, id, v),
			})
		}
	}
	return out
}

// missingWorkflowFacing is R2's subject: every workflow-facing registry id live at
// the advertisement's version must appear in its capabilities, plain or qualified.
func missingWorkflowFacing(reg *Registry, ad *FileAdvertisement) []string {
	have := make(map[string]bool, len(ad.Capabilities))
	for _, c := range ad.Capabilities {
		have[c.ID] = true
	}
	var missing []string
	for _, c := range reg.Capabilities {
		if c.Role != RoleWorkflowFacing {
			continue
		}
		if c.SinceRegistry > ad.RegistryVersion {
			continue
		}
		if c.RemovedRegistry != nil && *c.RemovedRegistry <= ad.RegistryVersion {
			continue
		}
		if !have[c.ID] {
			missing = append(missing, c.ID)
		}
	}
	return missing
}

// ServeResult is what Serve returns: the built served form, and the R2 ids the file
// form does not list. A non-empty NonConforming list is logged and start continues.
type ServeResult struct {
	Served        ServedAdvertisement
	NonConforming []string
}

// Serve applies R1, R3, R4, R7 and R10 (R7/R10 at decode) and refuses — returns a
// non-nil error — when any of them fails. R2 does not refuse: it is returned in
// NonConforming for the caller to log.
func Serve(reg *Registry, ad *FileAdvertisement, shape Shape, limits Limits, switchReader SwitchReader) (ServeResult, error) {
	if reg == nil || ad == nil {
		return ServeResult{}, errors.New("contract: nil registry or advertisement")
	}
	findings, err := Validate(reg, ad)
	if err != nil {
		return ServeResult{}, err
	}
	if len(findings) > 0 {
		parts := make([]string, len(findings))
		for i, f := range findings {
			parts[i] = f.String()
		}
		return ServeResult{}, fmt.Errorf("contract: advertisement refused: %s", strings.Join(parts, "; "))
	}
	served, err := BuildServed(reg, ad, shape, limits, switchReader)
	if err != nil {
		return ServeResult{}, err
	}
	return ServeResult{Served: served, NonConforming: missingWorkflowFacing(reg, ad)}, nil
}

// BuildServed resolves the file form against this process's shape into the served
// form, and asserts R4(i) and R4(ii) before returning.
//
// The union R4(ii) checks is the file form's FULL id set — every id it lists,
// qualified or not — with each `only:` resolved to a state, never filtered out. A
// shape the qualifier excludes is a state (`unavailable`), not an omission.
//
// The switch reader is invoked lazily, and only by the change-feed row, after the
// `only:` exclusion has been decided. That ordering is what makes worked example 6
// hold by mechanism: MySQL, SQL Server and a sharded worker never read the switch.
func BuildServed(reg *Registry, ad *FileAdvertisement, shape Shape, limits Limits, switchReader SwitchReader) (ServedAdvertisement, error) {
	if reg == nil || ad == nil {
		return ServedAdvertisement{}, errors.New("contract: nil registry or advertisement")
	}
	served := ServedAdvertisement{
		SchemaVersion:   ad.SchemaVersion,
		DeploymentTier:  ad.DeploymentTier,
		Implementation:  ad.Implementation,
		RegistryVersion: ad.RegistryVersion,
		Capabilities:    make([]string, 0, len(ad.Capabilities)),
		Disabled:        make([]StateEntry, 0),
		Unavailable:     make([]StateEntry, 0),
		Limits:          limits,
	}

	var switchOn, switchRead bool
	readSwitch := func() (bool, error) {
		if switchRead {
			return switchOn, nil
		}
		if switchReader == nil {
			return false, errors.New("contract: no change-feed switch reader was supplied")
		}
		v, err := switchReader()
		if err != nil {
			return false, err
		}
		switchOn, switchRead = v, true
		return switchOn, nil
	}

	for _, fc := range ad.Capabilities {
		if by, excluded := exclusionBy(fc.Only, shape); excluded {
			served.Unavailable = append(served.Unavailable, StateEntry{ID: fc.ID, By: by})
			continue
		}
		switch fc.ID {
		case IDWorkflowFetch:
			if !shape.WorkflowFetchEnabled {
				served.Disabled = append(served.Disabled, StateEntry{
					ID: fc.ID,
					By: StateSource{Kind: ByFlag, Name: FlagWorkflowFetch},
				})
				continue
			}
		case IDChangeFeed:
			on, err := readSwitch()
			if err != nil {
				return ServedAdvertisement{}, err
			}
			if !on {
				served.Disabled = append(served.Disabled, StateEntry{
					ID: fc.ID,
					By: StateSource{Kind: ByDatabaseSetting, Name: NameChangeFeedSwitch},
				})
				continue
			}
		}
		served.Capabilities = append(served.Capabilities, fc.ID)
	}

	if err := assertServedConsistent(ad, served); err != nil {
		return ServedAdvertisement{}, err
	}
	return served, nil
}

// assertServedConsistent is R4(i) — disjointness and the source clause — and R4(ii)
// over the form BuildServed just built. It is defensive — on a form this function
// built, correctness follows from the state-resolution above — so the mutation that
// shows it decides anything drops one id's state entry and requires this to go red
// naming the id.
func assertServedConsistent(ad *FileAdvertisement, s ServedAdvertisement) error {
	seen := make(map[string]string, len(ad.Capabilities))
	add := func(state string, ids []string) error {
		for _, id := range ids {
			if prev, ok := seen[id]; ok {
				return fmt.Errorf("contract: served id %q is in both %q and %q (R4(i))", id, prev, state)
			}
			seen[id] = state
		}
		return nil
	}
	if err := add("capabilities", s.Capabilities); err != nil {
		return err
	}
	disabled := make([]string, 0, len(s.Disabled))
	for _, e := range s.Disabled {
		disabled = append(disabled, e.ID)
	}
	if err := add("disabled", disabled); err != nil {
		return err
	}
	unavailable := make([]string, 0, len(s.Unavailable))
	for _, e := range s.Unavailable {
		unavailable = append(unavailable, e.ID)
	}
	if err := add("unavailable", unavailable); err != nil {
		return err
	}
	want := make(map[string]bool, len(ad.Capabilities))
	for _, fc := range ad.Capabilities {
		want[fc.ID] = true
	}
	for id := range want {
		if _, ok := seen[id]; !ok {
			return fmt.Errorf("contract: served form omits %q, which the file form lists (R4(ii))", id)
		}
	}
	for id := range seen {
		if !want[id] {
			return fmt.Errorf("contract: served form lists %q, which the file form does not (R4(ii))", id)
		}
	}
	for _, e := range s.Disabled {
		if why := stateSourceProblem("disabled", e); why != "" {
			return fmt.Errorf("contract: served id %q is in the disabled state with %s (R4(i))", e.ID, why)
		}
	}
	for _, e := range s.Unavailable {
		if why := stateSourceProblem("unavailable", e); why != "" {
			return fmt.Errorf("contract: served id %q is in the unavailable state with %s (R4(i))", e.ID, why)
		}
	}
	return nil
}
