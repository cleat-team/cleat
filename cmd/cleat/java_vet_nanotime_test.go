package main

import (
	"os"
	"strings"
	"testing"
)

// cleat#4429: `cleat vet --lang java` flags System.nanoTime (J021).
//
// WHAT WAS MEASURED, because the rule's wording is the measurement and not the
// issue's premise. The issue expected nanoTime to read a monotonic clock whose
// value differs per process. It does not read anything: TeaVM 0.10.2 compiles
// `System.nanoTime()` to an import of `teavm.nanoTime` (result f64), and the
// host defines no such import. Measured 2026-12-09 on a scratch TeaVM module,
// three runs under one workflow id on the worker's wasmtime backend, all three:
//
//	wasm trap: host: instantiate: unknown import: `teavm::nanoTime` has not been defined
//
// and on wazero: `"nanoTime" is not exported in module "teavm"`. The control,
// the same source with the two nanoTime() calls replaced by 1L, has no such
// import and all three runs succeed. So the value class is "unavailable", there
// is no first-run value and no replay value, and the message must not say
// "non-deterministic across replays" the way J001 does -- it would describe a
// behaviour nobody observed.
//
// To re-check: `wasm-tools print <module> | grep '"nanoTime"'`, against the
// teavm imports defined in engine/wasmtime_wasi.go and engine/runtime.go.

func nanoTimeFindings(src string) []javaFinding {
	return findForbiddenJavaPaths(javaCodeOnly([]byte(src)))
}

// requireJ021 fails unless every finding is J021 and at least one exists.
func requireJ021(t *testing.T, got []javaFinding) {
	t.Helper()
	if len(got) == 0 {
		t.Fatalf("no J021 finding")
	}
	for _, f := range got {
		if f.code != "J021" {
			t.Errorf("finding %+v has code %s, want J021", f, f.code)
		}
		if !strings.Contains(f.message, "teavm::nanoTime") {
			t.Errorf("message %q does not state the measured cause (unknown import teavm::nanoTime)", f.message)
		}
		if strings.Contains(f.message, "replays") {
			t.Errorf("message %q claims replay behaviour, which was not observed: the module fails to load before any code runs", f.message)
		}
		// The Java spelling is h.now(); h.Now() is the Go one, which J001 and J007 carry.
		if !strings.Contains(f.suggestion, "h.now()") || strings.Contains(f.suggestion, "h.Now()") {
			t.Errorf("suggestion %q must name the Java SDK's h.now(), not the Go spelling", f.suggestion)
		}
	}
}

func TestJavaVetNanoTimeIsFlagged(t *testing.T) {
	t.Run("dotted", func(t *testing.T) {
		got := nanoTimeFindings("class C { long f() { return System.nanoTime(); } }\n")
		requireJ021(t, got)
		if len(got) != 1 || got[0].line != 1 {
			t.Errorf("want one finding on line 1, got %+v", got)
		}
	})
	t.Run("fully_qualified", func(t *testing.T) {
		got := nanoTimeFindings("class C { long f() { return java.lang.System.nanoTime(); } }\n")
		requireJ021(t, got)
	})
	t.Run("static_import_bare_call", func(t *testing.T) {
		// Two sites, as for every import-and-call pair: the import on line 1
		// and the bare call on line 4.
		got := nanoTimeFindings("import static java.lang.System.nanoTime;\n\nclass C {\n    long f() { return nanoTime(); }\n}\n")
		requireJ021(t, got)
		if len(got) != 2 || got[0].line != 1 || got[1].line != 4 {
			t.Errorf("want findings on lines 1 and 4, got %+v", got)
		}
	})
}

func TestJavaVetNanoTimeNegatives(t *testing.T) {
	cases := []struct{ name, src string }{
		{"line_comment", "class C {\n    // System.nanoTime()\n    int x;\n}\n"},
		{"comment_after_code", "class C { int x = 1; // System.nanoTime()\n}\n"},
		{"string_literal", "class C { String s = \"System.nanoTime()\"; }\n"},
		// An interior line of a block comment that does not start with `*`.
		{"block_comment_interior", "class C {\n    /*\n       System.nanoTime()\n    */\n    int x;\n}\n"},
		{"text_block", "class C { String s = \"\"\"\n    System.nanoTime()\n    \"\"\"; }\n"},
		// A method called nanoTime on a receiver that is not System.
		{"other_receiver", "class C { long f(Clock clock, Stopwatch stopwatch) { return clock.nanoTime() + stopwatch.nanoTime(); } }\n"},
		// A user-defined nanoTime, called bare, with no static import to make it System's.
		{"bare_without_static_import", "class C {\n    long nanoTime() { return 1L; }\n    long f() { return nanoTime(); }\n}\n"},
		// The prefix boundary: System.nanoTimeX is not System.nanoTime.
		{"longer_name", "class C { long f() { return System.nanoTimeX(); } }\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range nanoTimeFindings(tc.src) {
				if f.code == "J021" {
					t.Errorf("flagged J021 where nothing reaches System.nanoTime: %+v\nsource:\n%s", f, tc.src)
				}
			}
		})
	}
}

// TestJavaVetCurrentTimeMillisStaysJ001 pins that the neighbouring row keeps
// its own code, and that J001 does not pick up J021's wording.
func TestJavaVetCurrentTimeMillisStaysJ001(t *testing.T) {
	got := nanoTimeFindings("class C { long f() { return System.currentTimeMillis(); } }\n")
	if len(got) != 1 || got[0].code != "J001" {
		t.Fatalf("System.currentTimeMillis: want exactly one J001 finding, got %+v", got)
	}
}

// TestJavaVetNanoTimeIsStillUndefinedByTheHost is the guard on J021's premise.
// The row says a module that reaches System.nanoTime fails to load because the
// host defines no teavm.nanoTime. If the host starts defining one, J021
// refuses builds that would run, which is worse than a stale message. The
// files are read through `..`, which `go test`'s cache does not see; CI passes
// -count=1.
func TestJavaVetNanoTimeIsStillUndefinedByTheHost(t *testing.T) {
	for _, path := range []string{"../../engine/wasmtime_wasi.go", "../../engine/runtime.go"} {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		// Positive control: the same file does define the neighbouring teavm
		// import, so a search that cannot see the registration style fails here.
		if !strings.Contains(string(src), `"currentTimeMillis"`) {
			t.Fatalf("%s no longer registers teavm.currentTimeMillis, so this guard no longer reads the teavm import set", path)
		}
		if strings.Contains(string(src), `"nanoTime"`) {
			t.Errorf("%s now registers teavm.nanoTime. J021 (cmd/cleat/vet_java.go) says the host does not "+
				"provide it and refuses the build; re-measure, then remove or reword the J021 row (cleat#4429).", path)
		}
	}
}
