package notifications

import (
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/plugin"
)

// replayLogMessage is the line sendWebhook logs when a call finds its step's
// delivery already created. scripts/run-integration-hub-scenario.sh greps the
// worker log for exactly this string to prove a crash-resume did not
// re-execute send_webhook. It lives here once so that three things are tied to
// one literal: the log call (pinned by TestSendWebhookReplayMultiDB's
// replay_same_step_is_one_row_same_id), this constant, and the script (pinned
// by scenario_greps_the_replay_log_literal below). Reword any one of the
// three and a test goes red, instead of the scenario's negative assertion
// quietly never being able to fire.
const replayLogMessage = "notifications: delivery already created"

// TestSendWebhookDeliveryID pins the pure derivation of cleat#5300. No
// database: the row-level behaviour is TestSendWebhookReplayMultiDB's.
func TestSendWebhookDeliveryID(t *testing.T) {
	const tenant = "00000000-0000-0000-0000-000000000001"

	// The literal was computed OUTSIDE this code, from the stated formula --
	// SHA-1 over uuid.Nil's 16 bytes then
	//   "cleat-notifications-send-webhook-delivery-v1\x00" tenant \x00 workflow \x00 run \x00 step
	// with the RFC 4122 version-5 bits set -- by Python's uuid.uuid5(uuid.UUID(int=0),
	// <that string>). A literal read off sendWebhookDeliveryID's own output
	// would be a snapshot of the code under test and would still match a wrong
	// field order. It also pins the id from this version forward: changing the
	// derivation re-keys every delivery a replay would look for.
	t.Run("golden_id", func(t *testing.T) {
		const want = "cae319e5-ab74-53bc-9eaa-52db59ab60fc"
		if got := sendWebhookDeliveryID(tenant, "wf", "wf", 3); got.String() != want {
			t.Fatalf("sendWebhookDeliveryID = %s, want %s", got, want)
		}
	})

	// NUL-joined fields must not slide across a boundary: ("ab","c") and
	// ("a","bc") concatenate identically without the separator. Every
	// adjacent pair is checked, tenant/workflow included.
	t.Run("nul_separation", func(t *testing.T) {
		type split struct {
			tenant, workflow, run string
			step                  int
		}
		cases := []struct {
			name string
			a, b split
		}{
			{"tenant|workflow", split{"ab", "c", "r", 1}, split{"a", "bc", "r", 1}},
			{"workflow|run", split{"t", "ab", "c", 1}, split{"t", "a", "bc", 1}},
			{"run|step", split{"t", "w", "r1", 1}, split{"t", "w", "r", 11}},
		}
		for _, c := range cases {
			a := sendWebhookDeliveryID(c.a.tenant, c.a.workflow, c.a.run, c.a.step)
			b := sendWebhookDeliveryID(c.b.tenant, c.b.workflow, c.b.run, c.b.step)
			if a == b {
				t.Errorf("%s: two different field splits derived one id %s", c.name, a)
			}
		}
	})

	t.Run("each_field_matters", func(t *testing.T) {
		base := sendWebhookDeliveryID("t", "w", "r", 1)
		for name, other := range map[string]uuid.UUID{
			"tenant":   sendWebhookDeliveryID("t2", "w", "r", 1),
			"workflow": sendWebhookDeliveryID("t", "w2", "r", 1),
			"run":      sendWebhookDeliveryID("t", "w", "r2", 1),
			"step":     sendWebhookDeliveryID("t", "w", "r", 2),
		} {
			if other == base {
				t.Errorf("changing only the %s did not change the id", name)
			}
		}
		if sendWebhookDeliveryID("t", "w", "r", 1) != base {
			t.Error("the same inputs derived two ids")
		}
	})

	t.Run("tenant_case_canonical", func(t *testing.T) {
		lower := &plugin.CallContext{TenantID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", WorkflowID: "w", RunID: "r", Step: 1}
		upper := &plugin.CallContext{TenantID: strings.ToUpper(lower.TenantID), WorkflowID: "w", RunID: "r", Step: 1}
		a, da := deliveryIDFor(lower)
		b, db := deliveryIDFor(upper)
		if !da || !db || a != b {
			t.Fatalf("upper- and lower-case spellings of one tenant derived %s (%v) and %s (%v)", a, da, b, db)
		}
		if got := canonicalTenantID("not-a-uuid"); got != "not-a-uuid" {
			t.Errorf("a tenant that is not a uuid was changed to %q", got)
		}
	})

	t.Run("empty_run_id_is_not_derived", func(t *testing.T) {
		cc := &plugin.CallContext{TenantID: tenant, WorkflowID: "w"}
		a, da := deliveryIDFor(cc)
		b, db := deliveryIDFor(cc)
		if da || db || a == b {
			t.Fatalf("an empty RunID must keep a random id: got %s (%v), %s (%v)", a, da, b, db)
		}
		zero, dz := deliveryIDFor(&plugin.CallContext{TenantID: tenant, WorkflowID: "w", RunID: "r", Step: 0})
		if !dz || zero == uuid.Nil {
			t.Fatalf("step 0 with a RunID must derive: %s (%v)", zero, dz)
		}
	})

	// The other prefixes in this repo that name a derivation of this shape. The
	// literals are copied, not imported (another plugin's unexported constant
	// cannot be): if one of them is renamed this copy goes stale and the test
	// then checks against a prefix that no longer exists, which is why the NUL
	// terminator is asserted on its own as well.
	t.Run("prefix_is_own", func(t *testing.T) {
		others := []string{
			"cleat-audit-record-event-v1\x00",      // plugins/auditlog recordEventIDNamespace
			"cleat-audit-record-event-step-v1\x00", // plugins/auditlog recordEventStepIDNamespace
			"cleat-kvstore-write-token-v1\x00",     // plugins/kvstore write-token prefix
		}
		if !strings.HasSuffix(deliveryIDNamespace, "\x00") {
			t.Fatalf("deliveryIDNamespace %q must end in NUL", deliveryIDNamespace)
		}
		for _, o := range others {
			if strings.HasPrefix(deliveryIDNamespace, o) || strings.HasPrefix(o, deliveryIDNamespace) {
				t.Errorf("deliveryIDNamespace %q and %q are prefixes of one another", deliveryIDNamespace, o)
			}
			if deliveryIDNamespace == o {
				t.Errorf("deliveryIDNamespace equals %q", o)
			}
		}
	})

	// The scenario script's negative assertion is only meaningful if it greps
	// the string the code logs. See replayLogMessage. The literal also appears
	// in the script's comments, so a Contains over the whole file would stay
	// green after the grep itself was reworded: only a non-comment line that
	// runs grep over the literal counts.
	t.Run("scenario_greps_the_replay_log_literal", func(t *testing.T) {
		b, err := os.ReadFile("../../scripts/run-integration-hub-scenario.sh")
		if err != nil {
			t.Fatalf("read the scenario script: %v", err)
		}
		found := false
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if strings.Contains(line, "grep -c '"+replayLogMessage+"'") {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("scripts/run-integration-hub-scenario.sh has no non-comment line running grep -c '%s'", replayLogMessage)
		}
	})
}
