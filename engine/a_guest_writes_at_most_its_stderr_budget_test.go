package engine

// The pure-Go half of the guest stderr budget (cleat#5301): the writer, its marker and its registry, with no cgo and no wasmtime. The rows that run a
// guest on each module path are in a_guest_writes_at_most_its_stderr_budget_cgo_test.go.

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("sink is gone") }

func TestGuestStderrBudget_UnderBudgetIsByteForByte(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 100)
	for _, s := range []string{"first\n", "second", " and third\n"} {
		_, _ = g.Write([]byte(s))
	}
	if got, want := sink.String(), "first\nsecond and third\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestGuestStderrBudget_ExactlyTheBudgetEmitsNoMarker(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 10)
	_, _ = g.Write([]byte("0123456789"))
	if got := sink.String(); got != "0123456789" {
		t.Fatalf("exactly the budget must pass untouched and with no marker, got %q", got)
	}
}

func TestGuestStderrBudget_OverBudgetKeepsTheBudgetAndOneMarker(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 10)
	_, _ = g.Write([]byte("0123456"))       // kept whole
	_, _ = g.Write([]byte("789ABCDEF"))     // straddles: "789" kept, the rest dropped
	_, _ = g.Write([]byte("never written")) // dropped
	want := "0123456789" + "\n" + guestStderrMarker(10)
	if got := sink.String(); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(guestStderrMarker(10), "truncated after 10 bytes") {
		t.Fatalf("the marker must say how many bytes were kept: %q", guestStderrMarker(10))
	}
}

func TestGuestStderrBudget_TheMarkerAppearsOnceAcrossManyWrites(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 5)
	_, _ = g.Write([]byte("abcdefgh"))
	for i := 0; i < 1000; i++ {
		_, _ = g.Write([]byte("more guest bytes"))
	}
	if n := strings.Count(sink.String(), "truncated after"); n != 1 {
		t.Fatalf("the marker appeared %d times across 1000 writes after the overflow, want 1", n)
	}
	if strings.Contains(sink.String(), "more guest") {
		t.Fatalf("a guest byte reached the sink after the budget was spent: %q", sink.String())
	}
}

func TestGuestStderrBudget_MarkerNotPrefixedAfterANewline(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 6)
	_, _ = g.Write([]byte("abcde\nXYZ"))
	if want := "abcde\n" + guestStderrMarker(6); sink.String() != want {
		t.Fatalf("a kept prefix ending in a newline must not get a blank line: got %q, want %q", sink.String(), want)
	}
}

func TestGuestStderrBudget_WriteAlwaysReportsTheFullLength(t *testing.T) {
	for name, w := range map[string]*guestStderr{
		"working sink": newGuestStderr(&bytes.Buffer{}, 4),
		"failing sink": newGuestStderr(failingWriter{}, 4),
	} {
		for i, p := range []string{"ab", "cdefgh", "ijklmnop"} { // under, straddling, past the budget
			n, err := w.Write([]byte(p))
			if n != len(p) || err != nil {
				t.Fatalf("%s, write %d: got (%d, %v), want (%d, nil): a short write makes a guest retry in a loop", name, i, n, err, len(p))
			}
		}
	}
}

func TestGuestStderrBudget_ASpentBudgetCostsNoAllocation(t *testing.T) {
	g := newGuestStderr(&bytes.Buffer{}, 4)
	_, _ = g.Write([]byte("abcdefgh")) // overflow, marker written
	big := make([]byte, 1<<20)
	if n := testing.AllocsPerRun(20, func() { _, _ = g.Write(big) }); n != 0 {
		t.Fatalf("a write after the budget is spent allocated %v times; it must not look at the guest's bytes", n)
	}
}

// The guest's length reaches the writer as a uint64 before any byte is viewed: only the bytes that will be kept are ever asked for.
func TestGuestStderrBudget_AHugeLengthViewsOnlyTheBudget(t *testing.T) {
	var sink bytes.Buffer
	g := newGuestStderr(&sink, 8)
	var asked []int
	g.write(1<<40, func(k int) []byte {
		asked = append(asked, k)
		return make([]byte, k)
	})
	if len(asked) != 1 || asked[0] != 8 {
		t.Fatalf("view was asked for %v, want exactly [8]", asked)
	}
	g.write(1<<40, func(k int) []byte {
		t.Fatalf("view called with %d after the budget was spent", k)
		return nil
	})
	if n := strings.Count(sink.String(), "truncated after 8 bytes"); n != 1 {
		t.Fatalf("want one marker naming 8, got %q", sink.String())
	}
}

func TestGuestStderrBudget_RegistryMissDropsAndReleaseIsIdempotent(t *testing.T) {
	if g := lookupGuestStderr(1 << 60); g != nil {
		t.Fatalf("an unknown id must look up as nil, got %v", g)
	}
	g := newGuestStderr(&bytes.Buffer{}, 4)
	id := registerGuestStderr(g)
	if id == 0 || g.id != id || lookupGuestStderr(id) != g {
		t.Fatalf("registered writer not found under id %d", id)
	}
	releaseGuestStderr(id)
	releaseGuestStderr(id) // a second release must not panic on the closed channel
	releaseGuestStderr(1 << 60)
	select {
	case <-g.done:
	default:
		t.Fatal("release did not close done")
	}
	if lookupGuestStderr(id) != nil {
		t.Fatal("a released writer is still registered")
	}
}
