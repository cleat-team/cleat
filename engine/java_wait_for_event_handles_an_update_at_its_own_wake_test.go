//go:build cgo

package engine

// cleat#4539, the Java half: a Java workflow that waits in waitForEventMs handles an update that arrives during a slice of the wait at the wake that follows
// the update, and the wait still ends at the deadline the workflow asked for.
//
// The guest is examples/saga-java-port's "UpdateDuringWaitForEvent" entry, built by buildJavaWasm from the SDK in crates/cleat-java (READ: gradle
// generateWasm builds :cleat-java through settings.gradle.kts). It mirrors testdata/updatewaitforevent/main.go, so the driver and the history expectations of
// an_update_during_a_wait_for_event_waits_for_the_wait_test.go (the Go SDK's half, cleat#4539 part 1) are reused unchanged; this file adds no driver code.
//
// WHAT EACH SUBTEST MEASURES (the red line of each mutant is recorded in the PR body, not here):
//   - own-wake/a-event, own-wake/a-timeout, own-wake/b: the update is handled at its OWN wake, not when the wait returns; a claim still returns the event; a
//     timeout is still reported as a failed wait. The fresh segment suspends at the wait's first await, which is the stop-bit path of the new call (a
//     removed Memory.throwIfStopped reads the suspension as an empty success and the segment does not suspend).
//   - original-deadline: the update arrives at +40000, in the slice whose number is 2 (+18000 to +42000). On that wake the guest's first call (attempt 0)
//     makes the host REPLAY slices 0 to 2 and interrupt at slice 2, so the host returns D = the budget's start plus 60000 and K = 2 (READ:
//     wait_for_event_interrupt.go). This subtest is what measures that the SDK carries D (a restarted budget moves the end to about +100000) and K (an attempt
//     reset to 0 makes the await after the +42000 expiry 12000 ms instead of 18000, which the driver's checkAwait refuses).
//
// NOT COVERED, and said so:
//   - Check F is the engine's part 2 of cleat#4539. Until it lands, an update that is already pending when a slice EXPIRES is handled only when the wait
//     returns; nothing here measures that.
//   - Two interruptions in one wait: the driver gives every update the request id "r-4539" and counts resolved promises cumulatively, so a second update
//     cannot be expressed without editing the Go half's driver. The second interruption is the same code with a larger K and is READ only.
//   - A host failure of the wait: every outcome other than code 9 takes the same two decode lines as before this change (READ: HostCalls.waitForEventMs).
//   - A held wait: the worker holds only Go, Python and C# runs (READ: engine/resident.go defaultResidentInstanceBytes, "A language absent from this table
//     is REFUSED"), so no held-wait case applies to a Java guest.
//
// No database is used.

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

func TestJavaWaitForEventHandlesAnUpdateAtItsOwnWake(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Java WASM integration test in short mode")
	}
	wasmBytes, err := os.ReadFile(buildJavaWasm(t))
	if err != nil {
		t.Fatalf("read Java WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(wasmBytes); lang != "java" {
		t.Fatalf("the built module declares language %q, not \"java\"; this test would be measuring another code path than the one it names", lang)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)

	rows := []struct {
		name     string
		schedule []uwfeEvent
	}{
		{"a-event", []uwfeEvent{{2000, uwfeKindUpdate}, {4000, uwfeKindEvent}}},
		{"a-timeout", []uwfeEvent{{2000, uwfeKindUpdate}}},
		{"b", []uwfeEvent{{50000, uwfeKindUpdate}}},
	}
	for _, r := range rows {
		t.Run("own-wake/"+r.name, func(t *testing.T) {
			m := uwfeScenario(t, wasmBytes, rt, wt, "", r.schedule, uwfeInterruptedUpdateWake)
			uwfeReport(t, "java-"+r.name, m)
			if m.handledAtMs != m.createdAtMs {
				t.Errorf("the update created at +%dms was handled at +%dms: it must be handled at the wake that follows its creation (cleat#4539). Rows %s",
					m.createdAtMs, m.handledAtMs, uwfeRowTypes(m.hist))
			}
			if m.handledAtMs >= m.waitReturnedAtMs {
				t.Errorf("handled at +%dms, the wait returned at +%dms: the update must be handled while the wait is still going. Rows %s", m.handledAtMs, m.waitReturnedAtMs, uwfeRowTypes(m.hist))
			}
			n := 0
			for _, e := range evTypesOf(m.hist) {
				if e == EventTypeUpdateReceived {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d update_received row(s), want exactly 1; rows %s", n, uwfeRowTypes(m.hist))
			}
			uwfeCheckInterruption(t, m)
			if !strings.Contains(m.result, `"n":1`) || (r.name == "a-event" && (!strings.Contains(m.result, `"event":"{`) || strings.Contains(m.result, `"failed":true`))) {
				t.Errorf("the guest's result is %q, want n=1 (and, for the event row, a claimed event)", m.result)
			}
			if r.name != "a-event" && !strings.Contains(m.result, `"failed":true`) {
				t.Errorf("the guest's result is %q, want the wait to have timed out (failed:true)", m.result)
			}
			if len(m.wakes) == 0 || !m.wakes[len(m.wakes)-1].Done {
				t.Errorf("the guest did not complete; wakes %d", len(m.wakes))
			}
		})
	}

	t.Run("original-deadline", func(t *testing.T) {
		m := uwfeScenario(t, wasmBytes, rt, wt, "", []uwfeEvent{{40000, uwfeKindUpdate}}, uwfeInterruptedUpdateWake)
		uwfeReport(t, "java-deadline", m)
		if m.handledAtMs != m.createdAtMs {
			t.Errorf("the update created at +%dms was handled at +%dms, want its own wake. Rows %s", m.createdAtMs, m.handledAtMs, uwfeRowTypes(m.hist))
		}
		uwfeCheckInterruption(t, m)
		if d := m.waitReturnedAtMs - m.budgetMs; d < 0 || d > m.maxEps+uwfeInSliceMargin {
			t.Errorf("the wait returned at +%dms, the original deadline is +%dms (off by %dms): an interrupted wait must end at its original deadline. Rows %s", m.waitReturnedAtMs, m.budgetMs, d, uwfeRowTypes(m.hist))
		}
		if !strings.Contains(m.result, `"failed":true`) || !strings.Contains(m.result, `"n":1`) {
			t.Errorf("the guest's result is %q, want the wait to have timed out (failed:true) with the update applied once (n:1)", m.result)
		}
	})
}
