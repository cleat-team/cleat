package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The start-input schema sidecar of `cleat build --target csharp` (cleat#5320). The SDK's generator writes the params schema of every entry; build.sh
// copies it out as entry-schemas.json; the CLI validates it against the entry list the stamp carries and writes <wasm>.schema.json, or builds
// UNTYPED and says why. Like the rest of this file's neighbours these run without docker: CLEAT_CSHARP_DIR points at a fake build.sh, which here copies
// whatever bytes the test put in $SCHEMA_SRC, so a malformed file can be as malformed as the row wants (invalid UTF-8, a NUL escape).

const schemaScript = `printf '\x00asm\x0d\x00\x01\x00' > "$stage/hello.wasm"; printf 'Hello\nSleep\n' > "$stage/entry-points.txt"; if [ -n "${SCHEMA_SRC:-}" ]; then cp "$SCHEMA_SRC" "$stage/entry-schemas.json"; fi; exit 0`

func schemaBuild(t *testing.T, content []byte, present bool, stale bool) (code int, msg, out string) {
	t.Helper()
	fakeToolchain(t, schemaScript)
	if present {
		src := filepath.Join(t.TempDir(), "entry-schemas.json")
		if err := os.WriteFile(src, content, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("SCHEMA_SRC", src)
	} else {
		t.Setenv("SCHEMA_SRC", "")
	}
	out = t.TempDir()
	if stale {
		if err := os.WriteFile(filepath.Join(out, "hello.wasm.schema.json"), []byte(`{"Hello":{"params":{"type":"string"},"result":{}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code, msg = build(t, project(t), out, 1)
	return code, msg, out
}

const goodSchemas = `{"Hello":{"params":{"type":["object","null"],"properties":{"name":{"type":["string","null"]}},"required":["name"]},"result":{}},"Sleep":{"params":{},"result":{}}}`

func TestACSharpBuildWritesTheEntrySchemaSidecar(t *testing.T) {
	code, msg, out := schemaBuild(t, []byte(goodSchemas), true, false)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, msg)
	}
	got, err := os.ReadFile(filepath.Join(out, "hello.wasm.schema.json"))
	if err != nil {
		t.Fatalf("no sidecar next to the module: %v\n%s", err, msg)
	}
	// The canonical text: keys sorted, two-space indent, a final newline, no exposure key.
	want := `{
  "Hello": {
    "params": {
      "type": [
        "object",
        "null"
      ],
      "properties": {
        "name": {
          "type": [
            "string",
            "null"
          ]
        }
      },
      "required": [
        "name"
      ]
    },
    "result": {}
  },
  "Sleep": {
    "params": {},
    "result": {}
  }
}
`
	if string(got) != want {
		t.Errorf("the sidecar is not the canonical text:\n got: %s\nwant: %s", got, want)
	}
	if !strings.Contains(msg, "hello.wasm.schema.json") {
		t.Errorf("the build does not say it wrote the sidecar:\n%s", msg)
	}
	if strings.Contains(string(got), "exposure") {
		t.Errorf("a C# entry declares no exposure, but the sidecar has one: %s", got)
	}

	// A key spelled with an ESCAPED backslash and then the letters u0000 is the text \u0000 as four characters, not a NUL: the escape walk must track the
	// backslash, or an honest name is refused.
	escaped := `{"Hello":{"params":{"type":"object","properties":{"a\\u0000b":{}}},"result":{}},"Sleep":{"params":{},"result":{}}}`
	code, msg, out = schemaBuild(t, []byte(escaped), true, false)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, msg)
	}
	if _, err := os.Stat(filepath.Join(out, "hello.wasm.schema.json")); err != nil {
		t.Errorf("a key holding an escaped backslash was refused as a NUL: %v\n%s", err, msg)
	}
}

func TestACSharpBuildBuildsUntypedAndRemovesAStaleSidecar(t *testing.T) {
	deep := strings.Repeat(`{"items":`, 99) + `{}` + strings.Repeat(`}`, 99) // depth 100 for params, 102 with the two wrapper levels
	rows := []struct {
		name    string
		content []byte
		absent  bool
		why     string
	}{
		{"absent", nil, true, "wrote no entry-point schemas"},
		{"not JSON", []byte("nope"), false, "not the {name: {params, result}} document"},
		{"the field is params, not param", []byte(`{"Hello":{"param":{},"result":{}},"Sleep":{"params":{},"result":{}}}`), false, `unknown field "param"`},
		{"an entry has no schema", []byte(`{"Hello":{"params":{},"result":{}}}`), false, `without a schema: ["Sleep"]`},
		{"one extra key", []byte(`{"Hello":{"params":{},"result":{}},"Sleep":{"params":{},"result":{}},"Extra":{"params":{},"result":{}}}`), false, `not in the list: ["Extra"]`},
		{"params is not an object", []byte(`{"Hello":{"params":5,"result":{}},"Sleep":{"params":{},"result":{}}}`), false, "not a JSON object"},
		{"result is not {}", []byte(`{"Hello":{"params":{},"result":{"type":"string"}},"Sleep":{"params":{},"result":{}}}`), false, "result schema"},
		{"too deep for the deploy", []byte(`{"Hello":{"params":` + deep + `,"result":{}},"Sleep":{"params":{},"result":{}}}`), false, "deep; the deploy accepts 100"},
		{"a NUL escape", []byte(`{"Hello":{"params":{"properties":{"a\u0000b":{}}},"result":{}},"Sleep":{"params":{},"result":{}}}`), false, "NUL"},
		{"a lone surrogate escape", []byte(`{"Hello":{"params":{"properties":{"a\uD800":{}}},"result":{}},"Sleep":{"params":{},"result":{}}}`), false, "surrogate"},
		{"invalid UTF-8", []byte("{\"Hello\":{\"params\":{\"properties\":{\"a\xffb\":{}}},\"result\":{}},\"Sleep\":{\"params\":{},\"result\":{}}}"), false, "not valid UTF-8"},
		{"a 65,536-byte key", []byte(`{"Hello":{"params":{"properties":{"` + strings.Repeat("k", 65536) + `":{}}},"result":{}},"Sleep":{"params":{},"result":{}}}`), false, "object key"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			code, msg, out := schemaBuild(t, r.content, !r.absent, true)
			if code != 0 {
				t.Fatalf("exit %d, want 0: a schema that is refused builds UNTYPED, it does not fail the build:\n%s", code, msg)
			}
			if _, err := os.Stat(filepath.Join(out, "hello.wasm")); err != nil {
				t.Errorf("the module was not written: %v", err)
			}
			if _, err := os.Stat(filepath.Join(out, "hello.wasm.schema.json")); err == nil {
				t.Errorf("a stale or refused sidecar is still next to the module")
			}
			if !strings.Contains(msg, "building without a schema (entries start untyped)") || !strings.Contains(msg, r.why) {
				t.Errorf("the warning does not say why (want %q):\n%s", r.why, msg)
			}
		})
	}
}
