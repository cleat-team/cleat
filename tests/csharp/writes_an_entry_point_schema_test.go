//go:build cgo

package csharp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/internal/jsonschema"
	"github.com/cleat-team/cleat/plugin"
)

// cleat#5320: `cleat build --target csharp` writes <wasm>.schema.json, the params schema of every entry, so the worker refuses a bad start input
// before a run exists. The rule that matters is the DIRECTION RULE: a schema may be looser than the System.Text.Json decoder, never stricter, because
// a schema that refuses an input the decoder accepts turns a working start into a 400. So the emitter's rows (what it writes per shape) are one test
// and the agreement with the REAL decoder is another: the same documents go through the generated dispatch (EntryHost.SplitInput, the table, the
// generated Read) inside the fixture's probe_decode entry, and through the worker's own validator, and a case the validator refuses and the decoder
// accepts fails the test.
//
// The fixture is tests/csharp/testdata/schemas: one entry per shape, built ONCE per process by the real `cleat build`. It is a tier-2 test: the
// build needs the pinned container, so it skips without docker and FAILS where CLEAT_REQUIRE_TOOLCHAINS declares csharp (needDocker).

type schemaFixtureBuild struct {
	wasm    []byte
	sidecar []byte // the CLI's <wasm>.schema.json
	raw     []byte // the generator's own file, before the CLI re-encodes (and bounds) it
	log     string
	err     string
}

var (
	schemaFixtureOnce sync.Once
	schemaFixtureVal  schemaFixtureBuild
)

func schemaFixture(t *testing.T) *schemaFixtureBuild {
	t.Helper()
	needDocker(t)
	root := repoRoot(t)
	needPlatform(t, root, "linux/"+runtime.GOARCH)
	schemaFixtureOnce.Do(func() {
		fx := &schemaFixtureVal
		work, err := os.MkdirTemp("", "cleat-schemas-")
		if err != nil {
			fx.err = fmt.Sprintf("no temporary directory: %v", err)
			return
		}
		defer os.RemoveAll(work)
		bin := filepath.Join(work, "cleat")
		build := exec.Command("go", "build", "-o", bin, "./cmd/cleat")
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			fx.err = fmt.Sprintf("building cleat: %v\n%s", err, out)
			return
		}
		outDir := filepath.Join(work, "out")
		cmd := exec.Command(bin, "build", "--target", "csharp", "-o", outDir, "--version", "1", "tests/csharp/testdata/schemas")
		cmd.Dir = root
		log, err := cmd.CombinedOutput()
		fx.log = string(log)
		if err != nil {
			fx.err = fmt.Sprintf("cleat build --target csharp failed (%v):\n%s", err, log)
			return
		}
		if fx.wasm, err = os.ReadFile(filepath.Join(outDir, "schemas.wasm")); err != nil {
			fx.err = fmt.Sprintf("no schemas.wasm: %v\n%s", err, log)
			return
		}
		// Absent is a state the rows report by name, not a build failure: an empty sidecar fails every row below.
		fx.sidecar, _ = os.ReadFile(filepath.Join(outDir, "schemas.wasm.schema.json"))
		// build.sh mounts the checkout read-write, so the generator's file lands in the project's obj/ on the host.
		fx.raw, _ = os.ReadFile(filepath.Join(root, "tests", "csharp", "testdata", "schemas", "obj", "cleat-entry-schemas.json"))
	})
	if schemaFixtureVal.err != "" {
		t.Fatalf("the schema fixture was not built, so nothing below was measured:\n%s", schemaFixtureVal.err)
	}
	return &schemaFixtureVal
}

type sidecarEntry struct {
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func (fx *schemaFixtureBuild) schemas(t *testing.T) map[string]sidecarEntry {
	t.Helper()
	if len(fx.sidecar) == 0 {
		t.Fatalf("the build wrote no <wasm>.schema.json: every entry started untyped.\n%s", fx.log)
	}
	var m map[string]sidecarEntry
	if err := json.Unmarshal(fx.sidecar, &m); err != nil {
		t.Fatalf("the sidecar is not the {name: {params, result}} document: %v", err)
	}
	return m
}

func (fx *schemaFixtureBuild) params(t *testing.T, entry string) json.RawMessage {
	t.Helper()
	e, ok := fx.schemas(t)[entry]
	if !ok {
		t.Fatalf("no schema for entry %q: an entry must never be omitted", entry)
	}
	return e.Params
}

func canon(t *testing.T, s string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	return v
}

// ---- the emitter's rows ----------------------------------------------------------------------------------------

const (
	tStrN = `{"type":["string","null"]}`
	tInt  = `{"type":"integer"}`
)

// personSchema is the Person DTO's schema with its member names mapped by n (identity under Plain, lower-first under CamelCase).
func personSchema(n func(string) string) string {
	home := `{"type":["object","null"],"properties":{"` + n("City") + `":` + tStrN + `,"` + n("Lines") + `":{"type":["array","null"],"items":` + tStrN + `}}}`
	props := []string{
		`"` + n("Name") + `":` + tStrN,
		`"` + n("Age") + `":` + tInt,
		`"` + n("Tags") + `":{"type":["array","null"],"items":` + tStrN + `}`,
		`"` + n("Home") + `":` + home,
		`"` + n("Score") + `":{"type":["number","null"]}`,
		`"` + n("Id") + `":{"type":"string"}`,
		`"` + n("State") + `":` + tInt,
		`"` + n("Map") + `":{"type":["object","null"]}`,
		`"` + n("Raw") + `":{}`,
		`"` + n("Node") + `":{}`,
		`"` + n("Obj") + `":{}`,
		`"` + n("Flag") + `":{"type":"boolean"}`,
		`"` + n("When") + `":{"type":"string"}`,
	}
	return `{"type":["object","null"],"properties":{` + strings.Join(props, ",") + `}}`
}

func lowerFirst(s string) string { return strings.ToLower(s[:1]) + s[1:] }
func same(s string) string       { return s }

func objOnly(entries ...string) map[string]string {
	m := map[string]string{}
	for _, e := range entries {
		m[e] = `{"type":["object","null"]}`
	}
	return m
}

func anyOf(entries ...string) map[string]string {
	m := map[string]string{}
	for _, e := range entries {
		m[e] = `{}`
	}
	return m
}

func merge(ms ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func TestCSharpSchemaEmitterRows(t *testing.T) {
	fx := schemaFixture(t)
	root := repoRoot(t)

	rows := []struct {
		name    string
		entries map[string]string
	}{
		{"primitives", merge(anyOf("none", "element", "node", "string_rule"), map[string]string{
			"scalar_bool": `{"type":"boolean"}`, "scalar_int": tInt, "scalar_long": tInt, "scalar_double": `{"type":"number"}`})},
		{"dto_camel", map[string]string{"dto_camel": personSchema(lowerFirst)}},
		{"dto_plain", map[string]string{"dto_plain": personSchema(same), "lenient": personSchema(same), "disallow": personSchema(same)}},
		{"dto_property_name", map[string]string{"dto_property_name": `{"type":["object","null"],"properties":{"full_name":` + tStrN + `,"n":` + tInt + `}}`}},
		// A [JsonIgnore] member is absent from properties AND required (it is also `required` in the fixture); an extension-data member is absent;
		// a write-side-only ignore condition (WhenWritingNull) still reads, so it stays.
		{"dto_ignore", map[string]string{"dto_ignore": `{"type":["object","null"],"properties":{"Keep":` + tStrN + `,"Maybe":` + tStrN + `}}`}},
		{"dto_required", map[string]string{
			"dto_required":              `{"type":["object","null"],"properties":{"A":` + tStrN + `,"B":` + tInt + `,"C":` + tStrN + `},"required":["A","B"]}`,
			"dto_sets_required_members": `{"type":["object","null"],"properties":{"A":` + tStrN + `,"B":` + tInt + `},"required":["B"]}`}},
		{"getonly_unused_ctor", map[string]string{"getonly_unused_ctor": `{"type":["object","null"],"properties":{"Real":` + tStrN + `}}`}},
		// Members bound through a parameterized constructor the decoder uses: the positional record (init-only properties), the readonly record struct,
		// a class whose only public constructor binds get-only properties, and a [JsonConstructor] one; the camel rows match parameters by JSON name.
		{"ctor_bound", map[string]string{
			"ctor_record":           `{"type":["object","null"],"properties":{"Id":` + tStrN + `,"Qty":` + tInt + `}}`,
			"ctor_record_struct":    `{"type":"object","properties":{"X":` + tInt + `,"Label":` + tStrN + `}}`,
			"ctor_only_class":       `{"type":["object","null"],"properties":{"Name":` + tStrN + `,"Count":` + tInt + `}}`,
			"ctor_json_constructor": `{"type":["object","null"],"properties":{"Name":` + tStrN + `,"Extra":` + tInt + `,"Free":` + tStrN + `}}`,
			"ctor_record_camel":     `{"type":["object","null"],"properties":{"id":` + tStrN + `,"qty":` + tInt + `}}`,
			"ctor_only_class_camel": `{"type":["object","null"],"properties":{"name":` + tStrN + `,"count":` + tInt + `}}`}},
		{"private_setter", map[string]string{"private_setter": `{"type":["object","null"],"properties":{"C":` + tStrN + `}}`}},
		{"struct_param_ctor", map[string]string{"struct_param_ctor": `{"type":"object","properties":{"V":` + tInt + `}}`}},
		{"shapes", map[string]string{
			"new_hiding":           `{"type":["object","null"],"properties":{"B":` + tInt + `,"A":` + tInt + `,"D":` + tStrN + `}}`,
			"inheritance":          `{"type":["object","null"],"properties":{"P":` + tInt + `,"Q":` + tStrN + `}}`,
			"fields":               `{"type":["object","null"],"properties":{"F":` + tInt + `,"P":` + tStrN + `}}`,
			"struct_root":          `{"type":"object","properties":{"A":` + tInt + `,"B":` + tStrN + `}}`,
			"nullable_struct_root": `{"type":["object","null"],"properties":{"A":` + tInt + `,"B":` + tStrN + `}}`,
			"jsonelement_member":   `{"type":["object","null"],"properties":{"J":{},"N":{}}}`,
			"property_order":       `{"type":["object","null"],"properties":{"A":` + tInt + `,"B":` + tStrN + `}}`,
			"list_root":            `{"type":["array","null"],"items":` + personSchema(same) + `}`,
			"dict_root":            `{"type":["object","null"]}`,
			"camel_names": `{"type":["object","null"],"properties":{"urlValue":` + tInt + `,"ioStream":` + tInt + `,"x":` + tInt +
				`,"_Under":` + tInt + `,"éCole":` + tInt + `,"a1B":` + tInt + `}}`}},
		{"dropped_names", map[string]string{
			"dropped_names":     `{"type":["object","null"],"properties":{"Keep":` + tInt + `}}`,
			"dropped_surrogate": `{"type":["object","null"],"properties":{"Keep":` + tInt + `}}`}},
		{"bcl", map[string]string{"bcl": `{"type":["object","null"],"properties":{"V":{},"M":{},"N":{},"U":{},"Ok":` + tInt + `}}`}},
		{"widened", merge(anyOf("w_type_converter", "w_polymorphic", "w_future", "w_custom_enumerable", "w_bytes", "w_undeclared", "w_conv_context"),
			map[string]string{"w_member_converter": `{"type":["object","null"],"properties":{"X":{},"Y":` + tInt + `}}`})},
		{"object-only", merge(objOnly("o_snake", "o_insensitive", "o_web", "o_dup_name", "o_type_number_handling", "web_nums", "o_ctor_type_mismatch"))},
		{"number_handling", map[string]string{
			"numstr":   `{"type":["object","null"],"properties":{"Xs":{"type":["array","null"],"items":{}},"Arr":{"type":["array","null"],"items":{}},"N":{},"Es":{"type":["array","null"],"items":{}},"Plain":{}}}`,
			"str_enum": `{"type":["object","null"],"properties":{"S":{},"L":{"type":["array","null"],"items":{}}}}`}},
		{"recursive", map[string]string{"recursive": `{"type":["object","null"],"properties":{"Name":` + tStrN + `,"Next":{},"Kids":{"type":["array","null"],"items":{}}}}`}},
		// The probes are entries too: every entry gets a schema, none is omitted.
		{"probes", anyOf("probe_bool", "probe_int", "probe_long", "probe_double", "probe_decode", "probe_camel")},
	}
	covered := map[string]bool{}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			for entry, want := range r.entries {
				covered[entry] = true
				got := fx.params(t, entry)
				var g any
				if err := json.Unmarshal(got, &g); err != nil {
					t.Errorf("%s: params is not JSON: %v", entry, err)
					continue
				}
				if !reflect.DeepEqual(g, canon(t, want)) {
					t.Errorf("%s:\n got  %s\n want %s", entry, got, want)
				}
				if e := fx.schemas(t)[entry]; strings.TrimSpace(string(e.Result)) != "{}" {
					t.Errorf("%s: result = %s, want {}", entry, e.Result)
				}
			}
		})
	}
	t.Run("every_entry_has_a_row", func(t *testing.T) {
		// deep_chain and wide_dag have their own tests below; a new entry with no row would otherwise be untested.
		var missing []string
		for name := range fx.schemas(t) {
			if !covered[name] && name != "deep_chain" && name != "wide_dag" {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("entries with a schema and no row: %v", missing)
		}
	})
	t.Run("dropped_names_leave_no_escape", func(t *testing.T) {
		// A NUL or surrogate escape in the sidecar would be refused by the deploy and by the CLI (which would then build untyped).
		for _, bad := range []string{`\u0000`, `\ud800`, `\uD800`, "__cleat_entry__", "__entry_point"} {
			if bytes.Contains(fx.sidecar, []byte(bad)) {
				t.Errorf("the sidecar contains %q", bad)
			}
		}
	})
	t.Run("wide_dag", func(t *testing.T) {
		// 2 x 14 levels expands to 2^14 paths unbounded; the node budget stops it, and the rest of each path is {}.
		n := countSchemaNodes(canon(t, string(fx.params(t, "wide_dag"))))
		if n > 2048 || n < 100 {
			t.Errorf("wide_dag has %d typed member schemas, want a bounded count (at most 2048) that is still typed", n)
		}
	})
	t.Run("golden", func(t *testing.T) {
		// The CLI's file byte for byte, except the two entries that are large by design (a 50-level chain and a 2048-node DAG, about 800 KB between
		// them): those have their own tests, and their blocks are cut from both sides by the line structure MarshalIndent gives a top-level key. What
		// is left is TEXT, not JSON (the entry before the last cut keeps its trailing comma), which is all a byte comparison needs.
		got := withoutBigEntries(fx.sidecar)
		path := filepath.Join(root, "tests", "csharp", "testdata", "schemas", "want.schema.json")
		if os.Getenv("CLEAT_UPDATE_SCHEMA_GOLDEN") == "1" {
			if err := os.WriteFile(path, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("the golden file is missing: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("the CLI's <wasm>.schema.json differs from testdata/schemas/want.schema.json (%d bytes, want %d); regenerate it deliberately with CLEAT_UPDATE_SCHEMA_GOLDEN=1 if the change is intended: first differing byte %d",
				len(got), len(want), firstDiff(got, want))
		}
		if bytes.Equal(got, fx.sidecar) {
			t.Errorf("withoutBigEntries removed nothing, so the golden claims more than it compares")
		}
	})
	t.Run("the_build_says_it_wrote_it", func(t *testing.T) {
		if !strings.Contains(fx.log, "schemas.wasm.schema.json") {
			t.Errorf("the build log does not mention the sidecar:\n%s", fx.log)
		}
	})
}

// withoutBigEntries drops the "deep_chain" and "wide_dag" blocks of an indented sidecar: a block starts at its two-space key line and ends before the
// next two-space key line or the closing brace.
func withoutBigEntries(b []byte) []byte {
	var out [][]byte
	skip := false
	for _, line := range bytes.Split(b, []byte("\n")) {
		if bytes.HasPrefix(line, []byte(`  "`)) {
			skip = bytes.HasPrefix(line, []byte(`  "deep_chain": `)) || bytes.HasPrefix(line, []byte(`  "wide_dag": `))
		} else if bytes.HasPrefix(line, []byte("}")) {
			skip = false
		}
		if !skip {
			out = append(out, line)
		}
	}
	return bytes.Join(out, []byte("\n"))
}

func firstDiff(a, b []byte) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// countSchemaNodes counts the property and item schemas below the root.
func countSchemaNodes(v any) int {
	n := 0
	m, ok := v.(map[string]any)
	if !ok {
		return 0
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for _, p := range props {
			if pm, ok := p.(map[string]any); ok && len(pm) > 0 { // {} is the widened remainder, not a typed schema
				n += 1 + countSchemaNodes(p)
			}
		}
	}
	if it, ok := m["items"].(map[string]any); ok && len(it) > 0 {
		n += 1 + countSchemaNodes(it)
	}
	return n
}

// jsonDepth is the nesting depth of the JSON text, counting arrays and objects.
func jsonDepth(t *testing.T, b []byte) int {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	depth, max := 0, 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if d, ok := tok.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
				if depth > max {
					max = depth
				}
			} else {
				depth--
			}
		}
	}
	return max
}

// TestCSharpSchemaStaysWithinTheDeployDepthLimit: the deploy refuses a stored schema document nested more than 100 deep
// (cmd/cleat-worker/definition_upload_fields.go, maxStoredJSONDepth). A 50-level chain of distinct DTOs would be 104 deep unbounded; the emitter
// stops descending at cost 64 and writes {} there. It reads the GENERATOR's file, because the CLI refuses a sidecar over 100 and so would hide an
// unbounded one behind an untyped build.
func TestCSharpSchemaStaysWithinTheDeployDepthLimit(t *testing.T) {
	fx := schemaFixture(t)
	if len(fx.raw) == 0 {
		t.Fatalf("the generator's obj/cleat-entry-schemas.json was not found on the host: the depth would be unmeasured")
	}
	// The known-positive: the measure itself reports a document that IS too deep.
	var deep strings.Builder
	for i := 0; i < 99; i++ {
		deep.WriteString(`{"properties":{"a":`)
	}
	deep.WriteString(`{}`)
	for i := 0; i < 99; i++ {
		deep.WriteString(`}}`)
	}
	if d := jsonDepth(t, []byte(deep.String())); d <= 100 {
		t.Fatalf("the depth measure reads a 99-level schema as %d, so it cannot see a too-deep document", d)
	}
	if d := jsonDepth(t, fx.raw); d > 100 {
		t.Errorf("the generator's schema document is %d deep, over the deploy's limit of 100", d)
	} else {
		t.Logf("the generator's file is %d deep (limit 100)", d)
	}
	var doc map[string]sidecarEntry
	if err := json.Unmarshal(fx.raw, &doc); err != nil {
		t.Fatal(err)
	}
	var cur any
	if err := json.Unmarshal(doc["deep_chain"].Params, &cur); err != nil {
		t.Fatal(err)
	}
	// D0 .. D32 are typed (cost 2k <= 64); D33 is {}.
	levels := 0
	for {
		m := cur.(map[string]any)
		props, _ := m["properties"].(map[string]any)
		next, ok := props["Next"]
		if !ok {
			break
		}
		levels++
		cur = next
		if mm, ok := cur.(map[string]any); ok && len(mm) == 0 {
			break
		}
	}
	if levels != 33 {
		t.Errorf("the chain is typed for %d Next levels before the bound, want 33", levels)
	}
	if m, ok := cur.(map[string]any); !ok || len(m) != 0 {
		t.Errorf("the schema past the bound is %v, want {}", cur)
	}
	if got, ok := fx.schemas(t)["deep_chain"]; !ok || len(got.Params) == 0 {
		t.Errorf("the CLI's sidecar has no deep_chain entry: a bounded schema must still ship")
	}
}

// ---- the decoder's agreement -------------------------------------------------------------------------------------

// withCleatEntryKey is engine/component_cgo.go's, which is unexported: the engine folds the entry name into an object input before the guest sees
// it. Text that is not JSON is returned unchanged by the engine; here such a case gets the key inserted textually, because the point of the
// case is what the DECODER makes of the text, and only an object can carry a key.
func withCleatEntryKey(input []byte, entry string) []byte {
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(input, &fields); err != nil {
		s := strings.TrimSpace(string(input))
		rest := strings.TrimPrefix(s, "{")
		sep := ","
		if strings.HasPrefix(strings.TrimSpace(rest), "}") {
			sep = ""
		}
		return []byte(`{"__cleat_entry__":` + quote(entry) + sep + rest)
	}
	fields["__cleat_entry__"] = json.RawMessage(quote(entry))
	out, _ := json.Marshal(fields)
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

type startPath struct {
	name string
	// raw is the start input the validator reads (input.Input); guest is what the worker hands the guest.
	build func(doc, entry string) (raw string, guest []byte, err error)
}

var startPaths = []startPath{
	// (a) the entry named by the start request: the worker merges __entry_point into the input (plugin.MergeEntryPoint), and validates the RAW input.
	{"a_merge_entry_point", func(doc, entry string) (string, []byte, error) {
		merged, err := plugin.MergeEntryPoint(json.RawMessage(doc), entry)
		if err != nil {
			return "", nil, err
		}
		return doc, withCleatEntryKey(merged, entry), nil
	}},
	// (b) the entry named inside the input itself, as the caller wrote it; the validator reads that same text.
	{"b_entry_point_in_input", func(doc, entry string) (string, []byte, error) {
		s := strings.TrimSpace(doc)
		if !strings.HasPrefix(s, "{") {
			return "", nil, fmt.Errorf("not an object")
		}
		rest := s[1:]
		sep := ","
		if strings.HasPrefix(strings.TrimSpace(rest), "}") {
			sep = ""
		}
		raw := `{"__entry_point":` + quote(entry) + sep + rest
		return raw, withCleatEntryKey([]byte(raw), entry), nil
	}},
}

type agreeCase struct {
	entry string
	doc   string
	// invalid marks text that is not JSON (a trailing comma, a comment). The worker refuses it before any guest runs, so path (a) cannot carry it;
	// path (b) inserts the key textually and the DECODER is asked anyway, because a reader option that accepted it would be a way for the schema
	// to refuse what the decoder takes.
	invalid bool
}

// kv builds an object document from alternating names and raw JSON values, the names mapped by n.
func kv(n func(string) string, pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, quote(n(pairs[i]))+":"+pairs[i+1])
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func personDocs(n func(string) string) []string {
	home := func(city string) string { return kv(n, "City", city) }
	d := []string{
		`{}`,
		kv(n, "Name", `"a"`, "Age", `3`, "Tags", `["x"]`, "Home", home(`"c"`), "Score", `1.5`, "Id", `"6f9619ff-8b86-d011-b42d-00c04fc964ff"`, "State", `1`, "Map", `{"k":1}`, "Raw", `{"a":[1]}`, "Node", `[1]`, "Obj", `"s"`, "Flag", `true`, "When", `"2020-01-01T00:00:00Z"`),
		kv(n, "Name", `5`), kv(n, "Name", `null`), kv(n, "Name", `[]`),
		kv(n, "Age", `"x"`), kv(n, "Age", `1.5`), kv(n, "Age", `"5"`), kv(n, "Age", `1.0`), kv(n, "Age", `1e2`), kv(n, "Age", `null`), kv(n, "Age", `99999999999`),
		kv(n, "Tags", `[1]`), kv(n, "Tags", `"x"`), kv(n, "Tags", `null`), kv(n, "Tags", `["a",null]`), kv(n, "Tags", `{}`),
		kv(n, "Home", `null`), kv(n, "Home", `{}`), kv(n, "Home", home(`5`)), kv(n, "Home", `[]`), kv(n, "Home", `"x"`),
		kv(n, "Score", `null`), kv(n, "Score", `"1"`), kv(n, "Score", `1`),
		kv(n, "Id", `"not a guid"`), kv(n, "Id", `5`), kv(n, "Id", `null`),
		kv(n, "State", `"Active"`), kv(n, "State", `0`), kv(n, "State", `5`), kv(n, "State", `1.5`), kv(n, "State", `"1"`),
		kv(n, "Map", `{"a":"x"}`), kv(n, "Map", `[]`), kv(n, "Map", `null`),
		kv(n, "Raw", `5`), kv(n, "Raw", `null`), kv(n, "Node", `{"a":1}`), kv(n, "Obj", `7`),
		kv(n, "Flag", `"true"`), kv(n, "Flag", `1`), kv(n, "Flag", `null`),
		kv(n, "When", `5`), kv(n, "When", `"yesterday"`),
		`{"zzz":1}`, `{"NAME":5}`, `{"name":5}`, `{"Name":5}`,
	}
	return d
}

func agreementCorpus() []agreeCase {
	var cs []agreeCase
	add := func(entry string, docs ...string) {
		for _, d := range docs {
			cs = append(cs, agreeCase{entry: entry, doc: d})
		}
	}
	add("dto_camel", personDocs(lowerFirst)...)
	add("dto_plain", personDocs(same)...)
	add("lenient", personDocs(same)...)
	// Trailing comma and comment: not JSON, so neither reader can accept them; a 70-deep array in a JsonElement member is past STJ's default
	// depth of 64 although the Lenient context says MaxDepth = 200: that option never reaches the text the guest is handed.
	for _, d := range []string{`{"Name":"a",}`, `{"Name":"a"/*c*/}`} {
		cs = append(cs, agreeCase{entry: "lenient", doc: d, invalid: true})
	}
	add("lenient", `{"Raw":`+strings.Repeat("[", 70)+strings.Repeat("]", 70)+`}`, `{"Raw":`+strings.Repeat("[", 60)+strings.Repeat("]", 60)+`}`)
	add("disallow", personDocs(same)[:3]...)
	add("w_conv_context", personDocs(same)...)
	for _, e := range []string{"o_snake", "o_insensitive", "o_web"} {
		add(e, personDocs(same)...)
		add(e, personDocs(lowerFirst)...)
		add(e, personDocs(strings.ToUpper)...)
	}
	add("camel_names", `{"urlValue":1}`, `{"urlValue":"x"}`, `{"URLValue":"x"}`, `{"x":"x"}`, `{"_Under":"x"}`, `{"éCole":"x"}`, `{"a1B":"x"}`, `{"ioStream":"x"}`, `{}`)
	add("string_rule", `{}`, `{"a":1}`, `{"a":"x"}`, `{"input":"Ada"}`)
	add("element", `{}`, `{"a":1}`)
	add("node", `{}`, `{"a":1}`)
	add("none", `{}`, `{"a":1}`)
	add("scalar_bool", `{}`, `{"v":true}`)
	add("scalar_int", `{}`, `{"v":1}`)
	add("scalar_long", `{}`, `{"v":1}`)
	add("scalar_double", `{}`, `{"v":1}`)
	add("probe_bool", `{"v":true}`, `{"v":"x"}`, `{"v":1}`, `{}`)
	add("probe_int", `{"v":1}`, `{"v":1.5}`, `{"v":"1"}`, `{"v":1e2}`, `{"v":99999999999}`, `{}`)
	add("probe_long", `{"v":1}`, `{"v":1.5}`, `{"v":99999999999}`, `{"v":"1"}`)
	add("probe_double", `{"v":1}`, `{"v":1.5}`, `{"v":"1"}`, `{"v":1e300}`)
	add("dto_property_name", `{"full_name":"a","n":1}`, `{"Name":5}`, `{"full_name":5}`, `{"n":"1"}`, `{"n":null}`, `{"Count":"x"}`, `{}`)
	add("dto_ignore", `{"Keep":"a"}`, `{"Skip":5}`, `{"Skip":"x"}`, `{"Maybe":5}`, `{"Maybe":"m"}`, `{"Extra":5}`, `{"zzz":1}`, `{"Keep":5}`, `{}`)
	add("dto_required", `{}`, `{"A":"a"}`, `{"A":"a","B":1}`, `{"B":1}`, `{"A":null,"B":1}`, `{"A":1,"B":1}`, `{"A":"a","B":"1"}`, `{"a":"a","B":1}`, `{"A":"a","B":1,"C":5}`, `{"A":"a","B":1,"C":null}`)
	add("dto_sets_required_members", `{}`, `{"B":1}`, `{"A":"a"}`, `{"B":"x"}`, `{"A":1,"B":1}`)
	add("getonly_unused_ctor", `{"Name":5,"Real":"x"}`, `{"Name":"a","Extra":"x","Real":"r"}`, `{"Real":5}`, `{}`)
	add("ctor_record", `{"Id":"a","Qty":1}`, `{}`, `{"Id":5}`, `{"Id":null,"Qty":1}`, `{"Qty":"x"}`, `{"Qty":null}`, `{"Qty":1.5}`, `{"id":5,"qty":"x"}`, `{"Zzz":1}`)
	add("ctor_record_struct", `{"X":1,"Label":"a"}`, `{}`, `{"X":"x"}`, `{"X":null}`, `{"Label":5}`, `{"Label":null}`, `{"x":"x"}`)
	add("ctor_only_class", `{"Name":"a","Count":1}`, `{}`, `{"Name":5}`, `{"Count":"x"}`, `{"Count":null}`, `{"Count":1.5}`, `{"name":5,"count":"x"}`)
	add("ctor_json_constructor", `{"Name":"a","Extra":1,"Free":"f"}`, `{}`, `{"Name":5}`, `{"Extra":"x"}`, `{"Extra":null}`, `{"Free":5}`, `{"name":5}`)
	add("ctor_record_camel", `{"id":"a","qty":1}`, `{}`, `{"id":5}`, `{"qty":"x"}`, `{"Id":5,"Qty":"x"}`, `{"qty":null}`)
	add("ctor_only_class_camel", `{"name":"a","count":1}`, `{}`, `{"name":5}`, `{"count":"x"}`, `{"Name":5,"Count":"x"}`)
	add("private_setter", `{"A":5,"B":5,"C":"x"}`, `{"A":"a"}`, `{"C":5}`, `{}`)
	add("struct_param_ctor", `{"V":1}`, `{"V":"x"}`, `{"Name":5,"V":1}`, `{}`, `{"V":null}`)
	add("new_hiding", `{"A":1,"B":2,"D":"x"}`, `{"A":"s"}`, `{"B":"x"}`, `{"D":5}`, `{}`)
	add("inheritance", `{"P":1,"Q":"x"}`, `{"P":"x"}`, `{"Q":5}`, `{}`)
	add("fields", `{"F":1,"P":"x","RO":5}`, `{"F":"x"}`, `{"P":5}`, `{"RO":"x"}`, `{}`)
	add("struct_root", `{"A":1,"B":"x"}`, `{"A":"x"}`, `{"B":5}`, `{}`, `{"A":null}`)
	add("nullable_struct_root", `{"A":1,"B":"x"}`, `{"A":"x"}`, `{"B":5}`, `{}`)
	add("jsonelement_member", `{"J":1,"N":[1]}`, `{"J":null,"N":null}`, `{}`, `{"J":"x","N":{"a":1}}`)
	add("dropped_names", `{"Keep":1}`, `{"Keep":"x"}`, `{"__cleat_entry__":5}`, `{"a\u0000b":1}`, `{}`)
	add("bcl", `{"V":"1.2.3"}`, `{"V":5}`, `{"V":"x"}`, `{"M":"AQID"}`, `{"M":[1,2]}`, `{"N":[1,2]}`, `{"N":"AQID"}`, `{"U":"1"}`, `{"U":5}`,
		`{"U":123456789012345678901234567890}`, `{"Ok":1}`, `{"Ok":"x"}`, `{}`)
	add("property_order", `{"A":1,"B":"x"}`, `{"A":"x"}`, `{"B":5}`, `{}`)
	add("recursive", `{"Name":"a","Next":{"Name":"b","Next":null},"Kids":[{"Name":"c"}]}`, `{"Next":{"Name":5}}`, `{"Kids":[5]}`, `{"Kids":{"a":1}}`, `{"Name":5}`, `{"Next":5}`, `{}`)
	add("dict_root", `{}`, `{"a":1}`, `{"a":"x"}`)
	add("w_member_converter", `{"X":"5","Y":1}`, `{"X":"a"}`, `{"Y":"5"}`, `{"X":5}`, `{}`)
	add("w_type_converter", `{}`, `{"A":1}`, `{"anything":[1]}`)
	add("w_polymorphic", `{"A":1}`, `{"$t":"d","A":1,"B":2}`, `{"A":"x"}`, `{"$t":"nope"}`)
	add("w_future", `{"A":1}`, `{"A":"x"}`, `{}`)
	add("w_undeclared", `{}`, `{"A":1}`)
	add("numstr", `{"Xs":["5"]}`, `{"Xs":[5]}`, `{"Xs":["x"]}`, `{"Arr":["5"]}`, `{"N":"5"}`, `{"N":null}`, `{"Es":["1"]}`, `{"Es":[1]}`, `{"Es":["A"]}`, `{"Plain":"5"}`, `{"Plain":5}`, `{"Plain":"x"}`, `{}`)
	add("web_nums", `{"Xs":["5"]}`, `{"xs":["5"]}`, `{"XS":["5"]}`, `{"xs":[5]}`, `{"n":"5"}`, `{"plain":"5"}`, `{"es":["A"]}`, `{"es":["1"]}`, `{}`)
	add("str_enum", `{"S":"Active"}`, `{"S":1}`, `{"S":"nope"}`, `{"L":["Active"]}`, `{"L":[0]}`, `{"L":[1.5]}`, `{"S":"1"}`, `{}`)
	add("o_ctor_type_mismatch", `{"age":"abc"}`, `{"age":5}`, `{"Age":5}`, `{"Other":"x"}`, `{}`)
	add("o_dup_name", `{"x":1}`, `{"x":"s"}`, `{}`)
	add("o_type_number_handling", `{"A":"5"}`, `{"A":5}`, `{"A":"x"}`)

	// A 50-level chain, valid and with the leaf (past the schema's typed region), a middle level (inside it) and a level beyond it wrongly typed.
	chain := func(wrongAt int, leaf string) string {
		d := `{"Leaf":` + leaf + `}` // D49
		for i := 48; i >= 0; i-- {   // D<i> = {"Next": D<i+1>}, or a value of the wrong type in place of D<i+1>
			if i+1 == wrongAt {
				d = `{"Next":5}`
			} else {
				d = `{"Next":` + d + `}`
			}
		}
		return d
	}
	add("deep_chain", chain(0, `"x"`), chain(0, `5`), chain(5, `"x"`), chain(40, `"x"`), `{}`, `{"Next":null}`)
	add("wide_dag", `{}`, `{"A":{"B":{"V":"x"}}}`, `{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"A":{"V":1}}}}}}}}}}}}}}`, `{"B":5}`)
	return cs
}

// permissiveAnyRefusal are the exception types a decoder refusal may carry. Anything else (a NullReferenceException, an IndexOutOfRange) is a bug in the
// guest, not a refusal, and is fatal rather than counted as "refused".
var decoderRefusals = []string{"JsonException", "JsonReaderException", "InvalidOperationException", "FormatException", "KeyNotFoundException", "ArgumentException"}

func isRefusal(v string) bool {
	for _, k := range decoderRefusals {
		if strings.HasPrefix(v, k) {
			return true
		}
	}
	return false
}

// probeVerdicts runs every case through the guest's real dispatch in ONE engine run and returns "ok" or the failure text per case.
func probeVerdicts(t *testing.T, wasm []byte, args []string) []string {
	t.Helper()
	type c struct {
		Args string `json:"args"`
	}
	cases := make([]c, len(args))
	for i, a := range args {
		cases[i] = c{a}
	}
	in, err := json.Marshal(map[string]any{"cases": cases})
	if err != nil {
		t.Fatal(err)
	}
	res := runComponentEntry(t, wasm, "probe_decode", entryRun{Input: string(in), WorkflowID: "wf-schema-probe-" + fmt.Sprint(len(args))})
	if res.Err != nil {
		t.Fatalf("probe_decode failed: %v", res.Err)
	}
	var out []string
	if err := json.Unmarshal([]byte(res.Result), &out); err != nil || len(out) != len(args) {
		t.Fatalf("probe_decode returned %d verdicts for %d cases (%v): %.300s", len(out), len(args), err, res.Result)
	}
	return out
}

func TestCSharpSchemaDecoderAgreement(t *testing.T) {
	fx := schemaFixture(t)
	schemas := fx.schemas(t)
	corpus := agreementCorpus()

	t.Run("batch", func(t *testing.T) {
		teeth := map[string]int{}
		for _, p := range startPaths {
			var cases []agreeCase
			var raws []string
			var guests []string
			for _, c := range corpus {
				if c.invalid && p.name != "b_entry_point_in_input" {
					continue
				}
				raw, guest, err := p.build(c.doc, c.entry)
				if err != nil {
					t.Fatalf("%s: %s %s: a corpus document must be an object so both paths can name the entry: %v", p.name, c.entry, c.doc, err)
				}
				cases = append(cases, c)
				raws = append(raws, raw)
				guests = append(guests, string(guest))
			}
			verdicts := probeVerdicts(t, fx.wasm, guests)
			accepted, refused, schemaRefused := 0, 0, 0
			for i, c := range cases {
				params := schemas[c.entry].Params
				if len(params) == 0 {
					t.Fatalf("no schema for corpus entry %q", c.entry)
				}
				v := verdicts[i]
				v2, schemaErr := jsonschema.Validate(params, json.RawMessage(raws[i]))
				if schemaErr != nil {
					t.Fatalf("%s %s: the worker cannot read the schema it was given: %v", p.name, c.entry, schemaErr)
				}
				switch {
				case v == "ok":
					accepted++
				case isRefusal(v):
					refused++
				default:
					t.Errorf("%s %s %s: the decoder answered %q, which is neither success nor a refusal: a guest defect", p.name, c.entry, c.doc, v)
					continue
				}
				if v2 != nil {
					schemaRefused++
					teeth[c.entry]++
				}
				// THE DIRECTION RULE.
				if v2 != nil && v == "ok" {
					t.Errorf("%s %s: the schema REFUSES an input the decoder ACCEPTS.\n  document: %s\n  schema:   %s\n  refusal:  %s", p.name, c.entry, raws[i], params, v2)
				}
			}
			t.Logf("%s: %d cases; decoder accepted %d, refused %d; the schema refused %d (all of them refused by the decoder too)", p.name, len(cases), accepted, refused, schemaRefused)
		}
		// The agreement is vacuous for an entry whose schema never refuses anything, so the typed entries must show a refusal.
		for _, e := range []string{"dto_camel", "dto_plain", "dto_required", "dto_property_name", "struct_root", "scalar_int", "recursive", "new_hiding", "inheritance", "bcl", "ctor_record", "ctor_record_struct", "ctor_only_class", "ctor_json_constructor", "ctor_record_camel", "ctor_only_class_camel"} {
			if teeth[e] == 0 {
				t.Errorf("the schema of %q refused no corpus document: the agreement for it measured nothing", e)
			}
		}
	})

	t.Run("camel_names", func(t *testing.T) {
		names := []string{"URLValue", "IOStream", "X", "_Under", "ÉCole", "A1B", "Name", "ID", "AB", "aB", "Ab c", ""}
		in, _ := json.Marshal(map[string]any{"names": names})
		res := runComponentEntry(t, fx.wasm, "probe_camel", entryRun{Input: string(in), WorkflowID: "wf-camel"})
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		var stj []string
		if err := json.Unmarshal([]byte(res.Result), &stj); err != nil || len(stj) != len(names) {
			t.Fatalf("probe_camel: %v: %s", err, res.Result)
		}
		// The emitter's own output for the six CLR names it was built with, against STJ's conversion of the same six.
		var sch struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(fx.params(t, "camel_names"), &sch); err != nil {
			t.Fatal(err)
		}
		for i, n := range names[:6] {
			if _, ok := sch.Properties[stj[i]]; !ok {
				t.Errorf("STJ camel-cases %q to %q but the emitter wrote %v", n, stj[i], keysOf(sch.Properties))
			}
		}
		if len(sch.Properties) != 6 {
			t.Errorf("the emitter wrote %d properties, want 6: %v", len(sch.Properties), keysOf(sch.Properties))
		}
	})

	t.Run("dropped_surrogate_is_outside_the_corpus", func(t *testing.T) {
		// The context for the lone-surrogate name throws on first use, so the decoder accepts NOTHING for that entry and the direction rule cannot be
		// broken by it. Recorded as a row so that, if System.Text.Json starts to accept the name, this goes red and the entry joins the corpus.
		_, guest, _ := startPaths[0].build(`{"Keep":1}`, "dropped_surrogate")
		if v := probeVerdicts(t, fx.wasm, []string{string(guest)})[0]; !strings.HasPrefix(v, "TypeInitializationException") {
			t.Errorf("the decoder answered %q for dropped_surrogate; it used to fail at context initialisation, so the entry now needs corpus rows", v)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		// A root that is not an object cannot start a workflow with several entries: path (a) refuses it (MergeEntryPoint) and path (b) has no
		// object to hold the key. That is a statement about the START ROUTE, so a schema for such an entry is never in the way.
		for _, doc := range []string{`null`, `5`, `"s"`, `[1]`, `true`} {
			if _, err := plugin.MergeEntryPoint(json.RawMessage(doc), "w_bytes"); err == nil {
				t.Errorf("MergeEntryPoint accepted %s: a non-object input can reach a multi-entry guest, so the scalar-root rows are no longer unreachable", doc)
			}
		}
	})

	t.Run("string_rule", func(t *testing.T) {
		// A string input is read as the raw text of ANY JSON value, so the schema must not say {"type":"string"}.
		if s := strings.TrimSpace(string(fx.params(t, "string_rule"))); s != "{}" {
			t.Fatalf("the string entry's params is %s, want {}", s)
		}
		raw, guest, _ := startPaths[0].build(`{"a":[1,2]}`, "string_rule")
		if v := probeVerdicts(t, fx.wasm, []string{string(guest)})[0]; v != "ok" {
			t.Fatalf("the decoder refused an object for a string entry: %s", v)
		}
		if viol, err := jsonschema.Validate(fx.params(t, "string_rule"), json.RawMessage(raw)); err != nil || viol != nil {
			t.Errorf("the schema refuses the object the decoder accepts: %v %v", viol, err)
		}
	})

	t.Run("disallow", func(t *testing.T) {
		// JsonUnmappedMemberHandling.Disallow refuses the __entry_point key the start route adds, and the schema does not (it never refuses an extra
		// key), so a VALID input is accepted by the schema and refused by the decoder naming __entry_point: the schema is looser, never stricter.
		doc := `{"Name":"a","Age":1}`
		for _, p := range startPaths {
			raw, guest, err := p.build(doc, "disallow")
			if err != nil {
				t.Fatal(err)
			}
			if viol, err := jsonschema.Validate(fx.params(t, "disallow"), json.RawMessage(raw)); err != nil || viol != nil {
				t.Errorf("%s: the schema refuses a valid input: %v %v", p.name, viol, err)
			}
			v := probeVerdicts(t, fx.wasm, []string{string(guest)})[0]
			if !isRefusal(v) || !strings.Contains(v, "__entry_point") {
				t.Errorf("%s: the decoder answered %q, want a refusal naming __entry_point", p.name, v)
			}
		}
	})

	t.Run("validator_limit", func(t *testing.T) {
		// A KNOWN divergence in the worker's validator, not in the emitter: Validate unmarshals the instance into Go values first, which refuses a
		// number no float64 holds (1e400), while a JsonElement member keeps its text. Recorded by name so the agreement loop excludes it for a
		// stated reason; if the validator stops refusing it, this row says to delete it.
		doc := `{"J":1e400}`
		raw, guest, _ := startPaths[1].build(doc, "jsonelement_member")
		viol, _ := jsonschema.Validate(fx.params(t, "jsonelement_member"), json.RawMessage(raw))
		v := probeVerdicts(t, fx.wasm, []string{string(guest)})[0]
		if viol == nil || v != "ok" {
			t.Errorf("the validator limit no longer reproduces (validator refusal=%v, decoder=%q): remove this row", viol, v)
		}
	})

	t.Run("e2e_equivalence", func(t *testing.T) {
		// The batch runs the generated dispatch NESTED inside one entry. These cells run the same documents as a start the real engine dispatches,
		// and the outcome must equal the batch's: if it does not, the probe is measuring something other than what the worker will do.
		cells := []struct {
			entry, doc string
			wantOK     bool
		}{
			{"string_rule", `{"a":[1]}`, true},
			{"disallow", `{"Name":"a"}`, false},
			{"numstr", `{"Plain":"5"}`, true},
			{"numstr", `{"Plain":"x"}`, false},
			{"bcl", `{"V":"1.2.3"}`, true},
			{"dto_camel", `{"name":"a","age":3}`, true},
			{"dto_camel", `{"age":"x"}`, false},
			{"dto_required", `{"B":1}`, false},
		}
		var guests []string
		for _, c := range cells {
			_, g, err := startPaths[1].build(c.doc, c.entry)
			if err != nil {
				t.Fatal(err)
			}
			guests = append(guests, string(g))
		}
		batch := probeVerdicts(t, fx.wasm, guests)
		for i, c := range cells {
			// The engine adds __cleat_entry__ itself, and the start input already carries __entry_point (path b).
			raw, _, _ := startPaths[1].build(c.doc, c.entry)
			res := runComponentEntry(t, fx.wasm, c.entry, entryRun{Input: raw, WorkflowID: fmt.Sprintf("wf-e2e-%d", i)})
			if got := res.Err == nil; got != c.wantOK {
				t.Errorf("%s %s: the real dispatch ok=%v (%v), want %v", c.entry, c.doc, got, res.Err, c.wantOK)
			}
			if (batch[i] == "ok") != (res.Err == nil) {
				t.Errorf("%s %s: the batch says %q and the real dispatch says err=%v: the probe has drifted from the dispatch", c.entry, c.doc, batch[i], res.Err)
			}
		}
	})
}

func keysOf(m map[string]json.RawMessage) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	sort.Strings(k)
	return k
}
