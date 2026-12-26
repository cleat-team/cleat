package wasm

import (
	"encoding/binary"
	"os"
	"slices"
	"strings"
	"testing"
)

func componentBinary(sections ...[]byte) []byte {
	b := []byte("\x00asm\x0d\x00\x01\x00")
	for _, section := range sections {
		b = append(b, section[0])
		b = binary.AppendUvarint(b, uint64(len(section)-1))
		b = append(b, section[1:]...)
	}
	return b
}

func TestStrictComponentImportListReadsTheRealFixture(t *testing.T) {
	b, err := os.ReadFile(componentArtifact)
	if err != nil {
		t.Fatal(err)
	}
	imports, err := StrictComponentImportList(b)
	if err != nil {
		t.Fatal(err)
	}
	cleat, wasi := 0, 0
	byModule := make(map[string][]string)
	for _, imp := range imports {
		if imp.Sort != "instance" {
			t.Fatalf("unexpected import %+v", imp)
		}
		switch {
		case strings.HasPrefix(imp.Module, "cleat:host-calls/"):
			cleat++
		case strings.HasPrefix(imp.Module, "wasi:"):
			wasi++
		default:
			t.Fatalf("unexpected import %+v", imp)
		}
		byModule[imp.Module] = imp.Functions
	}
	if cleat != 18 || wasi != 27 {
		t.Errorf("got %d Cleat and %d WASI imports, want 18 and 27", cleat, wasi)
	}
	want := []string{"durable-call", "durable-call-retry", "durable-call-heartbeat"}
	if got := byModule["cleat:host-calls/durable-call"]; !slices.Equal(got, want) {
		t.Errorf("durable-call functions = %q, want %q", got, want)
	}
	// This fixture was built from an older WIT. A rebuild should revisit both assertions.
	if _, ok := byModule["cleat:host-calls/durable-stream-state"]; !ok {
		t.Error("fixture lost its durable-stream-state import")
	}
	if _, ok := byModule["cleat:host-calls/durable-cron"]; ok {
		t.Error("fixture gained a durable-cron import")
	}
}

func TestStrictComponentImportListRefusals(t *testing.T) {
	for _, tt := range []struct {
		name string
		b    []byte
		want string
	}{
		{"core header", []byte("\x00asm\x01\x00\x00\x00"), "expected a component header"},
		{"section size", append(componentBinary(), 10, 0x80), "section 10 size did not decode"},
		{"section overrun", append(componentBinary(), 10, 2, 1), "section 10 declares 2 bytes"},
		{"import count", componentBinary([]byte{10, 0x80}), "import count did not decode"},
		{"missing import", componentBinary([]byte{10, 1}), "ends before import 1 of 1"},
		{"trailing bytes", componentBinary([]byte{10, 0, 0}), "import section has 1 trailing bytes"},
		{"deftype", componentBinary([]byte{7, 1, 0x5a}), "unsupported component deftype tag 0x5a"},
		{"nameattributes", componentBinary([]byte{10, 1, 3}), "unknown component nameattributes tag 0x03"},
		{"attribute", componentBinary([]byte{10, 1, 2, 1, 'x', 1, 3}), "unknown component attribute tag 0x03"},
		{"UTF-8 name", componentBinary([]byte{10, 1, 0, 1, 0xff, 1, 0}), "externname did not decode as a UTF-8 name"},
		{"externtype", componentBinary([]byte{10, 1, 0, 1, 'x', 6}), "unknown component externtype tag 0x06"},
		{"index", componentBinary([]byte{10, 1, 0, 1, 'x', 5, 0}), "type index 0 is out of range"},
		{"value type index", componentBinary([]byte{7, 1, 0x7f}, []byte{10, 1, 0, 1, 'x', 5, 0}), "which is a value type, not an instance type"},
		{"opaque alias", componentBinary([]byte{6, 1, 3, 0, 0, 1, 't'}, []byte{10, 1, 0, 1, 'x', 5, 0}), "which is a type alias, not an instance type"},
		{"core type", componentBinary([]byte{7, 1, 0x42, 1, 0}), "a core type declaration inside an instance or component type"},
		{"core type in component", componentBinary([]byte{7, 1, 0x41, 1, 0}), "a core type declaration inside an instance or component type"},
		{"core function export", componentBinary([]byte{7, 1, 0x42, 1, 4, 0, 1, 'x', 0, 0}), "invalid core externtype sort (core module)"},
		{"resource reference", componentBinary([]byte{7, 1, 0x3f, 0x63}), "resourcetype of a core reference type is not read"},
		{"value type overflow", componentBinary([]byte{7, 1, 0x70, 0x80, 0x80, 0x80, 0x80, 0x10}), "component value type did not decode"},
		{"option flag", componentBinary([]byte{7, 1, 0x65, 2}), "unknown value type presence byte"},
		{"nested type depth", componentBinary(append([]byte{7, 1}, append(slices.Repeat([]byte{0x42, 1, 1}, maxComponentTypeDepth), 0x7f)...)), "component type reaches nesting limit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			imports, err := StrictComponentImportList(tt.b)
			if imports != nil || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("imports = %v, error = %v, want refusal containing %q", imports, err, tt.want)
			}
		})
	}
}

func TestStrictComponentImportListDecodesTypePayloadsAndTracksIndices(t *testing.T) {
	// Payloads follow the component binary explainer. Later sections check
	// that decoding the payloads leaves both the cursor and indices aligned.
	types := [][]byte{
		{0x72, 1, 1, 'x', 0x7f}, {0x71, 1, 1, 'x', 1, 0x7f, 0},
		{0x70, 0x7f}, {0x67, 0x7f, 2}, {0x6f, 1, 0x7f},
		{0x6e, 1, 1, 'x'}, {0x6d, 1, 1, 'x'}, {0x6b, 0x7f},
		{0x6a, 0, 1, 0x7f}, {0x69, 0x40}, {0x68, 0}, {0x66, 1, 0x7f},
		{0x65, 0}, {0x63, 0x7f, 0x73}, {0x62, 1, 1, 'x', 0x7f},
		{0x40, 1, 1, 'x', 0x7f, 0, 0x7f}, {0x43, 0, 1, 0},
		{0x41, 1, 3, 0, 1, 'i', 3, 1}, {0x3f, 0x7f, 1, 0},
		{0x42, 3, 1, 0x40, 0, 1, 0, 2, 3, 2, 1, 0, 4, 0, 1, 'f', 1, 0},
	}
	section := []byte{7, byte(len(types))}
	for _, ty := range types {
		section = append(section, ty...)
	}
	b := componentBinary(section,
		[]byte{6, 1, 3, 0, 0, 1, 't'},      // opaque alias at 20
		[]byte{10, 1, 0, 1, 't', 3, 1},     // fresh resource type at 21
		[]byte{11, 1, 0, 1, 'e', 3, 19, 0}, // type export at 22
		[]byte{10, 1, 2, 1, 'i', 3, 0, 1, 'a', 1, 1, 'b', 2, 1, 'c', 5, 22},
		[]byte{10, 1, 1, 1, 'm', 0, 0x11, 0},
	)
	imports, err := StrictComponentImportList(b)
	if err != nil {
		t.Fatal(err)
	}
	if len(imports) != 3 || imports[0].Sort != "type" ||
		imports[1].Module != "i" || imports[1].Sort != "instance" || !slices.Equal(imports[1].Functions, []string{"f"}) ||
		imports[2].Sort != "core-module" {
		t.Fatalf("unexpected imports %+v", imports)
	}
}
