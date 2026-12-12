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
