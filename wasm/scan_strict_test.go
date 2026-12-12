package wasm

import (
	"os"
	"strings"
	"testing"
)

// The module builder. It is itself checked by the round-trip test below: a
// broken builder would make every expectation here pass vacuously.
func strictTestLEB(n uint32) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func strictTestName(s string) []byte {
	return append(strictTestLEB(uint32(len(s))), []byte(s)...)
}

func strictTestSection(id byte, content []byte) []byte {
	return append(append([]byte{id}, strictTestLEB(uint32(len(content)))...), content...)
}

func strictTestHeader() []byte {
	return []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
}

func strictTestFuncImport(module, name string) []byte {
	out := strictTestName(module)
	out = append(out, strictTestName(name)...)
	out = append(out, 0x00)                 // kind: function
	return append(out, strictTestLEB(0)...) // type index 0
}

func strictTestModule(entries ...[]byte) []byte {
	content := strictTestLEB(uint32(len(entries)))
	for _, e := range entries {
		content = append(content, e...)
	}
	return append(strictTestHeader(), strictTestSection(2, content)...)
}

// strictTestHex decodes a hex string, so a case can carry the exact bytes a
// toolchain emitted rather than this file's idea of the encoding.
func strictTestHex(t *testing.T, s string) []byte {
	t.Helper()
	const digits = "0123456789abcdef"
	s = strings.ReplaceAll(s, " ", "")
	if len(s)%2 != 0 {
		t.Fatalf("strictTestHex: %q has an odd number of hex digits after the spaces are stripped", s)
	}
	out := make([]byte, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		hi := strings.IndexByte(digits, s[i])
		lo := strings.IndexByte(digits, s[i+1])
		if hi < 0 || lo < 0 {
			t.Fatalf("strictTestHex: %q is not hex", s)
		}
		out = append(out, byte(hi<<4|lo))
	}
	return out
}

// strictTestTableImport builds one table import. A table's descriptor is
// `reftype limits`: the element reference type comes first (0x70 funcref,
// 0x6f externref), then the limits. bounds holds the minimum, and the maximum
// too when flags is 0x01. The bounds count is checked against flags so a
// future fixture whose count disagrees fails here, naming the helper, rather
// than as a section-size or trailing-byte error naming the case's subject.
func strictTestTableImport(t *testing.T, module, name string, reftype, flags byte, bounds ...uint32) []byte {
	t.Helper()
	if flags == 0x00 && len(bounds) != 1 || flags == 0x01 && len(bounds) != 2 {
		t.Fatalf("strictTestTableImport: flags 0x%02x with %d bounds; want 1 bound for flags 0x00 and 2 for flags 0x01", flags, len(bounds))
	}
	out := strictTestName(module)
	out = append(out, strictTestName(name)...)
	out = append(out, 0x01, reftype, flags)
	for _, v := range bounds {
		out = append(out, strictTestLEB(v)...)
	}
	return out
}

// strictTestMemoryImport builds one memory import. A memory's descriptor is
// bare limits: a flags byte first (0x00 minimum, 0x01 minimum and maximum),
// then the bounds. bounds holds the minimum, and the maximum too when flags
// is 0x01. The bounds count is checked against flags as in strictTestTableImport.
func strictTestMemoryImport(t *testing.T, module, name string, flags byte, bounds ...uint32) []byte {
	t.Helper()
	if flags == 0x00 && len(bounds) != 1 || flags == 0x01 && len(bounds) != 2 {
		t.Fatalf("strictTestMemoryImport: flags 0x%02x with %d bounds; want 1 bound for flags 0x00 and 2 for flags 0x01", flags, len(bounds))
	}
	out := strictTestName(module)
	out = append(out, strictTestName(name)...)
	out = append(out, 0x02, flags)
	for _, v := range bounds {
		out = append(out, strictTestLEB(v)...)
	}
	return out
}

func TestStrictImportListReadsEveryEntry(t *testing.T) {
	b := strictTestModule(
		strictTestFuncImport("env", "cleat_sleep"),
		strictTestFuncImport("wasi_snapshot_preview1", "fd_write"),
	)
	got, err := StrictImportList(b)
	if err != nil {
		t.Fatalf("StrictImportList: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d imports, want 2: %+v", len(got), got)
	}
	if got[0].Module != "env" || got[0].Name != "cleat_sleep" || got[0].Kind != 0 {
		t.Errorf("import 0 = %+v, want {env cleat_sleep 0}", got[0])
	}
	if got[1].Module != "wasi_snapshot_preview1" || got[1].Name != "fd_write" || got[1].Kind != 0 {
		t.Errorf("import 1 = %+v, want {wasi_snapshot_preview1 fd_write 0}", got[1])
	}
	// The helper's own control: the tolerant scanner must agree on a valid module.
	tolerant, err := ScanWasmImports(b)
	if err != nil || len(tolerant) != len(got) {
		t.Errorf("ScanWasmImports(b) = %d imports, %v; StrictImportList = %d: the test builder and the tolerant reader disagree on a valid module",
			len(tolerant), err, len(got))
	}
}

func TestStrictImportListEmptyAndAbsentImportSections(t *testing.T) {
	t.Run("import section present, count 0", func(t *testing.T) {
		got, err := StrictImportList(strictTestModule())
		if err != nil {
			t.Fatalf("StrictImportList: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("got %d imports, want 0", len(got))
		}
	})
	t.Run("no sections at all", func(t *testing.T) {
		got, err := StrictImportList(strictTestHeader())
		if err != nil {
			t.Fatalf("StrictImportList: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("got %d imports, want 0", len(got))
		}
	})
}

// The known-positive: this is the input ScanWasmImports reports as "requires
// nothing". The assertion on the tolerant reader is the control -- it shows the
// strict reader is not simply stricter about everything, it is stricter about
// exactly the input that produces a false empty set.
func TestStrictImportListRefusesASectionThatOverrunsTheFile(t *testing.T) {
	b := append(strictTestHeader(), 0x02) // section id 2 ...
	b = append(b, 0xc8, 0x01)             // ... declaring 200 bytes, with the file ending here

	if got, err := ScanWasmImports(b); err != nil || len(got) != 0 {
		t.Fatalf("the tolerant reader changed behaviour: ScanWasmImports = %d imports, %v; "+
			"this test's point is that it returns (0, nil) on this input", len(got), err)
	}

	got, err := StrictImportList(b)
	if err == nil {
		t.Fatalf("StrictImportList accepted a truncated import section and returned %d imports; want an error", len(got))
	}
	if !strings.Contains(err.Error(), "declares 200 bytes") {
		t.Errorf("error %q does not name the overrun", err)
	}
}

// Baseline row 4: an import-count LEB that does not decode. ScanWasmImports
// returns (nil, nil) here -- the silent case this reader exists for.
func TestStrictImportListRefusesAnUndecodableImportCount(t *testing.T) {
	b := append(strictTestHeader(), 0x02, 0x01, 0xff) // id 2, size 1, content 0xff

	if got, err := ScanWasmImports(b); err != nil || len(got) != 0 {
		t.Fatalf("the tolerant reader changed behaviour: ScanWasmImports = %d imports, %v; "+
			"this test's point is that it returns (0, nil) on this input", len(got), err)
	}

	got, err := StrictImportList(b)
	if err == nil {
		t.Fatalf("StrictImportList accepted an undecodable import count and returned %d imports; want an error", len(got))
	}
	if !strings.Contains(err.Error(), "count did not decode") {
		t.Errorf("error %q does not name the undecodable count", err)
	}
}

// The strict decoder rejects a u32 LEB whose fifth byte carries bits above
// bit 31. The tolerant decoder accepts the same bytes and truncates, which is
// what makes it a false-green source. The rows below are paired with the value
// they must return so a decoder that rejects everything fails too.
func TestStrictReadLEB128U32RejectsOverflow(t *testing.T) {
	tests := []struct {
		name     string
		input    []byte
		wantVal  uint32
		wantRead int
	}{
		{"zero", []byte{0x00}, 0, 1},
		{"max uint32 (fifth byte 0x0f)", []byte{0xff, 0xff, 0xff, 0xff, 0x0f}, 0xFFFFFFFF, 5},
		{"five bytes, high bits clear, value 0", []byte{0x80, 0x80, 0x80, 0x80, 0x00}, 0, 5},
		{"fifth byte 0x10 overflows", []byte{0x80, 0x80, 0x80, 0x80, 0x10}, 0, 0},
		{"fifth byte 0x7f overflows", []byte{0xff, 0xff, 0xff, 0xff, 0x7f}, 0, 0},
		{"fifth byte keeps the continuation bit", []byte{0xff, 0xff, 0xff, 0xff, 0x8f}, 0, 0},
		{"six bytes", []byte{0x80, 0x80, 0x80, 0x80, 0x80, 0x00}, 0, 0},
		{"truncated", []byte{0x80}, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotVal, gotRead := readLEB128U32Strict(tt.input)
			if gotVal != tt.wantVal || gotRead != tt.wantRead {
				t.Errorf("readLEB128U32Strict(% x) = (%d, %d), want (%d, %d)",
					tt.input, gotVal, gotRead, tt.wantVal, tt.wantRead)
			}
		})
	}
}

// The known-positive: an import count of `80 80 80 80 10`. The tolerant reader
// truncates it to zero and reports the module as requiring nothing; the strict
// reader must refuse it. The tolerant assertion is the control that separates
// "strict about overflow" from "strict about everything".
func TestStrictImportListRefusesAnOverflowingImportCount(t *testing.T) {
	// header, section id 2, size 5, count LEB 80 80 80 80 10
	b := append(strictTestHeader(), 0x02, 0x05, 0x80, 0x80, 0x80, 0x80, 0x10)

	if got, err := ScanWasmImports(b); err != nil || len(got) != 0 {
		t.Fatalf("the tolerant reader changed behaviour: ScanWasmImports = %d imports, %v; "+
			"this test's point is that it reports a false empty set on this input", len(got), err)
	}

	got, err := StrictImportList(b)
	if err == nil {
		t.Fatalf("StrictImportList accepted an overflowing import count and returned %d imports; want an error", len(got))
	}
	if !strings.Contains(err.Error(), "count did not decode") {
		t.Errorf("error %q does not name the undecodable count", err)
	}
}

func TestStrictImportListRefusesATruncatedEntry(t *testing.T) {
	// Count 1, then a module name that claims 4 bytes and supplies 2.
	content := []byte{0x01, 0x04, 'a', 'b'}
	b := append(strictTestHeader(), strictTestSection(2, content)...)

	got, err := StrictImportList(b)
	if err == nil {
		t.Fatalf("StrictImportList accepted a truncated entry and returned %d imports; want an error", len(got))
	}
	if !strings.Contains(err.Error(), "import 0 of 1") {
		t.Errorf("error %q does not name the import index", err)
	}
}

func TestStrictImportListReadsTheJavaFixture(t *testing.T) {
	b, err := os.ReadFile("../tests/plugin-harness/testdata/javaworkflow/prebuilt/workflow.wasm")
	if err != nil {
		t.Fatalf("read the tracked Java fixture: %v", err)
	}
	got, err := StrictImportList(b)
	if err != nil {
		t.Fatalf("StrictImportList: %v", err)
	}
	if len(got) != 7 {
		t.Fatalf("got %d imports, want 7: %+v", len(got), got)
	}
	var plugin, teavm int
	for _, imp := range got {
		switch {
		case imp.Module == "env" && strings.HasPrefix(imp.Name, "plugin_"):
			plugin++
		case imp.Module == "teavm":
			teavm++
		}
	}
	if plugin != 2 || teavm != 5 {
		t.Errorf("got %d env.plugin_* and %d teavm.* imports, want 2 and 5: %+v", plugin, teavm, got)
	}
}

// A table import is `reftype limits`, not a memory's bare limits. cleat#4973:
// this reader took the reference type for the limits flags, so it read the real
// limits as trailing bytes and refused every legal module that imports a table.
//
// The first two cases are the bytes `wasm-tools parse` emits (1.261.0), because
// the builder above is only as right as the person who wrote it:
//
//	(module (import "env" "tbl" (table 1 funcref)))       -> 70 00 01
//	(module (import "env" "tbl" (table 1 16 externref)))  -> 6f 01 01 10
func TestStrictImportListReadsATableImport(t *testing.T) {
	cases := []struct {
		name string
		b    []byte
	}{
		{"wasm-tools funcref, minimum 1", strictTestHex(t,
			"0061736d01000000 020d 01 03656e76 0374626c 01 70 00 01")},
		{"wasm-tools externref, minimum 1 maximum 16", strictTestHex(t,
			"0061736d01000000 020e 01 03656e76 0374626c 01 6f 01 01 10")},
		// A minimum of zero is a table with no slots: the limits still have to
		// be read, and the first bug report's shape is a minimum of one.
		{"funcref, minimum 0", strictTestModule(strictTestTableImport(t, "env", "tbl", 0x70, 0x00, 0))},
		{"externref, minimum and maximum", strictTestModule(strictTestTableImport(t, "env", "tbl", 0x6f, 0x01, 1, 16))},
		// A maximum that needs two LEB bytes, so a decoder that reads only the
		// first is visible.
		{"funcref, two-byte maximum", strictTestModule(strictTestTableImport(t, "env", "tbl", 0x70, 0x01, 1, 200))},
		// The import section followed by another section: the reading has to end
		// exactly at this section's end and not run into the next one.
		{"import section followed by a type section", append(
			strictTestModule(strictTestTableImport(t, "env", "tbl", 0x70, 0x00, 1)),
			strictTestSection(1, []byte{0x01, 0x60, 0x00, 0x00})...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StrictImportList(tc.b)
			if err != nil {
				t.Fatalf("StrictImportList: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("got %d imports, want 1: %+v", len(got), got)
			}
			if got[0].Kind != 1 || got[0].Module != "env" || got[0].Name != "tbl" {
				t.Errorf("import = %+v, want {env tbl 1}", got[0])
			}
		})
	}
}

// A table beside a function import, so a byte count that happens to line up on
// a single-import module cannot pass. The second order is the one that fails
// worst without the fix: the misread table entry desynchronises the section, and
// the error names the FUNCTION import that follows it.
//
// There is no ScanWasmImports assertion here, and the absence is deliberate. The
// tests above pair a strict refusal with a tolerant success because there the
// tolerant reader is a known-positive. A table import is not one: ScanWasmImports
// reads these same bytes without an error under either encoding (measured), so
// asserting that it agrees would pass for a wrong reason.
func TestStrictImportListReadsATableBesideAFunctionImport(t *testing.T) {
	cases := []struct {
		name  string
		entry []byte
		want  []ScannedImport
	}{
		{
			"function then table",
			strictTestModule(
				strictTestFuncImport("env", "cleat_sleep"),
				strictTestTableImport(t, "env", "__indirect_function_table", 0x70, 0x00, 1),
			),
			[]ScannedImport{{"env", "cleat_sleep", 0}, {"env", "__indirect_function_table", 1}},
		},
		{
			"table then function",
			strictTestModule(
				strictTestTableImport(t, "env", "tbl", 0x6f, 0x01, 2, 4),
				strictTestFuncImport("wasi_snapshot_preview1", "fd_write"),
			),
			[]ScannedImport{{"env", "tbl", 1}, {"wasi_snapshot_preview1", "fd_write", 0}},
		},
		{
			"wasm-tools function then table",
			strictTestHex(t,
				"0061736d01000000 010401600000 0215 02 03656e76 0166 00 00 03656e76 0374626c 01 70 00 01"),
			[]ScannedImport{{"env", "f", 0}, {"env", "tbl", 1}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StrictImportList(tc.entry)
			if err != nil {
				t.Fatalf("StrictImportList: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d imports, want %d: %+v", len(got), len(tc.want), tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("import %d = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// The strict refusals. Each asserts the SENTENCE, not only that an error came
// back: at 49e2e0a5 every case below except "no minimum" also errored, with
// "the import section has N trailing bytes", so a status-only assertion would
// have been satisfied by the defect itself. "No minimum" is the exception and
// the sharpest case here: the misread consumed exactly those bytes, so a
// truncated table descriptor was ACCEPTED as a valid import.
//
// The 0x6e case is real wasm-tools output for `(table 1 anyref)`. The 0x02,
// 0x03, 0x04 and 0x05 cases are constructed: wasm-tools 1.261.0 cannot emit a
// shared table, and the spec's limits production has 0x00/0x01 (i32) and
// 0x04/0x05 (i64) only. They are refused by name either way, which is the
// property being pinned.
func TestStrictImportListRefusesATableShapeItDoesNotModel(t *testing.T) {
	names := func(tail ...byte) []byte {
		out := append(strictTestName("env"), strictTestName("tbl")...)
		return append(out, append([]byte{0x01}, tail...)...)
	}
	cases := []struct {
		name string
		b    []byte
		want string
	}{
		// The whole module, not a descriptor: wasm-tools' own bytes for
		// (module (import "env" "tbl" (table 1 anyref))).
		{"anyref reference type", strictTestHex(t,
			"0061736d01000000 020d 01 03656e76 0374626c 01 6e 00 01"),
			"table reference type 0x6e"},
		{"shared limits flag 0x02", strictTestModule(names(0x70, 0x02, 0x01)), "table limits flag 0x02"},
		{"shared limits flag 0x03", strictTestModule(names(0x70, 0x03, 0x01, 0x02)), "table limits flag 0x03"},
		{"i64 limits flag 0x04", strictTestModule(names(0x70, 0x04, 0x01)), "table limits flag 0x04"},
		{"i64 limits flag 0x05", strictTestModule(names(0x70, 0x05, 0x01, 0x02)), "table limits flag 0x05"},
		{"no reference type", strictTestModule(names()), "no table reference type"},
		{"no limits flag", strictTestModule(names(0x70)), "no table limits flag"},
		{"no minimum", strictTestModule(names(0x70, 0x00)), "table limits minimum did not decode"},
		{"no maximum", strictTestModule(names(0x70, 0x01, 0x01)), "table limits maximum did not decode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StrictImportList(tc.b)
			if err == nil {
				t.Fatalf("StrictImportList accepted the entry and returned %d imports; want an error containing %q",
					len(got), tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
		})
	}
}

// The memory arm is moved by this change (case 1, 2: splits into case 1: and
// case 2:), and nothing in the tree exercises it with a memory import:
// StrictImportList's one non-test caller (contract/validate/validate.go:226)
// has function and table fixtures only, and every other test in this file is
// function or table. These two sub-cases are the control that the moved arm
// still reads what it read before. They are GREEN at 49e2e0a5 and must stay
// green: a red here after the change means the refactor altered the memory
// arm, not the table fix.
//
// There is no ScanWasmImports assertion here either, and the reason is sharper
// than the table one: the tolerant reader's kind-1/2 arm decides whether a
// maximum exists from the PREVIOUS byte (`wasm/scan.go:113`), which for a
// min-only memory is the minimum byte itself -- so its agreement would be a
// coincidence of the fixture, not a reading anyone relies on.
func TestStrictImportListReadsAMemoryImport(t *testing.T) {
	cases := []struct {
		name string
		b    []byte
		want ScannedImport
	}{
		{"minimum only", strictTestModule(strictTestMemoryImport(t, "env", "mem", 0x00, 1)),
			ScannedImport{"env", "mem", 2}},
		{"minimum and maximum", strictTestModule(strictTestMemoryImport(t, "env", "mem", 0x01, 1, 16)),
			ScannedImport{"env", "mem", 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StrictImportList(tc.b)
			if err != nil {
				t.Fatalf("StrictImportList: %v", err)
			}
			if len(got) != 1 {
				t.Fatalf("got %d imports, want 1: %+v", len(got), got)
			}
			if got[0] != tc.want {
				t.Errorf("import = %+v, want %+v", got[0], tc.want)
			}
		})
	}
}
