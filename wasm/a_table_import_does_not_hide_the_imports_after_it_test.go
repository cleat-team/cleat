package wasm

import (
	"reflect"
	"strings"
	"testing"
)

// A table import's descriptor is `reftype limits`, and limits are `flag min`
// or `flag min max`. readImportModuleNames used to skip the minimum, so the
// next import was read from the wrong byte and a legal module importing
// env.__indirect_function_table (70 00 01) followed by any other import was
// refused as corrupt (cleat#5257). hasComponentModelImports maps that error to
// false, so DetectLanguage's component-import fallback silently stopped
// working and the module fell through to the "go" default.

// tableImpMod builds a module whose import section holds the given entries.
// Every entry is shorter than 128 bytes and so is the whole section, so every
// length here is one byte.
func tableImpMod(entries ...[]byte) []byte {
	body := []byte{byte(len(entries))}
	for _, e := range entries {
		body = append(body, e...)
	}
	out := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	return append(out, section(2, body...)...)
}

// tableImport is `env.t` with kind 1 (table) and the given descriptor bytes.
func tableImport(desc ...byte) []byte {
	return append([]byte{3, 'e', 'n', 'v', 1, 't', 1}, desc...)
}

// cleatFuncImport is `cleat:x.f`, a function with type index 0.
func cleatFuncImport() []byte {
	return []byte{7, 'c', 'l', 'e', 'a', 't', ':', 'x', 1, 'f', 0, 0}
}

// readNamesRecovered calls readImportModuleNames and turns a panic into a
// value, so a regression fails one subtest instead of killing the whole wasm
// test binary (which `go test -json` reports only as a package-level fail).
func readNamesRecovered(wasm []byte) (names []string, err error, panicked any) {
	defer func() { panicked = recover() }()
	names, err = readImportModuleNames(wasm)
	return
}

func TestReadImportModuleNames_TableImport(t *testing.T) {
	// A custom section after the import section. A decode that is not bounded
	// by the import section's end can complete against its bytes (00 01 'x').
	custom := section(0, 'x')
	withCustom := func(m []byte) []byte { return append(append([]byte{}, m...), custom...) }

	// A module whose only import is `env.t`, kind 1, then desc: the import
	// section ends where desc does.
	truncated := func(desc ...byte) []byte { return tableImpMod(tableImport(desc...)) }

	both := []string{"env", "cleat:x"}
	cases := []struct {
		name      string
		wasm      []byte
		wantNames []string // when wantErr is empty
		wantErr   string   // substring of the error; empty means nil error
	}{
		// The defect: the minimum was not consumed, so the next import desynced.
		{"funcref min only, then an import", tableImpMod(tableImport(0x70, 0x00, 0x01), cleatFuncImport()), both, ""},
		{"funcref min and max, then an import", tableImpMod(tableImport(0x70, 0x01, 0x01, 0x02), cleatFuncImport()), both, ""},
		// Different LEB widths for the minimum and maximum: advancing past the
		// maximum by the minimum's (or the flag's) width would desync here.
		{"1-byte min, 2-byte max, then an import", tableImpMod(tableImport(0x70, 0x01, 0x01, 0x80, 0x01), cleatFuncImport()), both, ""},
		{"2-byte min, 1-byte max, then an import", tableImpMod(tableImport(0x70, 0x01, 0x80, 0x01, 0x02), cleatFuncImport()), both, ""},
		{"2-byte min only, then an import", tableImpMod(tableImport(0x70, 0x00, 0x80, 0x01), cleatFuncImport()), both, ""},
		{"externref min only, then an import", tableImpMod(tableImport(0x6f, 0x00, 0x01), cleatFuncImport()), both, ""},
		// Control: green on the base too, which is why the rows above need a
		// following import to show anything.
		{"control: a table as the only import", tableImpMod(tableImport(0x70, 0x00, 0x01)), []string{"env"}, ""},

		// Truncation. The first two end at the end of the file, so a reader
		// that does not bound-check indexes past the slice (a panic, which
		// the base had for the first).
		{"kind byte is the last byte of the file", truncated(), nil, "truncated table reference type"},
		{"section ends after the reftype, at end of file", truncated(0x70), nil, "truncated table limits flags"},
		{"section ends after the reftype, a custom section follows", withCustom(truncated(0x70)), nil, "truncated table limits flags"},
		{"section ends after flag 0x00", truncated(0x70, 0x00), nil, "bad table min"},
		{"flag 0x01, the section ends after the minimum", truncated(0x70, 0x01, 0x01), nil, "bad table max"},
		{"minimum continues past the end of the section", withCustom(truncated(0x70, 0x00, 0x80)), nil, "bad table min"},
		{"maximum continues past the end of the section", withCustom(truncated(0x70, 0x01, 0x01, 0x80)), nil, "bad table max"},

		// Unsupported shapes are refused by name, before any maximum is read.
		{"flag 0x02 (shared)", tableImpMod(tableImport(0x70, 0x02, 0x01), cleatFuncImport()), nil, "unsupported table limits flags 0x02"},
		{"flag 0x03 (shared, with maximum)", tableImpMod(tableImport(0x70, 0x03, 0x01, 0x02), cleatFuncImport()), nil, "unsupported table limits flags 0x03"},
		{"flag 0x04 (table64)", tableImpMod(tableImport(0x70, 0x04, 0x01), cleatFuncImport()), nil, "unsupported table limits flags 0x04"},
		{"flag 0x05 (table64, with maximum)", tableImpMod(tableImport(0x70, 0x05, 0x01, 0x02), cleatFuncImport()), nil, "unsupported table limits flags 0x05"},
		// The flag is one byte, not a ULEB: 0x80 is refused as 0x80. A ULEB
		// reader would read flag 0 from 0x80 0x00, then min 0x01, and accept.
		{"flag 0x80 (continuation bit; the flag is one byte, not ULEB)", tableImpMod(tableImport(0x70, 0x80, 0x00, 0x01), cleatFuncImport()), nil, "unsupported table limits flags 0x80"},
		{"reftype 0x6e (anyref)", tableImpMod(tableImport(0x6e, 0x00, 0x01), cleatFuncImport()), nil, "unsupported table reference type 0x6e"},
		{"reftype 0x63 (typed reference)", tableImpMod(tableImport(0x63, 0x00, 0x01), cleatFuncImport()), nil, "unsupported table reference type 0x63"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			names, err, panicked := readNamesRecovered(tc.wasm)
			if panicked != nil {
				t.Fatalf("readImportModuleNames panicked: %v", panicked)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !reflect.DeepEqual(names, tc.wantNames) {
					t.Fatalf("names = %q, want %q", names, tc.wantNames)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected an error containing %q, got names %q", tc.wantErr, names)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

// DetectLanguage's component-import fallback must see an import that follows a
// table. The refusal of a table shape this reader does not model has one
// visible consequence, pinned here rather than left implied: a module whose
// LAST import is such a table used to be read only as far as its flag byte, so
// a cleat: import before it still counted, and it no longer does.
func TestDetectLanguage_TableImport(t *testing.T) {
	cases := []struct {
		name     string
		wasm     []byte
		wantLang string
		wantHas  bool
	}{
		{"a table, then a cleat: import", tableImpMod(tableImport(0x70, 0x00, 0x01), cleatFuncImport()), "python", true},
		{"a cleat: import, then a table", tableImpMod(cleatFuncImport(), tableImport(0x70, 0x00, 0x01)), "python", true},
		// Changed by the fix, intended: the refusal returns an error, and an
		// error means "no component-model imports".
		{"a cleat: import, then a typed-reference table last", tableImpMod(cleatFuncImport(), tableImport(0x64, 0x00, 0x01)), "go", false},
		{"a cleat: import, then a table64 table last", tableImpMod(cleatFuncImport(), tableImport(0x70, 0x04, 0x01)), "go", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasComponentModelImports(tc.wasm); got != tc.wantHas {
				t.Errorf("hasComponentModelImports = %v, want %v", got, tc.wantHas)
			}
			if got := DetectLanguage(tc.wasm); got != tc.wantLang {
				t.Errorf("DetectLanguage = %q, want %q", got, tc.wantLang)
			}
		})
	}
}
