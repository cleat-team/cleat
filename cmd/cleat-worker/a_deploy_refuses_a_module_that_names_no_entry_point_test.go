package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#5315: POST /api/definitions refuses, with a 400 before anything is written, a module
// whose cleat.metadata is readable, declares no entry point and exports no handle_* function:
// a start that names none cannot run it (determineEntryPoint). Not database-backed, so it cannot
// skip. Each refusal row asserts the status AND the text, and that the store was never asked.

// exportModule is a valid core module with one ()->() function exported under name.
func exportModule(name string) []byte {
	b := []byte("\x00asm\x01\x00\x00\x00")
	b = append(b, 0x01, 0x04, 0x01, 0x60, 0x00, 0x00) // type section: one () -> ()
	b = append(b, 0x03, 0x02, 0x01, 0x00)             // function section: one function of type 0
	export := append([]byte{0x01, byte(len(name))}, name...)
	export = append(export, 0x00, 0x00) // kind func, index 0
	b = append(b, 0x07, byte(len(export)))
	b = append(b, export...)
	return append(b, 0x0a, 0x04, 0x01, 0x02, 0x00, 0x0b) // code section: one empty body
}

// truncatedExportModule is a module whose export section claims one export with a name far
// longer than the file, which is what firstHandleExport indexes past the end of.
func truncatedExportModule() []byte {
	b := []byte("\x00asm\x01\x00\x00\x00")
	return append(b, 0x07, 0x04, 0x01, 0xff, 0xff, 0x7f)
}

func stamped(t *testing.T, module []byte, entryPoints ...string) []byte {
	t.Helper()
	b, err := wasm.WriteMetadata(module, &wasm.Metadata{
		WorkflowName: "n", WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, EntryPoints: entryPoints,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wasm.ReadMetadata(b); err != nil {
		t.Fatalf("the fixture's metadata must be readable: %v", err)
	}
	return b
}

func TestADeployRefusesAModuleThatNamesNoEntryPoint(t *testing.T) {
	wantText := []string{"declares no entry point", "cleat build", "--allow-no-entry-point", "allow_no_entry_point"}

	refused := func(t *testing.T, module []byte, extra map[string]any) {
		t.Helper()
		fields := map[string]any{"wasm_bytes_base64": base64.StdEncoding.EncodeToString(module)}
		for k, v := range extra {
			fields[k] = v
		}
		code, body, captured := upload(t, fields)
		if code != 400 {
			t.Fatalf("status %d, want 400: %s", code, body)
		}
		for _, w := range wantText {
			if !strings.Contains(body, w) {
				t.Errorf("the refusal does not say %q: %s", w, body)
			}
		}
		if captured != nil {
			t.Errorf("a refused deploy wrote a definition: %+v", captured)
		}
	}
	accepted := func(t *testing.T, module []byte, extra map[string]any) []byte {
		t.Helper()
		fields := map[string]any{"wasm_bytes_base64": base64.StdEncoding.EncodeToString(module)}
		for k, v := range extra {
			fields[k] = v
		}
		code, body, captured := upload(t, fields)
		if code != 201 || captured == nil {
			t.Fatalf("status %d, stored %v, want 201 and stored: %s", code, captured != nil, body)
		}
		return captured.WASMBytes
	}

	t.Run("T1 readable metadata, no entry points, no export", func(t *testing.T) {
		refused(t, stamped(t, bareWASM), nil)
	})
	t.Run("T2 a bare-named export does not make it startable", func(t *testing.T) {
		refused(t, stamped(t, exportModule("process_order")), nil)
	})
	t.Run("T3 the override stores it, and a start must name the entry point", func(t *testing.T) {
		module := stamped(t, exportModule("process_order"))
		got := accepted(t, module, map[string]any{"allow_no_entry_point": true})
		if ep, err := determineEntryPoint([]byte(`{"__entry_point":"process_order"}`), got); err != nil || ep != "process_order" {
			t.Errorf("a start that names the entry point: got %q, %v", ep, err)
		}
		if ep, err := determineEntryPoint([]byte(`{}`), got); err == nil {
			t.Errorf("a start that names none resolved %q; the refusal's premise is gone", ep)
		}
	})
	t.Run("T4 unreadable metadata is accepted as before", func(t *testing.T) {
		accepted(t, bareWASM, nil)
	})
	t.Run("T5 declared entry points are accepted", func(t *testing.T) {
		accepted(t, stamped(t, exportModule("process_order"), "process_order"), nil)
	})
	t.Run("T6 a handle_* export is accepted", func(t *testing.T) {
		accepted(t, stamped(t, exportModule("handle_order")), nil)
	})
	t.Run("T7 a malformed export section is refused, not a panic", func(t *testing.T) {
		module := stamped(t, truncatedExportModule())
		if got := deployFirstHandleExport(module); got != "" {
			t.Fatalf("deployFirstHandleExport = %q on a truncated export section", got)
		}
		refused(t, module, nil)
	})
	t.Run("T8 the check runs before the plugin gate", func(t *testing.T) {
		refused(t, stamped(t, bareWASM), map[string]any{"plugin_deps": map[string]string{"x": "1"}})
	})
}
