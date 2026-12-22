//go:build cgo

package csharp

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#5176 and cleat#5177, through the real C# SDK: durable-delete-cron returns result<_, call-failure> and durable-list-crons
// result<string, call-failure> now, and the SDK has to turn the failure half into the exceptions the promise calls already use.
// durable-delete-cron had no return value, so DeleteCron returned normally whatever the host did. Returned straight out of the
// typed import, an err would surface as a raw WitException, and a defer-segment stop -- which ExceptionInfo.IsSuspend does not peel
// out of one -- would kill the run and drop the cleanup (the cleat#5170 harm).
//
// Separate top-level functions on purpose, as in the rest of the group: a t.Run loop skips as subtests while its parent reports PASS.

// C1. The suspend case, and the reason DeleteCron needs the try/catch: the delete is refused with the stop, the guest unwinds, the
// defer body runs once and saw nothing, and the schedule is still there.
func TestCSharpGroupFCronDeleteInADeferSegmentStopsTheGuestAndDrains(t *testing.T) {
	st := newFakeScheduleStore()
	created := mustFinish(t, runConformanceEntry(t, "f_cron_create",
		entryRun{WorkflowID: "wf-cd-create", Input: cronInput("nightly", "0 0 * * *", "UTC", "{}"), Options: withScheduleStore(st)}))
	id := created["id"].(string)

	seg := runConformanceEntry(t, "f_cron_delete_after_defer", entryRun{
		WorkflowID: "wf-cd-defer",
		Input:      fmt.Sprintf(`{"id":%q}`, id),
		Options:    append(withScheduleStore(st), engine.WithDeferPhase()),
	})
	deferSegmentRefusedCleanly(t, seg, "delete-cron")
	for _, rec := range seg.History {
		if rec.EventType == engine.EventTypeDeleteCron {
			t.Errorf("a refused delete recorded a delete_cron event: %v", rec)
		}
	}
	if got := st.names(); len(got) != 1 || got[0] != id {
		t.Errorf("the store holds %v, want only %s: a stop must refuse the delete, not perform it", got, id)
	}
}

// C2. A delete that succeeds returns normally and the schedule is gone.
func TestCSharpGroupFCronDeleteSucceedsAndRemovesTheSchedule(t *testing.T) {
	st := newFakeScheduleStore()
	id := mustFinish(t, runConformanceEntry(t, "f_cron_create",
		entryRun{WorkflowID: "wf-cd-ok-create", Input: cronInput("nightly", "0 0 * * *", "UTC", "{}"), Options: withScheduleStore(st)}))["id"].(string)
	m := mustFinish(t, runConformanceEntry(t, "f_cron_delete",
		entryRun{WorkflowID: "wf-cd-ok", Input: fmt.Sprintf(`{"id":%q}`, id), Options: withScheduleStore(st)}))
	if m["deleted"] != true || m["failed"] != nil {
		t.Errorf("got %v, want deleted", m)
	}
	if got := st.names(); len(got) != 0 {
		t.Errorf("the store still holds %v", got)
	}
}

// C3. A store failure was invisible to the SDK. It is a CleatCallException now, with the host's classification (code 0, unclassified).
func TestCSharpGroupFCronDeleteAStoreFailureIsAnError(t *testing.T) {
	st := newFakeScheduleStore()
	st.deleteErr = errors.New("the schedule table is down")
	m := mustFinish(t, runConformanceEntry(t, "f_cron_delete", entryRun{Input: `{"id":"cron-1"}`, Options: withScheduleStore(st)}))
	if m["failed"] != true || m["type"] != "CleatCallException" || m["service"] != "cron" || m["operation"] != "delete_cron" {
		t.Errorf("got %v, want a CleatCallException for cron/delete_cron", m)
	}
	if m["deleted"] != nil {
		t.Errorf("got %v: a failed delete was reported as done", m)
	}
}

// C4. An id the engine refuses is err(failed) code 4, a CleatCallPermanentException. It used to trap the instance.
func TestCSharpGroupFCronDeleteAnInvalidIDIsAPermanentError(t *testing.T) {
	st := newFakeScheduleStore()
	m := mustFinish(t, runConformanceEntry(t, "f_cron_delete", entryRun{Input: `{"id":"bad name!"}`, Options: withScheduleStore(st)}))
	if m["failed"] != true || m["type"] != "CleatCallPermanentException" || fmt.Sprint(m["code"]) != "4" ||
		!strings.Contains(fmt.Sprint(m["message"]), "is not a valid name") {
		t.Errorf("got %v, want a CleatCallPermanentException with code 4 carrying the id's refusal", m)
	}
}

// C5. A list failure arrives as err(failed) and is raised with the host's classification and message. Group F's existing test pins the
// message; this one pins that it came through the typed result and not through the old guess at unparseable text.
func TestCSharpGroupFCronListAStoreFailureIsACallFailureWithTheHostsMessage(t *testing.T) {
	st := newFakeScheduleStore()
	st.listErr = errors.New("the schedule table is down")
	m := mustFinish(t, runConformanceEntry(t, "f_list_crons", entryRun{Input: `{}`, Options: withScheduleStore(st)}))
	if m["failed"] != true || m["type"] != "CleatCallException" || m["service"] != "cron" || m["operation"] != "list_crons" ||
		fmt.Sprint(m["code"]) != "0" || !strings.Contains(fmt.Sprint(m["message"]), "the schedule table is down") {
		t.Errorf("got %v, want a CleatCallException for cron/list_crons, code 0, carrying the store's message", m)
	}
}
