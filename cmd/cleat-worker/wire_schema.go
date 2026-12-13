// The reflect -> JSON-Schema emitter and the component registry (cleat#4877,
// child C1).
//
// # Why this exists
//
// The HTTP API answers several operations with a Go struct serialised whole
// (engine.WorkflowInstance, engine.EventRecord), and /api/openapi.json
// documented none of them: every operation carried the same "2XX succeeded"
// placeholder. A generated client could not type a single response.
//
// # Why the mirror structs are HAND-WRITTEN rather than the storage types
//
// A component schema emitted straight from engine.WorkflowInstance would publish
// the storage row's shape, fields included, and would change every time the
// engine added a column -- including columns that exist only because of how the
// engine leases or stores a row (assigned_to, generation, next_wake_at,
// reclaim_count, ...). The wire shape is a CONTRACT, so it is declared here as
// its own struct and compared against the storage type by a test
// (wire_schema_test.go): a field added to one side without the other fails.
//
// The x-cleat-non-contract marker on individual properties records the interim
// position: those fields are in the storage row and reach the wire today, but no
// client contracts on them and cleat#4935 will replace this mirror with declared
// wire types. The criterion for the marking is beside the structs in
// wire_types.go.
//
// # Type mapping
//
// The mapping mirrors internal/jsonschema (the package that types entry-point
// parameters), because that package is this repo's statement of what
// encoding/json actually does, and the response document must not disagree with
// the request document about the same Go type.
//
//   - pointer, slice and map -> {"type":[T,"null"], ...}. encoding/json resets
//     all three to nil on a JSON null without error, so a schema that described
//     only the pointee/element would reject a value the server can send. This is
//     internal/jsonschema's nullable(), and it is applied to SLICES and MAPS as
//     well as pointers -- WorkflowInstance.State (map[string]string,omitempty)
//     emits {"type":["object","null"],"additionalProperties":{"type":"string"}}.
//   - a FIXED ARRAY ([N]T) is deliberately NOT nullable-wrapped: Go arrays are
//     value types with no nil state, and encoding/json's null handling for one
//     is a documented no-op. Folding [N]T into the slice arm would publish
//     ["array","null"] for a type that can never be null. No wire field is an
//     array today; the arm is stated so "matching internal/jsonschema" cannot
//     silently mean "minus the arms nobody hit yet".
//   - []byte -> {"type":["string","null"],"contentEncoding":"base64"}: the
//     encoding/json base64 arm, reached INSIDE the slice arm so it is nullable
//     like any other slice.
//   - time.Time -> {"type":"string","format":"date-time"} (it marshals via its
//     own MarshalJSON, not as the struct literal reflect sees).
//   - json.RawMessage -> {} (an arbitrary, already-valid JSON value; no
//     narrower shape is honest). It is matched by PACKAGE AND NAME before the
//     slice arm, because its underlying kind is []byte.
//   - any and error -> {} (no shape at all).
//   - bool -> boolean; integer kinds -> integer; float kinds -> number;
//     string kinds -> string. A NAMED scalar type (engine.EventType, type
//     EventType string) maps through its underlying kind, so it emits "string"
//     -- a type census alone would not tell you that a wire field is one.
//   - struct -> object + properties, recursively.
//   - a field with no json name emits its GO FIELD NAME (encoding/json's own
//     rule). engine.GCResult is untagged, so this is not hypothetical: child
//     C3's GCResultWire publishes VersionsRemoved/VersionsSkipped/Errors.
//   - an anonymous embedded STRUCT with no explicit JSON name is FLATTENED into
//     the parent's properties, as encoding/json promotes its fields; a
//     non-struct anonymous embed is keyed by its own type name.
//   - an UNEXPORTED field is skipped (encoding/json never reads one).
//   - json:"-" is skipped.
//
// Recorded limitation: json:",string" is not modelled (internal/jsonschema does
// not model it either, and no wire field uses it today). The two-way comparison
// in wire_schema_test.go compares ,string presence separately, so adding one
// later reds that row rather than silently publishing "integer" for a quoted
// integer.
//
// # The two requiredness rules
//
// They differ, and one function cannot apply both.
//
// Rule (a) -- RESPONSE mirrors. A field is required iff its json tag carries no
// omitempty OR its Go kind is struct. The struct clause is not decoration:
// encoding/json's isEmptyValue returns false for a struct unconditionally, so
// omitempty never omits a time.Time -- created_at is required on both mirrors
// despite omitempty. A POINTER (completed_at, started_at, *time.Time) IS
// omitted and follows the plain rule. map and slice are NOT struct kinds --
// isEmptyValue returns Len()==0 for them -- so state map[string]string,omitempty
// is NOT required. "struct" must not be widened to "composite".
//
// Rule (b) -- REQUEST mirrors. A field is required iff it carries
// cleat:"required", and NEVER derived from omitempty. omitempty describes Go
// marshalling, not endpoint validation: the signal request's payload tag carries
// no omitempty and the handler enforces only signal_name, so applying rule (a)
// to a request re-derives a required field the endpoint does not require.
//
// The mode is recorded in the REGISTRY ENTRY at registration and travels through
// the emission path, because one function cannot apply both rules and an
// implicit discriminator ("has cleat:\"required\" => request") fails on a request
// with no required field.
//
// A struct emitted under rule (a) whose fields carry cleat:"required" is the
// wrong-registrar mistake, and it PANICS at emission time: rule (a) would
// silently ignore the tags and publish a plausible schema whose requiredness is
// not what the author declared. The guard lives in schemaForMode rather than the
// registrar so it also catches the tag one nesting level down, and so it is
// testable without poisoning the global registry (a registration-time panic
// fires inside init(), before any test can recover).
//
// # $ref
//
// A FIELD whose Go type is a registered component emits
// {"$ref":"#/components/schemas/<name>"} instead of re-inlining the nested
// struct. This is field-level only, never top-level -- a component's own schema
// must inline its struct, or it would $ref itself.
//
// The composition with the nullable wrapping has three real shapes, and there is
// no special rule for any of them beyond making the element schema the $ref:
//
//   - pointer to a component -> nullableRef(name):
//     {"anyOf":[{"$ref":...},{"type":"null"}]}. The only shape where the $ref
//     itself needs the nullable wrapper.
//   - slice of components -> {"type":["array","null"],"items":{$ref:...}}. The
//     ARRAY is what encoding/json resets to nil, so the nullability belongs to
//     the container.
//   - map of components -> {"type":["object","null"],"additionalProperties":
//     {$ref:...}}. The VALUE position is not nullable: encoding/json ERRORS on a
//     JSON null map value decoding into a struct, so a nullable value position
//     would claim a shape the type cannot take.
//
// anyOf, not a $ref sibling beside a type: OpenAPI tooling ignores $ref
// siblings (forbidden in 3.0), and scripts/run-openapi-client-check.sh generates
// with openapi-typescript, so a silently ignored sibling would publish a
// non-nullable reference.
//
// The type -> name index is built from the registry's names in SORTED order, so
// two components sharing one Go type are a deterministic, named panic rather
// than a name that varies with map iteration (and therefore between builds).
// Components are registered by VALUE: registering a pointer would put a pointer
// in the registry, and the pointer arm would emit a nullable $ref back to the
// component itself.
//
// # Determinism
//
// No map iteration reaches an ordered position: the required list is sorted, and
// component names are sorted before emission (encoding/json sorts map keys
// regardless, but the sort makes the slice order explicit rather than incidental).
package main

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"
)

// requiredness is the rule a component's fields are emitted under; see the two
// rules in this file's doc comment.
type requiredness int

const (
	// requiredFromTag is rule (a): no omitempty, or a struct kind. Response
	// mirrors and extracted handler types.
	requiredFromTag requiredness = iota
	// requiredDeclared is rule (b): cleat:"required" only. Request mirrors.
	requiredDeclared
)

// registryEntry is one registered component.
//
// storage is non-nil only for registerMirror, and is read by the two-way tag
// comparison (wire_schema_test.go). mode is the requiredness rule the component
// is emitted under; it is a property of the ENTRY, which is why the emission
// path is keyed by name rather than by value.
type registryEntry struct {
	value   any
	storage reflect.Type
	mode    requiredness
}

// componentRegistry is the one registry. Written by the registrars in init()
// and ranged by componentSchemas() in production.
var componentRegistry = map[string]registryEntry{}

var (
	timeType       = reflect.TypeOf(time.Time{})
	rawMessageType = reflect.TypeOf(json.RawMessage(nil))
)

// registerComponent registers a response-shaped component (rule (a)) with no
// two-way comparison row. For extracted handler types and hand-declared replies.
func registerComponent(name string, v any) {
	registerEntry(name, v, nil, requiredFromTag)
}

// registerRequest registers a request mirror (rule (b)).
//
// A request mirror is NEVER registered with registerMirror. One entry carries
// one mode, and registerMirror fixes rule (a): a request registered through it
// would either emit requiredness from omitempty -- the exact wrong-requiredness
// failure the two-rule design exists to prevent -- or, if it carried
// cleat:"required" tags, trip the wrong-mode guard on the first document build.
// A request-side two-way row is also out of reach on its own terms: a request
// mirror BECOMES the type the handler decodes into, so there is no distinct
// named storage type for a row to compare against.
func registerRequest(name string, v any) {
	registerEntry(name, v, nil, requiredDeclared)
}

// registerMirror registers a response mirror over a DISTINCT named storage type
// (rule (a)) and records the pair for the two-way tag comparison. The two core
// mirrors here are over engine.WorkflowInstance and engine.EventRecord; the
// surface children register their engine mirrors the same way.
func registerMirror(name string, mirror, storage any) {
	if storage == nil {
		panic("openapi: registerMirror(" + name + ") needs a storage value")
	}
	st := reflect.TypeOf(storage)
	if st.Kind() == reflect.Pointer {
		st = st.Elem()
	}
	registerEntry(name, mirror, st, requiredFromTag)
}

// registerEntry is the one write to componentRegistry. It panics on a duplicate
// name (at init, so any document test catches it), on a nil value, and on a
// pointer value.
func registerEntry(name string, v any, storage reflect.Type, mode requiredness) {
	if name == "" {
		panic("openapi: a component must have a name")
	}
	if v == nil {
		panic("openapi: component " + name + " has no value")
	}
	if reflect.TypeOf(v).Kind() == reflect.Pointer {
		panic("openapi: component " + name + " is registered by pointer; register a value, " +
			"or its own schema emits a $ref to itself")
	}
	if _, dup := componentRegistry[name]; dup {
		panic("openapi: component " + name + " is registered twice")
	}
	componentRegistry[name] = registryEntry{value: v, storage: storage, mode: mode}
}

// sortedComponentNames returns every registered name in sorted order.
func sortedComponentNames() []string {
	names := make([]string, 0, len(componentRegistry))
	for name := range componentRegistry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// componentSchemas assembles every registered component's schema.
//
// Called at DOCUMENT-BUILD time, never from init() and never from a
// package-level var. Two reasons: init() order is file-lexical and
// openapi_components.go sorts before the wire_*.go files, so an init() here
// would snapshot an empty registry; and whether a field is a $ref or inline
// depends on which types are registered, so a schema computed at registration
// time would let registration order decide the shape.
func componentSchemas() map[string]any {
	names := sortedComponentNames()
	out := make(map[string]any, len(names))
	for _, name := range names {
		out[name] = componentSchema(name)
	}
	return out
}

// componentSchema emits one registered component.
//
// The production emission path: componentSchemas calls this per entry, and it
// dispatches on the ENTRY's recorded mode, so rule (a) and rule (b) components
// share one registry and one document pass. It is keyed by NAME, not by value,
// because the mode is a property of the registry entry and a value-parameter
// form cannot see it; a value-typed lookup through a second reflect.Type index
// would also break the moment two components share a type.
func componentSchema(name string) map[string]any {
	entry, ok := componentRegistry[name]
	if !ok {
		panic("openapi: no component named " + name)
	}
	if entry.mode == requiredDeclared {
		return schemaForMode(reflect.TypeOf(entry.value), requiredDeclared)
	}
	return schemaFor(reflect.TypeOf(entry.value))
}

// schemaFor emits t under rule (a). Its production caller is exactly
// componentSchema's rule-(a) branch, reached through schemaForMode.
func schemaFor(t reflect.Type) map[string]any {
	return schemaForMode(t, requiredFromTag)
}

// schemaForMode is the recursive emitter and the owner of the wrong-mode guard.
func schemaForMode(t reflect.Type, mode requiredness) map[string]any {
	return schemaForType(t, mode, componentTypeNames(), map[reflect.Type]bool{})
}

// componentTypeNames maps each registered component's Go type to its name, for
// the field-level $ref arm.
//
// Built from SORTED names so a type registered under two names panics naming
// both, deterministically, rather than the $ref target depending on Go's map
// iteration order (which TestTheDocumentIsDeterministic cannot see: it compares
// builds inside one process against one registry).
func componentTypeNames() map[reflect.Type]string {
	names := sortedComponentNames()
	out := make(map[reflect.Type]string, len(names))
	for _, name := range names {
		t := reflect.TypeOf(componentRegistry[name].value)
		if prev, dup := out[t]; dup {
			panic("openapi: components " + prev + " and " + name + " share the Go type " + t.String() +
				", so a $ref cannot say which one it means")
		}
		out[t] = name
	}
	return out
}

// schemaForType is the recursive emitter. visiting breaks recursion on a
// self-referential unregistered struct; registered types are already broken by
// the $ref arm.
func schemaForType(t reflect.Type, mode requiredness, names map[reflect.Type]string, visiting map[reflect.Type]bool) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == rawMessageType {
		// Before the slice arm: its underlying kind is []byte, which would
		// otherwise emit base64.
		return map[string]any{}
	}

	switch t.Kind() {
	case reflect.Pointer:
		return nullable(schemaForType(t.Elem(), mode, names, visiting))
	case reflect.Slice:
		return nullable(sliceOrArraySchema(t.Elem(), mode, names, visiting))
	case reflect.Array:
		return sliceOrArraySchema(t.Elem(), mode, names, visiting)
	case reflect.Map:
		if visiting[t] {
			return map[string]any{}
		}
		visiting[t] = true
		defer delete(visiting, t)
		return nullable(map[string]any{
			"type":                 "object",
			"additionalProperties": schemaForType(t.Elem(), mode, names, visiting),
		})
	case reflect.Struct:
		return structSchema(t, mode, names, visiting)
	case reflect.Interface:
		return map[string]any{}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.String:
		return map[string]any{"type": "string"}
	default:
		// Channels, funcs, complex numbers: not JSON-serializable, so no real
		// wire field reaches here. The unconstrained schema is the honest answer.
		return map[string]any{}
	}
}

// nullable widens a schema's string "type" into [T,"null"]. A schema with no
// string type (anySchema, or one already widened by an inner call) is returned
// unchanged.
func nullable(schema map[string]any) map[string]any {
	t, ok := schema["type"].(string)
	if !ok {
		return schema
	}
	out := make(map[string]any, len(schema))
	for k, v := range schema {
		out[k] = v
	}
	out["type"] = []any{t, "null"}
	return out
}

// sliceOrArraySchema is the shared slice/array body. The caller decides whether
// the result is nullable (slice: yes, array: no).
func sliceOrArraySchema(elem reflect.Type, mode requiredness, names map[reflect.Type]string, visiting map[reflect.Type]bool) map[string]any {
	if elem.Kind() == reflect.Uint8 {
		return map[string]any{"type": "string", "contentEncoding": "base64"}
	}
	return map[string]any{
		"type":  "array",
		"items": schemaForType(elem, mode, names, visiting),
	}
}

// structSchema emits an object with its properties and, per the mode, the
// required list.
func structSchema(t reflect.Type, mode requiredness, names map[reflect.Type]string, visiting map[reflect.Type]bool) map[string]any {
	if visiting[t] {
		return map[string]any{}
	}
	visiting[t] = true
	defer delete(visiting, t)

	properties := map[string]any{}
	required := []string{}

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue // unexported: encoding/json never reads it
		}
		jsonTag := f.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		tagName, tagOpts, _ := strings.Cut(jsonTag, ",")
		omitempty := hasTagOption(tagOpts, "omitempty")

		cleatTag := f.Tag.Get("cleat")
		if mode == requiredFromTag && hasTagOption(cleatTag, "required") {
			panic("openapi: field " + t.String() + "." + f.Name + ` carries cleat:"required" but is being ` +
				`emitted under rule (a) (requiredness from omitempty); a field carrying cleat:"required" ` +
				`is a request, so register it with registerRequest`)
		}

		if f.Anonymous && tagName == "" {
			// encoding/json promotes an embedded STRUCT's fields into this
			// struct's key set. Emit it inline (never as a $ref) so its
			// properties are available to flatten.
			embedded := schemaForType(f.Type, mode, names, visiting)
			if nested, ok := embedded["properties"].(map[string]any); ok {
				for k, v := range nested {
					properties[k] = v
				}
				if req, ok := embedded["required"].([]string); ok {
					required = append(required, req...)
				}
				continue
			}
			// A non-struct anonymous embed is keyed by its own type name, which
			// is what encoding/json does with it.
			properties[f.Name] = embedded
			continue
		}

		name := tagName
		if name == "" {
			name = f.Name // no json name: the Go field name is the wire key
		}

		properties[name] = fieldSchema(f.Type, mode, names, visiting)

		switch mode {
		case requiredFromTag:
			// Rule (a): encoding/json's isEmptyValue never omits a struct, so a
			// struct kind is always present regardless of its tag.
			if !omitempty || f.Type.Kind() == reflect.Struct {
				required = append(required, name)
			}
		case requiredDeclared:
			// Rule (b): the tag alone decides.
			if hasTagOption(cleatTag, "required") {
				required = append(required, name)
			}
		}

		if hasTagOption(cleatTag, "non-contract") {
			properties[name].(map[string]any)["x-cleat-non-contract"] = true
		}
	}

	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		sort.Strings(required)
		deduped := make([]string, 0, len(required))
		for _, name := range required {
			if len(deduped) == 0 || name != deduped[len(deduped)-1] {
				deduped = append(deduped, name)
			}
		}
		schema["required"] = deduped
	}
	return schema
}

// fieldSchema emits one struct field, applying the field-level $ref rules.
func fieldSchema(t reflect.Type, mode requiredness, names map[reflect.Type]string, visiting map[reflect.Type]bool) map[string]any {
	if name, ok := names[t]; ok {
		return refSchema(name)
	}
	switch t.Kind() {
	case reflect.Pointer:
		if name, ok := names[t.Elem()]; ok {
			return nullableRef(name)
		}
	case reflect.Slice:
		if name, ok := names[t.Elem()]; ok {
			return map[string]any{
				"type":  []any{"array", "null"},
				"items": refSchema(name),
			}
		}
	case reflect.Map:
		if name, ok := names[t.Elem()]; ok {
			return map[string]any{
				"type":                 []any{"object", "null"},
				"additionalProperties": refSchema(name),
			}
		}
	}
	return schemaForType(t, mode, names, visiting)
}

// refSchema is a component reference.
func refSchema(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

// nullableRef is a reference that may also be the JSON literal null. anyOf
// rather than a $ref sibling: see this file's doc comment.
func nullableRef(name string) map[string]any {
	return map[string]any{
		"anyOf": []any{
			refSchema(name),
			map[string]any{"type": "null"},
		},
	}
}

// hasTagOption reports whether a struct tag's option list (the text after the
// first comma) names want.
func hasTagOption(opts, want string) bool {
	for _, opt := range strings.Split(opts, ",") {
		if strings.TrimSpace(opt) == want {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Response slot helpers
//
// The seven response slots this child fills (routes_workflows.go,
// routes_core.go) share one shape: the whole OpenAPI Response Object lives in
// the operation's responses map under a "2XX" range key, with a JSON body and,
// where the handler sets one, documented response headers.
// ---------------------------------------------------------------------------

// headerObject is one OpenAPI Header Object. The shape is stated here rather
// than hand-written per slot because a bare {"type":"integer"} is not a Header
// Object, and the client check surfaces a malformed headers map as exit 2
// (UNMEASURED) pointing nowhere near the cause.
func headerObject(description, typ string, required bool) map[string]any {
	h := map[string]any{
		"description": description,
		"schema":      map[string]any{"type": typ},
	}
	if required {
		h["required"] = true
	}
	return h
}

// jsonBodyResponse is a 2XX response carrying one JSON schema and, optionally,
// documented headers.
func jsonBodyResponse(description string, schema map[string]any, headers map[string]any) map[string]any {
	resp := map[string]any{
		"description": description,
		"content": map[string]any{
			"application/json": map[string]any{"schema": schema},
		},
	}
	if len(headers) > 0 {
		resp["headers"] = headers
	}
	return resp
}

// refArray is a JSON array of one component.
//
// Hand-built rather than emitted from []T, because every list handler coerces a
// nil slice to [] before writing, so the server cannot send a null body -- and
// schemaForMode over a slice type would emit ["array","null"].
func refArray(name string) map[string]any {
	return map[string]any{
		"type":  "array",
		"items": refSchema(name),
	}
}
