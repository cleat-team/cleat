//go:build cgo

package engine

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// cleat#4426. A component's host-call buffer is scratch, not the guest's linear memory: charging its size would charge a component for a buffer the engine allocates.
func TestAComponentWaitCarriesNoGuestMemorySize(t *testing.T) {
	// The exact ctx dispatchAwaitSignals builds (component_callbacks.go); dispatchGetScope builds the same shape.
	ctx := ctxWithMem(context.Background(), make([]byte, 2*signalHandOverMax))
	if got := guestMemoryBytesFrom(ctx); got != 0 {
		t.Fatalf("ctxWithMem set a guest memory size of %d: a component would be charged its scratch buffer as if it were the guest's memory", got)
	}
}

// Only the core-module wait wrappers set the size. This is a set equality about a design decision, not a census: a new core-module wait is added here ON PURPOSE,
// and a component path must never be.
func TestOnlyTheCoreModuleWaitsCarryTheGuestMemorySize(t *testing.T) {
	want := []string{"cleat_await_promise", "cleat_await_signals", "cleat_sleep", "cleat_wait_for_event", "cleat_wait_for_event_resumable"}

	files, err := filepath.Glob("wasmtime_hostfuncs*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no wasmtime_hostfuncs*.go files (err %v): has the layout changed?", err)
	}
	hostFunc := regexp.MustCompile(`b\.hostFunc\(linker, "env", "(\w+)"`)
	var wrappers int
	var got []string
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(src)
		for _, m := range hostFunc.FindAllStringSubmatchIndex(s, -1) {
			wrappers++
			end := strings.Index(s[m[0]:], "\n\t})")
			if end < 0 {
				t.Fatalf("%s: could not find the end of the %s wrapper", f, s[m[2]:m[3]])
			}
			if strings.Contains(s[m[0]:m[0]+end], "contextWithGuestMemoryBytes(") {
				got = append(got, s[m[2]:m[3]])
			}
		}
	}
	if wrappers == 0 {
		t.Fatal("matched no wrappers: the regex has drifted from the code and this guard checks nothing")
	}
	sort.Strings(got)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("wrappers that set the guest memory size = %v, want exactly %v. A new core-module wait must be added to this set on purpose; a component path must never set it (cleat#4426)", got, want)
	}

	// No non-test file outside the wrappers may CALL it. Comment lines are dropped, so prose about the function is not read as a call.
	all, err := filepath.Glob("*.go")
	if err != nil || len(all) < 50 {
		t.Fatalf("the second half read %d files (err %v): the glob has drifted and this half would check nothing", len(all), err)
	}
	read := 0
	for _, f := range all {
		if strings.HasSuffix(f, "_test.go") || strings.HasPrefix(f, "wasmtime_hostfuncs") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		read++
		for i, line := range strings.Split(string(src), "\n") {
			tl := strings.TrimSpace(line)
			if strings.HasPrefix(tl, "//") || strings.HasPrefix(tl, "func contextWithGuestMemoryBytes") {
				continue
			}
			if strings.Contains(tl, "contextWithGuestMemoryBytes(") {
				t.Errorf("%s:%d calls contextWithGuestMemoryBytes outside the core-module wait wrappers: %s", f, i+1, tl)
			}
		}
	}
	if read == 0 {
		t.Fatal("no non-test, non-wrapper file was read")
	}
}
