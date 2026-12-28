package typescript

// The start-input schema a TypeScript build writes beside its module (cleat#5320): packages/cleat-ts/schema-emitter.mjs reads the
// type of each entry's `input` parameter with the TypeScript compiler and writes `<wasm>.schema.json`, the file the deploy stores
// and the worker validates a start input against (cmd/cleat-worker/server.go). Every validation assertion below decodes the
// emitted file as engine.EntryPointSchema and runs internal/jsonschema.Validate, which is the call the worker makes, so what is
// tested is the schema the worker would read and not a hand-written check of it.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/internal/jsonschema"
)

const schemaFixtures = "tests/typescript/testdata/schema/"

var camelHump = regexp.MustCompile(`[A-Z]`)

// snakeEntry is the ABI entry name build.sh would be given for an export (placeOrder -> place_order).
func snakeEntry(camel string) string {
	return camelHump.ReplaceAllStringFunc(camel, func(c string) string { return "_" + strings.ToLower(c) })
}

type emitted struct {
	exit    int
	stderr  string
	file    []byte // the sidecar's bytes, nil when the emitter wrote none
	schemas map[string]engine.EntryPointSchema
}

// emitSchemas runs the emitter alone (no build) on a fixture, asking for every export named in camels.
func emitSchemas(t *testing.T, root, fixture string, camels []string) emitted {
	t.Helper()
	dir := t.TempDir()
	var exports strings.Builder
	for _, c := range camels {
		exports.WriteString(snakeEntry(c) + "\t" + c + "\n")
	}
	exportsFile, out := filepath.Join(dir, "exports"), filepath.Join(dir, "out.schema.json")
	if err := os.WriteFile(exportsFile, []byte(exports.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	toolchain := filepath.Join(root, "packages", "cleat-ts")
	cmd := exec.Command("node", filepath.Join(toolchain, "schema-emitter.mjs"), filepath.Join(root, fixture), exportsFile, out, filepath.Join(toolchain, "index.ts"))
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stderr, &stderr
	res := emitted{}
	var ee *exec.ExitError
	switch err := cmd.Run(); {
	case err == nil:
	case errors.As(err, &ee):
		res.exit = ee.ExitCode()
	default:
		t.Fatalf("could not run the emitter: %v", err)
	}
	res.stderr = stderr.String()
	if b, err := os.ReadFile(out); err == nil {
		res.file = b
		if err := json.Unmarshal(b, &res.schemas); err != nil {
			t.Fatalf("the sidecar is not a map of engine.EntryPointSchema: %v\n%s", err, b)
		}
	}
	return res
}

// violation validates input against an entry's emitted params with the worker's own validator.
func violation(t *testing.T, e emitted, entry, input string) *jsonschema.ValidationError {
	t.Helper()
	s, ok := e.schemas[entry]
	if !ok {
		t.Fatalf("no schema was emitted for %s (emitted: %v)\nstderr:\n%s", entry, schemaKeys(e.schemas), e.stderr)
	}
	v, err := jsonschema.Validate(s.Params, json.RawMessage(input))
	if err != nil {
		t.Fatalf("%s: the emitted params are not a schema the validator reads: %v\n%s", entry, err, s.Params)
	}
	return v
}

func schemaKeys(m map[string]engine.EntryPointSchema) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// fullOrder is a valid input for typed.ts's `orderFull`, as a map the cases below edit.
func fullOrder() map[string]any {
	return map[string]any{
		"id": "a1", "total": 12.5, "paid": true, "kind": "retail", "tags": []any{"x"},
		"lines": []any{map[string]any{"sku": "s1"}}, "frozen": []any{}, "note": nil,
		"meta": map[string]any{"k": 1}, "nested": map[string]any{"deep": map[string]any{"flag": true}},
	}
}

func edit(base map[string]any, k string, v any) string {
	m := map[string]any{}
	for kk, vv := range base {
		m[kk] = vv
	}
	if v == deleted {
		delete(m, k)
	} else {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return string(b)
}

var deleted = new(int)

// TestTypeScriptSchemaEmitterReadsTheSupportedSubset: one emitter run over typed.ts, then every supported type is asserted by the
// validator the worker uses: a good input is accepted and a bad one is refused with the field and rule the client sees in its 400.
func TestTypeScriptSchemaEmitterReadsTheSupportedSubset(t *testing.T) {
	root := needToolchain(t)
	camels := []string{"orderStr", "orderNum", "orderBool", "orderFull", "orderGeneric", "orderNullable", "orderArray", "orderOptionalObject",
		"orderDefaulted", "orderEmptyObject", "orderVoid", "orderNoInput", "orderEnumInput", "orderNumEnum", "orderRecord",
		"orderPartial", "orderPick", "orderBox", "orderKeyed", "orderSorted", "orderNumSorted", "orderNullableEnum", "orderClass", "orderProto", "orderVoidProp"}
	e := emitSchemas(t, root, schemaFixtures+"typed.ts", camels)
	if e.exit != 0 {
		t.Fatalf("the emitter exited %d:\n%s", e.exit, e.stderr)
	}
	// Every entry has a schema (a supported subset omits nothing), in the shape engine.EntryPointSchema carries.
	for _, c := range camels {
		s, ok := e.schemas[snakeEntry(c)]
		if !ok {
			t.Errorf("no schema for %s:\n%s", c, e.stderr)
			continue
		}
		if len(s.Params) == 0 || string(s.Result) != "{}" {
			t.Errorf("%s: params=%s result=%s, want a params schema and result {}", c, s.Params, s.Result)
		}
	}
	if e.stderr != "" {
		t.Errorf("the emitter reported on stderr for a fixture of supported types:\n%s", e.stderr)
	}

	var compact bytes.Buffer
	if err := json.Compact(&compact, e.schemas["order_record"].Params); err != nil {
		t.Fatal(err)
	}
	if want := `{"additionalProperties":{"items":{"type":"string"},"type":"array"},"type":"object"}`; compact.String() != want {
		t.Errorf("Record<string, string[]> emitted %s, want %s", compact.String(), want)
	}

	// The worker's validator ignores `enum`, so no accepted/refused case below can see it: the emitted shape is pinned instead, with
	// the members sorted whatever order the source declares them in, and `null` appended last for a nullable union.
	for entry, want := range map[string]string{
		"order_enum_input":    `{"enum":["a","b"],"type":"string"}`,
		"order_sorted":        `{"enum":["aa","mm","zz"],"type":"string"}`,
		"order_num_sorted":    `{"enum":[4,30,200],"type":"number"}`,
		"order_num_enum":      `{"enum":[1,2],"type":"number"}`,
		"order_nullable_enum": `{"enum":["x","y",null],"type":["string","null"]}`,
		// A property named __proto__ is a key of `properties` like any other, not lost to the prototype setter.
		"order_proto": `{"additionalProperties":true,"properties":{"__proto__":{"type":"string"},"id":{"type":"string"}},"required":["__proto__","id"],"type":"object"}`,
		// A class instance: its public members, optional ones not required.
		"order_class": `{"additionalProperties":true,"properties":{"id":{"type":"string"},"n":{"type":"number"}},"required":["id"],"type":"object"}`,
		// `string | void` is optional, like `string | undefined`.
		"order_void_prop": `{"additionalProperties":true,"properties":{"id":{"type":"string"},"v":{"type":"string"}},"required":["id"],"type":"object"}`,
	} {
		var got bytes.Buffer
		if err := json.Compact(&got, e.schemas[entry].Params); err != nil {
			t.Fatalf("%s: %v", entry, err)
		}
		if got.String() != want {
			t.Errorf("%s emitted %s, want %s", entry, got.String(), want)
		}
	}

	full := fullOrder()
	deepBad := map[string]any{"deep": map[string]any{"flag": "yes"}}
	cases := []struct {
		entry, input        string
		wantField, wantRule string // empty wantRule: the input must be accepted
	}{
		{"order_str", `"x"`, "", ""},
		{"order_str", `5`, "", "type"},
		{"order_num", `5`, "", ""},
		{"order_num", `"5"`, "", "type"},
		{"order_bool", `false`, "", ""},
		{"order_bool", `"false"`, "", "type"},

		// An interface with every kind of member: required, optional, `| undefined`, any and unknown (neither required), arrays,
		// string- and number-literal unions, a nullable, an imported interface through a re-export, Record, and nesting.
		{"order_full", edit(full, "id", "a1"), "", ""},
		{"order_full", edit(full, "id", deleted), "id", "required"},
		{"order_full", edit(full, "id", 7), "id", "type"},
		{"order_full", edit(full, "tags", []any{1}), "tags.0", "type"},
		{"order_full", edit(full, "tags", "x"), "tags", "type"},
		{"order_full", edit(full, "kind", 3), "kind", "type"},
		{"order_full", edit(full, "kind", "wholesale"), "", ""},
		{"order_full", edit(full, "level", 2), "", ""},
		{"order_full", edit(full, "level", "2"), "level", "type"},
		{"order_full", edit(full, "level", deleted), "", ""},
		{"order_full", edit(full, "note", nil), "", ""},
		{"order_full", edit(full, "note", deleted), "note", "required"},
		{"order_full", edit(full, "note", 4), "note", "type"},
		{"order_full", edit(full, "maybe", deleted), "", ""},
		{"order_full", edit(full, "maybe", 1), "maybe", "type"},
		{"order_full", edit(full, "extra", map[string]any{"any": "thing"}), "", ""},
		{"order_full", edit(full, "anything", 9), "", ""},
		{"order_full", edit(full, "lines", []any{map[string]any{"qty": 2}}), "lines.0.sku", "required"},
		{"order_full", edit(full, "lines", []any{map[string]any{"sku": "s", "qty": "2"}}), "lines.0.qty", "type"},
		{"order_full", edit(full, "ship", map[string]any{"city": "c", "zip": nil}), "", ""},
		{"order_full", edit(full, "ship", map[string]any{"city": "c"}), "ship.zip", "required"},
		// A Record's value type is emitted as additionalProperties, which the validator does not enforce (internal/jsonschema/validate.go:
		// "additionalProperties is deliberately not enforced"), so a wrong value is accepted today; the emitted shape is pinned below.
		{"order_full", edit(full, "meta", map[string]any{"k": "v"}), "", ""},
		{"order_full", edit(full, "meta", []any{}), "meta", "type"},
		{"order_full", edit(full, "nested", deepBad), "nested.deep.flag", "type"},
		{"order_full", edit(full, "unknown_extra_key", 1), "", ""}, // additionalProperties is permissive, as in every other build
		{"order_full", `[]`, "", "type"},

		{"order_generic", `{"name":"a"}`, "", ""},
		{"order_generic", `{}`, "name", "required"}, // `workflow<Alias>`: the type argument, not an annotation, names the input

		// `T | null` at the top level: a JSON null reaches the guest as null.
		{"order_nullable", `null`, "", ""},
		{"order_nullable", `{"name":"a"}`, "", ""},
		{"order_nullable", `{}`, "name", "required"},
		{"order_nullable", `5`, "", "type"},

		{"order_array", `[{"sku":"a"}]`, "", ""},
		{"order_array", `[]`, "", ""},
		{"order_array", `[{"qty":1}]`, ".0.sku", "required"},
		{"order_array", `{}`, "", "type"},

		// A top-level optional input arrives as `{}` when omitted: S(T) is emitted only where `{}` satisfies it.
		{"order_optional_object", `{}`, "", ""},
		{"order_optional_object", `{"a":"x","b":2}`, "", ""},
		{"order_optional_object", `{"a":1}`, "a", "type"},
		{"order_defaulted", `{}`, "", ""},
		{"order_defaulted", `{"a":false}`, "a", "type"},

		// No constraint is stated where TypeScript states none: `{}` admits every non-nullish value.
		{"order_empty_object", `5`, "", ""},
		{"order_empty_object", `{"x":1}`, "", ""},
		{"order_void", `{"anything":1}`, "", ""},
		{"order_no_input", `{}`, "", ""},
		{"order_no_input", `"x"`, "", ""},

		{"order_enum_input", `"a"`, "", ""},
		{"order_enum_input", `5`, "", "type"},
		{"order_num_enum", `2`, "", ""},
		{"order_num_enum", `"2"`, "", "type"},
		{"order_record", `{"k":["a"],"j":[]}`, "", ""},
		{"order_record", `[]`, "", "type"},
		{"order_partial", `{}`, "", ""},
		{"order_partial", `{"b":"x"}`, "b", "type"},
		{"order_pick", `{"id":"a","paid":false}`, "", ""},
		{"order_pick", `{"id":"a"}`, "paid", "required"},
		{"order_box", `{"v":["a"]}`, "", ""},
		{"order_box", `{"v":[1]}`, "v.0", "type"},
		{"order_keyed", `{"x":1,"y":2}`, "", ""},
		{"order_keyed", `{"x":1}`, "y", "required"},
		{"order_class", `{"id":"a"}`, "", ""},
		{"order_class", `{}`, "id", "required"},
		{"order_proto", `{"id":"a","__proto__":"p"}`, "", ""},
		{"order_proto", `{"id":"a","__proto__":1}`, "__proto__", "type"},
		{"order_proto", `{"id":"a"}`, "__proto__", "required"},
		{"order_void_prop", `{"id":"a"}`, "", ""},
	}
	for _, c := range cases {
		v := violation(t, e, c.entry, c.input)
		switch {
		case c.wantRule == "" && v != nil:
			t.Errorf("%s %s: refused (%s), want accepted", c.entry, c.input, v)
		case c.wantRule != "" && v == nil:
			t.Errorf("%s %s: accepted, want %s on %q", c.entry, c.input, c.wantRule, c.wantField)
		case v != nil && (v.Rule != c.wantRule || v.Field != c.wantField):
			t.Errorf("%s %s: refused as %s on %q (%s), want %s on %q", c.entry, c.input, v.Rule, v.Field, v.Message, c.wantRule, c.wantField)
		}
	}
}

// unsupportedCases are the entries of unsupported.ts that must be absent from the sidecar, each with the reason the emitter
// gives on stderr. The positive control is `supported`, in the same file and the same run.
var unsupportedCases = []struct{ camel, reason string }{
	{"bigint", "bigint"},
	{"sym", "symbol"},
	{"date", "is a function"},
	{"dateTop", "is a function"},
	{"mapField", "is a function"},
	{"tuple", "a tuple type"},
	{"intersection", "an intersection type"},
	{"mixedUnion", "a union that is not"},
	{"objectUnion", "a union that is not"},
	{"enumType", "a TypeScript enum"},
	{"template", "template literal"},
	{"typeParam", "an open type parameter"},
	{"recursive", "a recursive type"},
	{"tooDeep", "nested deeper than 32"},
	{"stringIndexWithNamed", "a string index signature beside named properties"},
	{"numberIndex", "a number or symbol index signature"},
	{"unresolvedImport", "could not be resolved"},
	{"unresolvedNested", "could not be resolved"},
	{"unresolvedName", "could not be resolved"},
	{"topAny", "typed any or unknown"},
	{"topUnknown", "typed any or unknown"},
	{"untypedInput", "typed any or unknown"},
	{"optionalRequired", "would refuse the {} an omitted input"},
	{"optionalString", "would refuse the {} an omitted input"},
	{"restOne", "a rest parameter"},
	{"restTuple", "a rest parameter"},
	{"classPrivate", `the property "secret" is private or protected`},
	{"classProtected", `the property "shared" is private or protected`},
	{"classHash", `the property "#hidden" is private or protected`},
	{"classParamProp", `the property "token" is private or protected`},
	{"voidUnionRequired", "would refuse the {} an omitted input"},
	{"recordNever", "the type never"},
	{"neverField", "the type never"},
	{"nullTop", "standalone null, undefined or void"},
	{"undefinedTop", "standalone null, undefined or void"},
	{"literalTrue", "a boolean literal"},
	{"nonPrimitive", "the keyword type object"},
	{"functionField", "is a function"},
	{"methodField", "is a function"},
	{"notAWorkflow", "the export is not"},
	{"plainFunction", "the export is not"},
	{"localWorkflow", "not a call of workflow from @cleat/ts"},
	{"missingExport", "has no export"},
}

// TestTypeScriptSchemaEmitterOmitsAnEntryItCannotRead: an input type the emitter cannot read EXACTLY leaves the entry out of the
// sidecar (it starts untyped, as a Go build with an unreadable signature does) and says why on stderr. It never emits a fallback.
// `supported`, in the same file and run, is the control: a emitter that omitted everything would pass the absence checks below.
func TestTypeScriptSchemaEmitterOmitsAnEntryItCannotRead(t *testing.T) {
	root := needToolchain(t)
	camels := []string{"supported"}
	for _, c := range unsupportedCases {
		camels = append(camels, c.camel)
	}
	e := emitSchemas(t, root, schemaFixtures+"unsupported.ts", camels)
	if e.exit != 0 {
		t.Fatalf("the emitter exited %d (an unreadable type is not a failure of the build):\n%s", e.exit, e.stderr)
	}
	if v := violation(t, e, "supported", `{"id":"a"}`); v != nil {
		t.Errorf("control: the supported entry refused a good input: %s", v)
	}
	if v := violation(t, e, "supported", `{}`); v == nil || v.Rule != "required" {
		t.Errorf("control: the supported entry did not refuse a missing id: %v", v)
	}
	for _, c := range unsupportedCases {
		t.Run(c.camel, func(t *testing.T) {
			entry := snakeEntry(c.camel)
			if s, ok := e.schemas[entry]; ok {
				t.Errorf("a schema was emitted for an unreadable entry: %s", s.Params)
			}
			var line string
			for _, l := range strings.Split(e.stderr, "\n") {
				if strings.HasPrefix(l, "schema: "+entry+": ") {
					line = l
				}
			}
			if line == "" || !strings.Contains(line, c.reason) {
				t.Errorf("stderr has no line `schema: %s: ...%s...`; the line found: %q", entry, c.reason, line)
			}
		})
	}
	if got, want := len(e.schemas), 1; got != want {
		t.Errorf("the sidecar holds %d entries %v, want only `supported`", got, schemaKeys(e.schemas))
	}
}

// TestTypeScriptSchemaEmitterIsDeterministic: the sidecar is part of what is deployed, so one source gives one file, byte for
// byte, with the keys of every object sorted.
func TestTypeScriptSchemaEmitterIsDeterministic(t *testing.T) {
	root := needToolchain(t)
	camels := []string{"orderFull", "orderGeneric", "orderRecord", "orderNullable", "orderEnumInput"}
	a := emitSchemas(t, root, schemaFixtures+"typed.ts", camels)
	b := emitSchemas(t, root, schemaFixtures+"typed.ts", camels)
	if a.exit != 0 || a.file == nil || !bytes.Equal(a.file, b.file) {
		t.Fatalf("two runs differ, or none wrote a file (exit %d):\n%s\n---\n%s", a.exit, a.file, b.file)
	}
	// Walk the token stream, not a decoded map (a Go map has no order to check).
	dec := json.NewDecoder(bytes.NewReader(a.file))
	var keys [][]string
	var walk func()
	walk = func() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		switch tok {
		case json.Delim('{'):
			var ks []string
			for dec.More() {
				k, _ := dec.Token()
				ks = append(ks, k.(string))
				walk()
			}
			_, _ = dec.Token()
			keys = append(keys, ks)
		case json.Delim('['):
			for dec.More() {
				walk()
			}
			_, _ = dec.Token()
		}
	}
	walk()
	if len(keys) < 10 {
		t.Fatalf("control: only %d objects were walked", len(keys))
	}
	for _, ks := range keys {
		if !sort.StringsAreSorted(ks) {
			t.Errorf("an object's keys are not sorted: %v", ks)
		}
	}
	if !bytes.HasSuffix(a.file, []byte("\n")) {
		t.Errorf("the file does not end in a newline")
	}
}

// runBuildScript runs packages/cleat-ts/build.sh into a fixed OUT_DIR (build() makes a fresh one per call).
func runBuildScript(t *testing.T, root, src, entries, outDir, outName string) {
	t.Helper()
	cmd := exec.Command(filepath.Join(root, "packages", "cleat-ts", "build.sh"), src, entries)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "OUT_DIR="+outDir, "OUT_NAME="+outName)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build.sh %s: %v\n%s", src, err, out)
	}
}

// TestTypeScriptBuildWritesTheSchemaSidecarAndRemovesAStaleOne: the sidecar reaches OUT_DIR beside the module, and a build that
// writes none cannot leave an earlier build's behind (a stale schema would validate against a module it does not describe).
func TestTypeScriptBuildWritesTheSchemaSidecarAndRemovesAStaleOne(t *testing.T) {
	root := needToolchain(t)
	out := t.TempDir()
	sidecar := filepath.Join(out, "order.wasm.schema.json")

	runBuildScript(t, root, schemaFixtures+"order.ts", "place_order", out, "order")
	b, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("a build of a typed workflow wrote no sidecar beside the module: %v", err)
	}
	var m map[string]engine.EntryPointSchema
	if err := json.Unmarshal(b, &m); err != nil || len(m["place_order"].Params) == 0 {
		t.Fatalf("the sidecar is not the schema of place_order: %v\n%s", err, b)
	}
	if _, err := os.Stat(filepath.Join(out, "order.wasm")); err != nil {
		t.Fatalf("the module is missing: %v", err)
	}

	// The same OUT_DIR and name, a source whose input cannot be typed: the module is replaced and the sidecar must go.
	runBuildScript(t, root, schemaFixtures+"order_untyped.ts", "place_order", out, "order")
	if _, err := os.Stat(sidecar); err == nil {
		t.Errorf("the previous build's sidecar is still beside the rebuilt module")
	}
	if _, err := os.Stat(filepath.Join(out, "order.wasm")); err != nil {
		t.Errorf("the rebuilt module is missing: %v", err)
	}
}

// TestTypeScriptStartInputIsValidatedAgainstTheBuiltSchema is the end-to-end test: `cleat build --target ts` writes the sidecar,
// the deploy stores it, and a real worker answers a start input that does not match the declared type with the 400 every other
// language's schema produces. The same module deployed without its sidecar is the control: it accepts the input the typed one
// refuses, so the 400 is the schema's and not something else's.
func TestTypeScriptStartInputIsValidatedAgainstTheBuiltSchema(t *testing.T) {
	e := newWorkerEnv(t, nil)
	root := e.root
	bin := t.TempDir()
	cleatBin, ctl := filepath.Join(bin, "cleat"), filepath.Join(bin, "cleatctl")
	goBuild(t, root, cleatBin, "./cmd/cleat")
	// cleatctl stores a build's schema sidecar on all three dialects (cmd/cleatctl/deploy.go); newWorkerEnv's deploy tool for
	// MySQL and SQL Server, cmd/deploy-workflow, does not, so it is not used here.
	goBuild(t, root, ctl, "./cmd/cleatctl")

	out := t.TempDir()
	code, text := cleatBuildTS(t, cleatBin, root, filepath.Join(root, "packages", "cleat-ts"), "-o", out, schemaFixtures+"order.ts:place_order")
	if code != 0 {
		t.Fatalf("cleat build --target ts exited %d:\n%s", code, text)
	}
	wasm := filepath.Join(out, "order.wasm")
	if !strings.Contains(text, "Wrote "+wasm+".schema.json") {
		t.Errorf("the build does not say it wrote the sidecar:\n%s", text)
	}
	deploy := func(name, path string) {
		t.Helper()
		args := []string{"--driver", activeDialect(t).name, "-db", e.ownerDSN, "deploy", "workflow", name, path}
		if b, err := exec.Command(ctl, args...).CombinedOutput(); err != nil {
			t.Fatalf("cleatctl deploy workflow %s: %v\n%s", name, err, b)
		}
	}
	deploy("order", wasm)
	// The control: the same module, in a directory with no sidecar beside it.
	bare := filepath.Join(t.TempDir(), "order_nosidecar.wasm")
	b, err := os.ReadFile(wasm)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bare, b, 0o644); err != nil {
		t.Fatal(err)
	}
	deploy("order_nosidecar", bare)

	w := startWorker(t, e.workerBin, e.appDSN, e.ownerDSN)
	start := func(name string, input any) (int, map[string]any) {
		return api(t, w, e.key, "POST", "/api/workflows/"+name+"/start", map[string]any{"input": input})
	}

	for _, c := range []struct {
		name  string
		input any
		field string
		rule  string
	}{
		{"missing id", map[string]any{"tags": []any{}}, "id", "required"},
		{"id of the wrong type", map[string]any{"id": 7, "tags": []any{}}, "id", "type"},
		{"an element of the wrong type", map[string]any{"id": "a", "tags": []any{1}}, "tags.0", "type"},
	} {
		t.Run("refused: "+c.name, func(t *testing.T) {
			code, r := start("order", c.input)
			if code != 400 || r["field"] != c.field || r["rule"] != c.rule {
				t.Errorf("start: HTTP %d %v, want 400 field=%s rule=%s", code, r, c.field, c.rule)
			}
		})
	}
	t.Run("a good input runs to completion", func(t *testing.T) {
		id := startRun(t, w, e.key, "order", map[string]any{"id": "o-1", "tags": []any{"a", "b"}, "extra": true})
		done := waitTerminal(t, w, e.key, id, 60*time.Second)
		if s, _ := done["status"].(string); s != "done" {
			t.Fatalf("status = %q, want done; reply %v\nworker log tail:\n%s", s, done, tail(w.out.String(), 3000))
		}
		if got := resultObject(t, done); got["id"] != "o-1" || got["tags"] != float64(2) {
			t.Errorf("result = %v, want {id: o-1, tags: 2}", got)
		}
	})
	t.Run("no sidecar is a build as before", func(t *testing.T) {
		// The input the typed deploy refuses with a 400 is accepted here: the schema is the only thing that differed.
		id := startRun(t, w, e.key, "order_nosidecar", map[string]any{"tags": []any{}})
		waitTerminal(t, w, e.key, id, 60*time.Second)
	})
}
