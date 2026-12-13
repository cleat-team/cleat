package main

// cleat#4877, child C1: the emitter, the registry and the mirrors' guards.
//
// Everything here is tier 1: no database, no environment, no skip.
//
// The two helpers that are TEST-ONLY live here rather than in wire_schema.go on
// purpose. scripts/check-test-only-code.sh runs staticcheck U1000 with
// -tests=false, so an unexported function in a main package with no production
// caller is reported; `jsonTypeOf` and `mirrorPairs` are used only by these
// tests and would otherwise need deadcode-baseline entries. jsonTypeOf is also
// deliberately a SECOND, independent derivation of the JSON type -- the
// emitter's mapping is pinned separately by TestTheEmitterMapsEveryArm's
// literals -- which is the differently-wrong reading the two-way table needs.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// mirrorPairs returns the (mirror, storage) type pairs registered by
// registerMirror, keyed by component name. Test-only: the production registry
// read is componentSchemas().
func mirrorPairs() map[string][2]reflect.Type {
	out := map[string][2]reflect.Type{}
	for name, entry := range componentRegistry {
		if entry.storage == nil {
			continue
		}
		out[name] = [2]reflect.Type{reflect.TypeOf(entry.value), entry.storage}
	}
	return out
}

// jsonTypeOf is the EFFECTIVE JSON type a declaration publishes, nullable form
// included: "string", "integer", "number", "boolean", "date-time", "base64",
// "object", "array", "any", with "|null" appended for a pointer, slice or map.
//
// Nullable form is load-bearing. Without it the tuple is blind to pointer-ness:
// StateVersion *int64 and int64 both read "integer", so a mirror that dropped
// the pointer would pass every guard while the emitter publishes
// {"type":"integer"} where the server can send null.
//
// It is DECLARATION-level and names no $ref: otherwise a nested-member row would
// compare {"type":["array","null"],"items":{"$ref":…}} against an inline "array"
// and red for the wrong reason.
func jsonTypeOf(t reflect.Type) string {
	if t == rawMessageType {
		return "any"
	}
	if t == timeType {
		return "date-time"
	}
	switch t.Kind() {
	case reflect.Pointer:
		return jsonTypeOf(t.Elem()) + "|null"
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 {
			return "base64|null"
		}
		return "array|null"
	case reflect.Array:
		return "array"
	case reflect.Map:
		return "object|null"
	case reflect.Struct:
		return "object"
	case reflect.Interface:
		return "any"
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.String:
		return "string"
	default:
		return "any"
	}
}

// fieldTuple is one field's comparable wire properties. It compares json name,
// effective JSON type, omitempty presence and ,string presence -- NOT
// reflect.Type equality, which false-positives on named strings
// (engine.EventType) and int/int64, and misses ,string, which changes the
// emitted JSON type.
type fieldTuple struct {
	jsonType  string
	omitempty bool
	stringOpt bool
}

// fieldTuples indexes a struct's wire fields by their JSON name.
//
// The name falls back to the GO FIELD NAME when the tag names nothing, exactly
// as the emitter does (encoding/json's rule). This is required, not a
// convenience: engine.GCResult is UNTAGGED, so child C3's untagged GCResultWire
// row would otherwise key every field under "" -- indistinguishable from each
// other, and tripping the vacuity guard.
func fieldTuples(t reflect.Type) map[string]fieldTuple {
	out := map[string]fieldTuple{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue // unexported: not on the wire
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if name == "" {
			name = f.Name
		}
		out[name] = fieldTuple{
			jsonType:  jsonTypeOf(f.Type),
			omitempty: hasTagOption(opts, "omitempty"),
			stringOpt: hasTagOption(opts, "string"),
		}
	}
	return out
}

// compareMirrorPair asserts one (mirror, storage) pair carries the same wire
// fields in both directions.
func compareMirrorPair(t *testing.T, name string, mirror, storage reflect.Type) {
	t.Helper()
	m := fieldTuples(mirror)
	s := fieldTuples(storage)
	if len(m) == 0 || len(s) == 0 {
		t.Fatalf("%s: vacuous row -- %d mirror fields, %d storage fields", name, len(m), len(s))
	}

	mirrorOnly := make([]string, 0)
	for field := range m {
		if _, ok := s[field]; !ok {
			mirrorOnly = append(mirrorOnly, field)
		}
	}
	sort.Strings(mirrorOnly)
	for _, field := range mirrorOnly {
		t.Errorf("%s: the mirror carries %q, which %s does not -- the wire would publish a field the storage type does not have",
			name, field, storage)
	}

	storageOnly := make([]string, 0)
	for field := range s {
		if _, ok := m[field]; !ok {
			storageOnly = append(storageOnly, field)
		}
	}
	sort.Strings(storageOnly)
	for _, field := range storageOnly {
		t.Errorf("%s: %s carries %q and the mirror does not -- the wire shape is missing a field the storage type serialises",
			name, storage, field)
	}

	common := make([]string, 0, len(m))
	for field := range m {
		if _, ok := s[field]; ok {
			common = append(common, field)
		}
	}
	sort.Strings(common)
	for _, field := range common {
		if m[field] != s[field] {
			t.Errorf("%s: field %q differs between mirror and storage:\n  mirror:  %+v\n  storage: %+v",
				name, field, m[field], s[field])
		}
	}
}

// objectSchema builds an expected object schema literal.
func objectSchema(properties map[string]any, required ...string) map[string]any {
	out := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// componentResponseSchema digs an operation's documented 2XX JSON body schema
// out of its responses slot, failing rather than returning nil.
func componentResponseSchema(t *testing.T, op *apiOperation) map[string]any {
	t.Helper()
	slot, ok := op.responses["2XX"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no 2XX response slot", op.method, op.template)
	}
	content, ok := slot["content"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s 2XX response has no content", op.method, op.template)
	}
	media, ok := content["application/json"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s 2XX response has no application/json content", op.method, op.template)
	}
	schema, ok := media["schema"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s 2XX response has no schema", op.method, op.template)
	}
	return schema
}

// findStaticOp returns the inventory operation with this method and template.
func findStaticOp(t *testing.T, method, template string) *apiOperation {
	t.Helper()
	for _, op := range staticOps {
		if op.method == method && op.template == template {
			return op
		}
	}
	t.Fatalf("no static operation %s %s: the document no longer serves it", method, template)
	return nil
}

// ---------------------------------------------------------------------------
// 1. The emitter
// ---------------------------------------------------------------------------

// namedString is the named-scalar arm. engine.EventType is a real wire field
// (EventRecord.type), so an emitter that matched only the builtin string type
// would publish {} for it and nothing else would red.
type namedString string

// EmbeddedFixture exercises the anonymous-embed flattening arm.
type EmbeddedFixture struct {
	E int
}

// The three $ref composition fixtures. They are local (unregistered) structs
// whose FIELDS are registered mirrors.
type ptrMirrorFixture struct {
	W *WorkflowInstanceWire
}
type sliceMirrorFixture struct {
	Ws []WorkflowInstanceWire
}
type mapMirrorFixture struct {
	Ws map[string]WorkflowInstanceWire
}

// TestTheEmitterMapsEveryArm pins the emitter's mapping against WRITTEN-OUT
// literals, one arm at a time.
//
// The literals are the point: wire_schema_test.go's two-way table compares
// declaration-level JSON types, which is a different question from "what does
// the emitter actually publish". An emitter bug that changed the output without
// changing the declaration would pass that table and red here.
func TestTheEmitterMapsEveryArm(t *testing.T) {
	refInstance := map[string]any{"$ref": "#/components/schemas/WorkflowInstanceWire"}

	cases := []struct {
		name string
		typ  reflect.Type
		mode requiredness
		want map[string]any
	}{
		{
			name: "string",
			typ:  reflect.TypeOf(struct{ V string }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "string"}}, "V"),
		},
		{
			name: "named scalar maps through its underlying kind",
			typ:  reflect.TypeOf(struct{ V namedString }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "string"}}, "V"),
		},
		{
			name: "int",
			typ:  reflect.TypeOf(struct{ V int }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "integer"}}, "V"),
		},
		{
			name: "int64",
			typ:  reflect.TypeOf(struct{ V int64 }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "integer"}}, "V"),
		},
		{
			name: "float64",
			typ:  reflect.TypeOf(struct{ V float64 }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "number"}}, "V"),
		},
		{
			name: "bool",
			typ:  reflect.TypeOf(struct{ V bool }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "boolean"}}, "V"),
		},
		{
			name: "time.Time",
			typ:  reflect.TypeOf(struct{ V time.Time }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": "string", "format": "date-time"}}, "V"),
		},
		{
			name: "*time.Time is nullable date-time",
			typ:  reflect.TypeOf(struct{ V *time.Time }{}),
			want: objectSchema(map[string]any{"V": map[string]any{"type": []any{"string", "null"}, "format": "date-time"}}, "V"),
		},
		{
			name: "json.RawMessage is unconstrained, before the slice arm",
			typ:  reflect.TypeOf(struct{ V json.RawMessage }{}),
			want: objectSchema(map[string]any{"V": map[string]any{}}, "V"),
		},
		{
			name: "any",
			typ:  reflect.TypeOf(struct{ V any }{}),
			want: objectSchema(map[string]any{"V": map[string]any{}}, "V"),
		},
		{
			name: "error",
			typ:  reflect.TypeOf(struct{ V error }{}),
			want: objectSchema(map[string]any{"V": map[string]any{}}, "V"),
		},
		{
			name: "[]byte is nullable base64",
			typ:  reflect.TypeOf(struct{ V []byte }{}),
			want: objectSchema(map[string]any{"V": map[string]any{
				"type": []any{"string", "null"}, "contentEncoding": "base64",
			}}, "V"),
		},
		{
			name: "slice is nullable",
			typ:  reflect.TypeOf(struct{ V []int }{}),
			want: objectSchema(map[string]any{"V": map[string]any{
				"type": []any{"array", "null"}, "items": map[string]any{"type": "integer"},
			}}, "V"),
		},
		{
			name: "fixed array is NOT nullable",
			typ:  reflect.TypeOf(struct{ V [3]int }{}),
			want: objectSchema(map[string]any{"V": map[string]any{
				"type": "array", "items": map[string]any{"type": "integer"},
			}}, "V"),
		},
		{
			name: "map is nullable object",
			typ:  reflect.TypeOf(struct{ V map[string]string }{}),
			want: objectSchema(map[string]any{"V": map[string]any{
				"type": []any{"object", "null"}, "additionalProperties": map[string]any{"type": "string"},
			}}, "V"),
		},
		{
			name: "nested struct recurses",
			typ:  reflect.TypeOf(struct{ V struct{ N int } }{}),
			want: objectSchema(map[string]any{"V": objectSchema(map[string]any{"N": map[string]any{"type": "integer"}}, "N")}, "V"),
		},
		{
			name: "unexported field is skipped",
			typ:  reflect.TypeOf(struct{ v int }{}),
			want: objectSchema(map[string]any{}),
		},
		{
			name: "anonymous embedded struct is flattened",
			typ:  reflect.TypeOf(struct{ EmbeddedFixture }{}),
			want: objectSchema(map[string]any{"E": map[string]any{"type": "integer"}}, "E"),
		},
		{
			name: "json:\"-\" is skipped",
			typ: reflect.TypeOf(struct {
				V int `json:"-"`
			}{}),
			want: objectSchema(map[string]any{}),
		},
		{
			name: "non-contract is marked on the property only",
			typ: reflect.TypeOf(struct {
				V int `json:"v" cleat:"non-contract"`
			}{}),
			want: objectSchema(map[string]any{"v": map[string]any{
				"type": "integer", "x-cleat-non-contract": true,
			}}, "v"),
		},
		{
			name: "omitempty string is not required",
			typ: reflect.TypeOf(struct {
				V string `json:"v,omitempty"`
			}{}),
			want: objectSchema(map[string]any{"v": map[string]any{"type": "string"}}),
		},
		{
			name: "omitempty STRUCT is still required (encoding/json never omits a struct)",
			typ: reflect.TypeOf(struct {
				V time.Time `json:"v,omitempty"`
			}{}),
			want: objectSchema(map[string]any{"v": map[string]any{"type": "string", "format": "date-time"}}, "v"),
		},
		{
			name: "omitempty MAP is not required (struct must not be widened to composite)",
			typ: reflect.TypeOf(struct {
				V map[string]string `json:"v,omitempty"`
			}{}),
			want: objectSchema(map[string]any{"v": map[string]any{
				"type": []any{"object", "null"}, "additionalProperties": map[string]any{"type": "string"},
			}}),
		},
		{
			name: "rule (b): cleat:required decides, not omitempty",
			typ: reflect.TypeOf(struct {
				V int `json:"v" cleat:"required"`
			}{}),
			mode: requiredDeclared,
			want: objectSchema(map[string]any{"v": map[string]any{"type": "integer"}}, "v"),
		},
		{
			name: "rule (b): a field with no cleat tag is not required despite no omitempty",
			typ: reflect.TypeOf(struct {
				A int `json:"a"`
				B int `json:"b" cleat:"required"`
			}{}),
			mode: requiredDeclared,
			want: objectSchema(map[string]any{
				"a": map[string]any{"type": "integer"},
				"b": map[string]any{"type": "integer"},
			}, "b"),
		},
		{
			name: "pointer to a registered mirror is a nullable $ref (anyOf, not a sibling)",
			typ:  reflect.TypeOf(ptrMirrorFixture{}),
			want: objectSchema(map[string]any{"W": map[string]any{
				"anyOf": []any{refInstance, map[string]any{"type": "null"}},
			}}, "W"),
		},
		{
			name: "slice of registered mirrors makes the ARRAY nullable",
			typ:  reflect.TypeOf(sliceMirrorFixture{}),
			want: objectSchema(map[string]any{"Ws": map[string]any{
				"type": []any{"array", "null"}, "items": refInstance,
			}}, "Ws"),
		},
		{
			name: "map of registered mirrors: nullability on the object, NOT the value",
			typ:  reflect.TypeOf(mapMirrorFixture{}),
			want: objectSchema(map[string]any{"Ws": map[string]any{
				"type": []any{"object", "null"}, "additionalProperties": refInstance,
			}}, "Ws"),
		},
	}

	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			got := schemaForMode(c.typ, c.mode)
			if !reflect.DeepEqual(got, c.want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(c.want, "", "  ")
				t.Fatalf("schema mismatch\n--- got ---\n%s\n--- want ---\n%s", gotJSON, wantJSON)
			}

			// Determinism: the required list is sorted and no map iteration
			// reaches an ordered position, so two emissions are byte-equal.
			first, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			second, err := json.Marshal(schemaForMode(c.typ, c.mode))
			if err != nil {
				t.Fatalf("marshal (second run): %v", err)
			}
			if string(first) != string(second) {
				t.Errorf("two emissions of the same type differ:\n%s\n%s", first, second)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 2. Two-way json-tag comparison
// ---------------------------------------------------------------------------

// untaggedStorage/untaggedMirror stand in for engine.GCResult and child C3's
// GCResultWire, which are UNTAGGED: their wire keys are the Go field names.
//
// The fallback is exercised here because this child's own two mirrors are fully
// tagged, so without this pair the code path C3 depends on would be untested in
// the very test that must support C3's row.
type untaggedStorage struct {
	VersionsRemoved int
	VersionsSkipped int
	Errors          int
}

type untaggedMirror struct {
	VersionsRemoved int
	VersionsSkipped int
	Errors          int
}

// TestTheMirrorMatchesItsStorageType is the two-way tag comparison: one row per
// REGISTERED mirror. The registry supplies the rows, so the surface children add
// rows by registering, not by editing this file.
//
// Both directions matter: a field added to the storage struct reds naming it (the
// wire is missing a field the server serialises), and a field on the mirror the
// wire does not carry reds too (the document would publish a field that never
// appears).
func TestTheMirrorMatchesItsStorageType(t *testing.T) {
	pairs := mirrorPairs()
	if len(pairs) == 0 {
		t.Fatal("no registered mirror pairs: the table would check nothing")
	}
	names := make([]string, 0, len(pairs))
	for name := range pairs {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		pair := pairs[name]
		compareMirrorPair(t, name, pair[0], pair[1])
	}

	// The untagged-fields row, stated as its own assertion so a regression in
	// the name fallback reds by name rather than as an opaque mismatch. Read
	// literally (tag empty -> json name "") every field would key under "" and
	// the three fields would be indistinguishable.
	storageFields := fieldTuples(reflect.TypeOf(untaggedStorage{}))
	got, present := storageFields["VersionsRemoved"]
	if !present {
		t.Fatalf("an untagged field did not fall back to its Go field name; keys are %v", sortedFieldTupleKeys(storageFields))
	}
	if got.jsonType != "integer" {
		t.Errorf("untagged VersionsRemoved has json type %q, want integer", got.jsonType)
	}
	if _, present := storageFields[""]; present {
		t.Error("an untagged field keyed the empty string; the Go field name fallback is not applied")
	}
	compareMirrorPair(t, "local untagged pair (the engine.GCResult shape)",
		reflect.TypeOf(untaggedMirror{}), reflect.TypeOf(untaggedStorage{}))
}

func sortedFieldTupleKeys(m map[string]fieldTuple) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// 3. Non-contract marking
// ---------------------------------------------------------------------------

// TestTheNonContractFieldsAreExactlyTheStorageOnes pins the nine marked
// properties. Criterion (beside the structs): a field that exists because of how
// the engine stores or leases a row, not because a client contracts on it.
//
// It is a SET equality rather than a subset check, so an extra marking is a
// failure too: marking a contract field would tell a client not to rely on
// something it may rely on.
func TestTheNonContractFieldsAreExactlyTheStorageOnes(t *testing.T) {
	want := map[string][]string{
		"WorkflowInstanceWire": {
			"assigned_to", "completed_by", "generation", "next_wake_at",
			"pending_terminal_status", "reclaim_count",
		},
		"EventRecordWire": {
			"created_at", "in_defer_phase", "in_defer_segment",
		},
	}

	for component, expected := range want {
		properties := componentSchema(component)["properties"].(map[string]any)
		marked := make([]string, 0)
		for name, raw := range properties {
			if prop, ok := raw.(map[string]any); ok && prop["x-cleat-non-contract"] == true {
				marked = append(marked, name)
			}
		}
		sort.Strings(marked)
		sort.Strings(expected)
		if !reflect.DeepEqual(marked, expected) {
			t.Errorf("%s marks %v non-contract, want %v", component, marked, expected)
		}
	}

	// Negative control: the two cases this child DECIDED stay contract. A
	// marking added to either would otherwise be caught only by the set
	// equality above, whose message would not say why the field is contract.
	for _, c := range []struct{ component, property string }{
		{"WorkflowInstanceWire", "trace_id"},
		{"WorkflowInstanceWire", "min_version"},
		{"WorkflowInstanceWire", "tenant_id"},
		{"EventRecordWire", "timestamp_ms"},
	} {
		props := componentSchema(c.component)["properties"].(map[string]any)
		prop, ok := props[c.property].(map[string]any)
		if !ok {
			t.Fatalf("%s has no property %q", c.component, c.property)
		}
		if prop["x-cleat-non-contract"] == true {
			t.Errorf("%s.%s is marked non-contract; it is client-meaningful and stays contract",
				c.component, c.property)
		}
	}
}

// ---------------------------------------------------------------------------
// 4. Required lists
// ---------------------------------------------------------------------------

// TestTheRequiredListsAreTheWrittenOutOnes asserts both rule-(a) required lists
// against literals rather than deriving them from the emitter -- a derivation
// would move with the code it checks.
func TestTheRequiredListsAreTheWrittenOutOnes(t *testing.T) {
	want := map[string][]string{
		// 12 fields with no omitempty, plus created_at by the struct rule.
		// NOT completed_at/started_at (pointers, omitted) and NOT state (map).
		"WorkflowInstanceWire": {
			"assigned_to", "cancellation_requested", "created_at", "def_name", "def_version",
			"generation", "id", "input", "min_version", "next_wake_at", "priority",
			"reclaim_count", "status",
		},
		// step/type/timestamp_ms have no omitempty; created_at is a struct.
		"EventRecordWire": {"created_at", "step", "timestamp_ms", "type"},
	}

	for component, expected := range want {
		schema := componentSchema(component)
		got, _ := schema["required"].([]string)
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s requires %v, want %v", component, got, expected)
		}
	}

	// The struct-vs-composite boundary, asserted directly: state is a map with
	// omitempty, so it is NOT required. If "struct" were widened to "composite",
	// this is the field that would move.
	required := componentSchema("WorkflowInstanceWire")["required"].([]string)
	for _, name := range required {
		if name == "state" {
			t.Error("state is required, but encoding/json omits an empty map -- struct must not be widened to composite")
		}
	}
}

// ---------------------------------------------------------------------------
// 5. Registry -> document reachability
// ---------------------------------------------------------------------------

// TestEveryRegisteredComponentReachesTheDocument is the "wired to nothing" guard:
// a registered component that never lands in components.schemas is a mechanism
// with no reader.
func TestEveryRegisteredComponentReachesTheDocument(t *testing.T) {
	names := sortedComponentNames()
	if len(names) == 0 {
		t.Fatal("the component registry is empty, so this guard checked nothing")
	}

	doc := buildOpenAPIDocument(nil)
	schemas, ok := doc["components"].(map[string]any)["schemas"].(map[string]any)
	if !ok {
		t.Fatalf("the document has no components.schemas")
	}

	for _, name := range names {
		if _, present := schemas[name]; !present {
			t.Errorf("component %q is registered but absent from components.schemas -- it is wired to nothing", name)
		}
		if name == "Error" {
			t.Errorf("a component is registered under %q, which is the shared error schema's key", name)
		}
		if strings.HasSuffix(name, ".result") {
			t.Errorf("component %q uses the result-schema namespace, which a tenant's workflow names can collide with", name)
		}
	}

	// And with a tenant's definitions, a result schema and the components live
	// in the same namespace without either disappearing.
	withDefs := document(t, []engine.WorkflowDef{
		typedDef("fixture", 1, map[string]engine.EntryPointSchema{
			"run": {Params: json.RawMessage(amountParamSchema), Result: json.RawMessage(amountResultSchema)},
		}),
	})
	defSchemas := withDefs["components"].(map[string]any)["schemas"].(map[string]any)
	if _, ok := defSchemas["fixture.run.result"]; !ok {
		t.Error("the tenant's result schema is missing from the merged components")
	}
	for _, name := range names {
		if _, ok := defSchemas[name]; !ok {
			t.Errorf("component %q disappeared once a result schema was merged in", name)
		}
	}
}

// ---------------------------------------------------------------------------
// 6. op.responses: copy out, never mutate the slot
// ---------------------------------------------------------------------------

// TestTheResponseSlotIsCopiedNotMutated covers the shared-state hazard: the
// responses slot is package-level and buildOpenAPIDocument runs once per request
// with no lock, so a renderer that wrote the shared "default" into the slot
// would make two concurrent GET /api/openapi.json requests a concurrent map
// write.
func TestTheResponseSlotIsCopiedNotMutated(t *testing.T) {
	// The nil-slot half runs against a SYNTHETIC operation, not a real one: after
	// child C3 every static operation carries a slot, so naming one would make
	// this test fatal on the first run. The subject is "a nil slot is not written
	// through and emits the placeholder", which a synthetic op states directly.
	nilSlot := &apiOperation{method: http.MethodGet, template: "/synthetic", auth: authPublic}
	if nilSlot.responses != nil {
		t.Fatalf("the synthetic operation carries a slot; this test would measure nothing")
	}

	filled := findStaticOp(t, http.MethodGet, "/api/workflows")
	if filled.responses == nil {
		t.Fatal("the /api/workflows slot is empty; this child's slot work is missing")
	}

	beforeFilledKeys := sortedMapKeys(filled.responses)
	beforeCursor := filled.responses["2XX"]

	doc := buildOpenAPIDocument(nil)

	// A nil slot is byte-identical to the pre-child output: the written-out
	// literal, not a snapshot taken through the same code path.
	wantNil := map[string]any{
		"2XX":     map[string]any{"description": "The operation succeeded."},
		"default": map[string]any{"$ref": "#/components/responses/Error"},
	}
	gotNil, ok := operationObject(nilSlot, "synthetic")["responses"].(map[string]any)
	if !ok {
		t.Fatalf("the synthetic operation's rendered responses are not an object")
	}
	if !reflect.DeepEqual(gotNil, wantNil) {
		t.Errorf("a nil slot's served responses are %v, want the placeholder literal %v", gotNil, wantNil)
	}
	if nilSlot.responses != nil {
		t.Error("the document build wrote the shared default into a nil slot")
	}

	// A filled slot keeps its own 2XX and gains the shared default.
	gotFilled, ok := dig(t, doc, "paths", "/api/workflows", "get", "responses").(map[string]any)
	if !ok {
		t.Fatalf("the /api/workflows responses are not an object")
	}
	if _, ok := gotFilled["2XX"]; !ok {
		t.Error("the filled slot lost its 2XX entry")
	}
	if gotFilled["default"] == nil {
		t.Error("the filled slot lost the shared default response")
	}

	// The package-level slots are untouched by the document build.
	if after := sortedMapKeys(filled.responses); !reflect.DeepEqual(after, beforeFilledKeys) {
		t.Errorf("the /api/workflows slot's keys changed during a document build: %v -> %v", beforeFilledKeys, after)
	}
	if !reflect.DeepEqual(filled.responses["2XX"], beforeCursor) {
		t.Error("the document build replaced the slot's 2XX entry")
	}
}

func sortedMapKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// 7. The response headers the handlers actually set
// ---------------------------------------------------------------------------

// TestTheDocumentedHeadersAreTheServedOnes drives the real handlers through the
// real router and compares each slot's documented X-* headers with the ones the
// response carries, in both directions.
//
// The 2XX assertion comes BEFORE the header comparison, deliberately: a 404
// carries no X-Total-Count, so a slot whose fixture was wrong would otherwise
// red as "the handler stopped setting the header" -- a wrong-reason red.
//
// The predicate is scoped to the 2XX response. X-Request-Id and Retry-After are
// set on 5xx bodies only (store_errors.go) and are documented by nobody today:
// the shared Error response carries no headers key. That remainder is recorded
// in the PR body, not claimed as covered.
func TestTheDocumentedHeadersAreTheServedOnes(t *testing.T) {
	run := &engine.WorkflowInstance{ID: "run-1", DefName: "demo", DefVersion: 1, Status: "ready"}

	slots := []struct {
		method, template, url string
	}{
		{http.MethodGet, "/api/workflows", "/api/workflows?order_by=created_at&direction=asc&limit=1"},
		{http.MethodGet, "/api/workflows/{id}/terminal", "/api/workflows/run-1/terminal"},
		{http.MethodGet, "/api/workflows/{id}/history", "/api/workflows/run-1/history"},
		{http.MethodGet, "/api/dead-letters", "/api/dead-letters"},
		{http.MethodGet, "/api/instances/{id}", "/api/instances/run-1"},
		{http.MethodGet, "/api/instances/{id}/state", "/api/instances/run-1/state"},
		{http.MethodGet, "/api/instances/{id}/events", "/api/instances/run-1/events"},
	}

	for _, slot := range slots {
		slot := slot
		t.Run(slot.method+" "+slot.template, func(t *testing.T) {
			ms := &mockStore{}
			ms.listWorkflowsFn = func(_ context.Context, _ engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
				return []engine.WorkflowInstance{*run}, nil
			}
			ms.getTerminalRunFn = func(_ context.Context, _ string) (*engine.WorkflowInstance, error) {
				return run, nil
			}
			ms.getWorkflowByIDFn = func(_ context.Context, _ string) (*engine.WorkflowInstance, error) {
				return run, nil
			}
			api := newTestAPIServer(ms)
			mux := http.NewServeMux()
			registerRoutes(mux, api)

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(slot.method, slot.url, nil))
			if rec.Code < 200 || rec.Code >= 300 {
				t.Fatalf("%s answered %d, not 2XX, so this probe measured nothing about headers: %s",
					slot.url, rec.Code, rec.Body.String())
			}

			op := findStaticOp(t, slot.method, slot.template)
			slotResponse, ok := op.responses["2XX"].(map[string]any)
			if !ok {
				t.Fatalf("%s %s has no 2XX slot", slot.method, slot.template)
			}
			documented := map[string]bool{}
			if headers, ok := slotResponse["headers"].(map[string]any); ok {
				for name := range headers {
					documented[name] = true
				}
			}

			served := map[string]bool{}
			for name := range rec.Header() {
				if strings.HasPrefix(name, "X-") {
					served[name] = true
				}
			}

			for name := range documented {
				if !served[name] {
					t.Errorf("the document promises header %q on %s, but the handler did not set it", name, slot.url)
				}
			}
			for name := range served {
				if !documented[name] {
					t.Errorf("the handler sets header %q on %s, but the document does not describe it", name, slot.url)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 8. StatusReplyWire's exact shape
// ---------------------------------------------------------------------------

// TestStatusReplyWireIsExactlyAStatus pins the shared reply against a written-out
// literal, so a COMPONENT-side rename reds. A handler-side rename is the surface
// children's probe; see the component's own comment.
func TestStatusReplyWireIsExactlyAStatus(t *testing.T) {
	want := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"status": map[string]any{"type": "string"},
		},
		"required": []string{"status"},
	}
	got := componentSchema("StatusReplyWire")
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("StatusReplyWire is not the plain {status} reply\n--- got ---\n%s\n--- want ---\n%s", gotJSON, wantJSON)
	}
}

// ---------------------------------------------------------------------------
// 9. The wrong-mode guard
// ---------------------------------------------------------------------------

type badReply struct {
	Status string `json:"status" cleat:"required"`
}

// TestARequiredTagUnderRuleAPanics exercises the wrong-mode guard WITHOUT
// touching the registry.
//
// Nothing is registered here on purpose: the guard fires at EMISSION time, so a
// registered bad entry would stay in the init-populated registry after this test
// recovered and panic every later document build in the same test binary. The
// registry is left exactly as init() built it.
//
// The panic TEXT is asserted, not merely that something panicked: the panic
// could otherwise be a nil dereference, and the mutation that deletes the guard
// would still read as a pass.
func TestARequiredTagUnderRuleAPanics(t *testing.T) {
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("emitting a field with cleat:\"required\" under rule (a) did not panic; " +
					"the wrong-registrar mistake would publish a schema whose requiredness nobody declared")
			}
			msg := fmt.Sprint(r)
			for _, want := range []string{"Status", "cleat:\"required\"", "registerRequest"} {
				if !strings.Contains(msg, want) {
					t.Errorf("the panic message does not mention %q, so it does not tell the reader how to fix it: %s",
						want, msg)
				}
			}
		}()
		_ = schemaFor(reflect.TypeOf(badReply{}))
	}()

	// The same type under rule (b) emits requiredness from the tag alone.
	got := schemaForMode(reflect.TypeOf(badReply{}), requiredDeclared)
	required, _ := got["required"].([]string)
	if !reflect.DeepEqual(required, []string{"status"}) {
		t.Errorf("rule (b) emitted required %v, want [\"status\"]", required)
	}
}

// ---------------------------------------------------------------------------
// 10. The document-level note
// ---------------------------------------------------------------------------

// TestTheDocumentSaysWhatTheNonContractMarkingMeans is the named red for the
// x-cleat-non-contract-note deliverable, which would otherwise be wired to
// nothing: a reader who finds x-cleat-non-contract on a property needs the
// document to say what it means.
func TestTheDocumentSaysWhatTheNonContractMarkingMeans(t *testing.T) {
	doc := buildOpenAPIDocument(nil)
	note, _ := doc["x-cleat-non-contract-note"].(string)
	if note == "" {
		t.Fatal("the document carries no x-cleat-non-contract-note")
	}
	for _, want := range []string{"x-cleat-non-contract", "cleat#4935"} {
		if !strings.Contains(note, want) {
			t.Errorf("the non-contract note does not mention %q: %s", want, note)
		}
	}
}
